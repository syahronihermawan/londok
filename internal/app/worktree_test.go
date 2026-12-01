package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/git"
)

// gitRepo creates a repository with one commit, isolated from the
// developer's Git configuration.
func gitRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		t.Setenv(k, v)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	gitRun(t, base, "init", "-q", "-b", "main", repo)
	os.MkdirAll(filepath.Join(repo, "web"), 0o755)
	os.WriteFile(filepath.Join(repo, "web", "app.txt"), []byte("v1\n"), 0o644)
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-q", "-m", "init")
	return repo
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

type wtFixture struct {
	*taskFixture
	repo    string
	specsMu sync.Mutex
	specs   []LaunchSpec
}

func (f *wtFixture) launched() []LaunchSpec {
	f.specsMu.Lock()
	defer f.specsMu.Unlock()
	return append([]LaunchSpec(nil), f.specs...)
}

// newWorktreeFixture configures project "app" at root (the repository or a
// subdirectory of it) with a "tests" process and a "claude" agent.
func newWorktreeFixture(t *testing.T, repo, root string) *wtFixture {
	t.Helper()
	tests := managed("tests", root)
	projects := []domain.Project{{Name: "app", RootPath: root, Workspaces: []domain.Workspace{{
		Name:      "dev",
		Processes: []domain.ProcessDefinition{tests},
		Agents:    []domain.AgentDefinition{agentDef("claude", root)},
	}}}}
	f := &wtFixture{taskFixture: &taskFixture{store: newMemStore(), sup: &fakeSupervisor{}, prov: &fakeProvider{}}, repo: repo}
	sup := &recordingSupervisor{fakeSupervisor: f.sup, onStart: func(s LaunchSpec) {
		f.specsMu.Lock()
		defer f.specsMu.Unlock()
		f.specs = append(f.specs, s)
	}}
	f.ws = NewWorkspaceService(projects, sup, Options{
		LookPath: lookPath, Providers: map[string]AgentProvider{"fake": f.prov},
		AgentDir: t.TempDir(), HookCommand: []string{"londok"}, EventPoll: 5 * time.Millisecond, Sessions: f.store,
	})
	t.Cleanup(func() { f.ws.Shutdown(context.Background()) })
	f.svc = NewTaskService(f.store, projects, f.ws, TaskOptions{CriterionTimeout: 100 * time.Millisecond, Git: git.Git{}})
	return f
}

func TestCreateWorktree(t *testing.T) {
	repo := gitRepo(t)
	f := newWorktreeFixture(t, repo, repo)
	task := f.add(t, NewTask{Workspace: "dev", Title: "Add Login!"})

	plan, err := f.svc.PlanWorktree(bg, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(filepath.Dir(repo), "repo.worktrees", "T1-add-login")
	if plan.Path != wantPath || plan.Branch != "londok/T1-add-login" || plan.BaseRef != "main" || plan.ReuseBranch || len(plan.BaseCommit) != 40 {
		t.Errorf("plan = %+v", plan)
	}
	if _, err := os.Stat(plan.Path); !os.IsNotExist(err) {
		t.Error("planning created the directory")
	}

	w, err := f.svc.CreateWorktree(bg, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if w.Path != wantPath || w.ProjectDir != wantPath || w.State != domain.WorktreeActive {
		t.Errorf("worktree = %+v", w)
	}
	if data, err := os.ReadFile(filepath.Join(w.Path, "web", "app.txt")); err != nil || string(data) != "v1\n" {
		t.Errorf("worktree content: %q, %v", data, err)
	}
	if kinds := f.store.eventKinds(task.ID); kinds[len(kinds)-1] != string(TaskEventWorktreeCreated) {
		t.Errorf("history = %v", kinds)
	}
	if _, err := f.svc.CreateWorktree(bg, task.ID, ""); err == nil || !strings.Contains(err.Error(), "already has a worktree") {
		t.Errorf("second create = %v", err)
	}
	// The user's repository is untouched: still on main, nothing changed.
	if b, _ := (git.Git{}).CurrentBranch(bg, repo); b != "main" {
		t.Errorf("repository moved to %q", b)
	}
}

func TestCreateWorktreeConflictsAndErrors(t *testing.T) {
	repo := gitRepo(t)
	f := newWorktreeFixture(t, repo, repo)
	task := f.add(t, NewTask{Title: "x"})

	path := filepath.Join(filepath.Dir(repo), "repo.worktrees", "T1-x")
	os.MkdirAll(path, 0o755)
	if _, err := f.svc.CreateWorktree(bg, task.ID, ""); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("existing directory = %v", err)
	}
	os.Remove(path)
	if _, err := f.svc.CreateWorktree(bg, task.ID, "no-such-branch"); err == nil || !strings.Contains(err.Error(), `base "no-such-branch"`) {
		t.Errorf("bad base = %v", err)
	}
	gitRun(t, repo, "branch", "londok/T1-x")
	gitRun(t, repo, "worktree", "add", "-q", filepath.Join(t.TempDir(), "elsewhere"), "londok/T1-x")
	if _, err := f.svc.CreateWorktree(bg, task.ID, ""); err == nil || !strings.Contains(err.Error(), "already checked out") {
		t.Errorf("branch checked out elsewhere = %v", err)
	}

	notRepo := newWorktreeFixture(t, "", t.TempDir())
	other := notRepo.add(t, NewTask{Title: "y"})
	if _, err := notRepo.svc.CreateWorktree(bg, other.ID, ""); err == nil || !strings.Contains(err.Error(), "not inside a Git repository") {
		t.Errorf("not a repository = %v", err)
	}
	f.svc.SetState(bg, task.ID, domain.TaskCancelled, "")
	if _, err := f.svc.PlanWorktree(bg, task.ID, ""); err == nil {
		t.Error("planned a worktree for a cancelled task")
	}
}

func TestWorktreeInMonorepoSubdirectory(t *testing.T) {
	repo := gitRepo(t)
	f := newWorktreeFixture(t, repo, filepath.Join(repo, "web"))
	task := f.add(t, NewTask{Workspace: "dev", Title: "web change", Criteria: []domain.Criterion{{Text: "tests", Process: "tests"}}})
	w, err := f.svc.CreateWorktree(bg, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if w.ProjectDir != filepath.Join(w.Path, "web") {
		t.Errorf("project dir = %s", w.ProjectDir)
	}
	// Criteria run in the worktree, in the project's subdirectory.
	f.svc.VerifyCriterion(bg, task.ID, 1)
	if specs := f.launched(); len(specs) != 1 || specs[0].Dir != w.ProjectDir {
		t.Errorf("criterion ran in %+v, want %s", specs, w.ProjectDir)
	}
}

func TestWorkRunsAgentInWorktree(t *testing.T) {
	repo := gitRepo(t)
	f := newWorktreeFixture(t, repo, repo)
	task := f.add(t, NewTask{Workspace: "dev", Title: "t"})
	f.svc.Assign(bg, task.ID, "dev/claude")
	w, _ := f.svc.CreateWorktree(bg, task.ID, "")
	if _, err := f.svc.Work(bg, task.ID, domain.TerminalSize{}); err != nil {
		t.Fatal(err)
	}
	if specs := f.launched(); len(specs) != 1 || specs[0].Dir != w.Path {
		t.Errorf("agent ran in %+v, want %s", specs, w.Path)
	}
	if prompt := f.prov.lastPrompt(); !strings.Contains(prompt, "separate Git worktree on branch londok/T1-t") || !strings.Contains(prompt, "do not merge or push") {
		t.Errorf("prompt:\n%s", prompt)
	}
}

func TestReviewAndRemove(t *testing.T) {
	repo := gitRepo(t)
	f := newWorktreeFixture(t, repo, repo)
	task := f.add(t, NewTask{Title: "feature"})
	w, _ := f.svc.CreateWorktree(bg, task.ID, "")

	r, err := f.svc.Review(bg, task.ID)
	if err != nil || r.CommitsAhead != 0 || len(r.Changes) != 0 || len(r.MergeCommands) != 0 {
		t.Fatalf("fresh review = %+v, %v", r, err)
	}

	os.WriteFile(filepath.Join(w.Path, "web", "app.txt"), []byte("v2\n"), 0o644)
	os.WriteFile(filepath.Join(w.Path, "notes.txt"), []byte("x\n"), 0o644)
	r, _ = f.svc.Review(bg, task.ID)
	if len(r.Changes) != 2 {
		t.Errorf("changes = %+v", r.Changes)
	}

	// Dirty worktrees are not removed without force.
	_, err = f.svc.RemoveWorktree(bg, task.ID, false, false)
	var dirty *DirtyWorktreeError
	if !errors.As(err, &dirty) || len(dirty.Changes) != 2 {
		t.Fatalf("remove dirty = %v", err)
	}
	if _, err := os.Stat(w.Path); err != nil {
		t.Fatal("dirty worktree was touched")
	}

	// Commit the work; review then shows it and the merge commands.
	gitRun(t, w.Path, "add", ".")
	gitRun(t, w.Path, "commit", "-q", "-m", "work")
	r, _ = f.svc.Review(bg, task.ID)
	if r.CommitsAhead != 1 || !strings.Contains(r.DiffStat, "2 files changed") || len(r.Changes) != 0 {
		t.Errorf("review = %+v", r)
	}
	wantCmds := []string{"git -C " + repo + " switch main", "git -C " + repo + " merge --no-ff londok/T1-feature"}
	if strings.Join(r.MergeCommands, "\n") != strings.Join(wantCmds, "\n") {
		t.Errorf("merge commands = %q", r.MergeCommands)
	}
	// Review never merges.
	if n, _ := (git.Git{}).CommitsAhead(bg, repo, "londok/T1-feature", "main"); n != 0 {
		t.Error("main changed")
	}

	// Clean removal keeps the unmerged branch, and says so when asked to delete it.
	w, err = f.svc.RemoveWorktree(bg, task.ID, false, true)
	if err == nil || !strings.Contains(err.Error(), "branch londok/T1-feature was kept") || w.State != domain.WorktreeRemoved {
		t.Fatalf("remove = %+v, %v", w, err)
	}
	if ok, _ := (git.Git{}).BranchExists(bg, repo, "londok/T1-feature"); !ok {
		t.Error("unmerged branch deleted")
	}
	// Review still works from the branch after removal.
	if r, err := f.svc.Review(bg, task.ID); err != nil || r.CommitsAhead != 1 {
		t.Errorf("review after removal = %+v, %v", r, err)
	}

	// Creating it again continues on the existing branch.
	plan, _ := f.svc.PlanWorktree(bg, task.ID, "")
	if !plan.ReuseBranch {
		t.Error("existing branch not reused")
	}
	w, err = f.svc.CreateWorktree(bg, task.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(w.Path, "notes.txt")); string(data) != "x\n" {
		t.Error("committed work missing from the re-created worktree")
	}

	// A directory deleted by hand is cleaned out of Git's records.
	os.RemoveAll(w.Path)
	r, _ = f.svc.Review(bg, task.ID)
	if !r.Missing {
		t.Error("missing directory not reported")
	}
	if _, err := f.svc.RemoveWorktree(bg, task.ID, false, false); err != nil {
		t.Fatal(err)
	}
	events, _ := f.store.TaskEvents(bg, task.ID)
	if last := events[len(events)-1]; !strings.Contains(last.Note, "directory was already gone") {
		t.Errorf("last event = %+v", last)
	}
}

func TestForceRemoveDirtyWorktree(t *testing.T) {
	repo := gitRepo(t)
	f := newWorktreeFixture(t, repo, repo)
	task := f.add(t, NewTask{Title: "t"})
	w, _ := f.svc.CreateWorktree(bg, task.ID, "")
	os.WriteFile(filepath.Join(w.Path, "scratch.txt"), []byte("x"), 0o644)
	if _, err := f.svc.RemoveWorktree(bg, task.ID, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.Path); !os.IsNotExist(err) {
		t.Error("worktree still exists")
	}
	events, _ := f.store.TaskEvents(bg, task.ID)
	if last := events[len(events)-1]; !strings.Contains(last.Note, "forced: 1 uncommitted changes discarded") {
		t.Errorf("forced removal not recorded: %+v", last)
	}
	if _, err := f.svc.RemoveWorktree(bg, task.ID, false, false); err == nil {
		t.Error("removed a worktree twice")
	}
}

func TestShellWord(t *testing.T) {
	for in, want := range map[string]string{"main": "main", "/a/b-c.d": "/a/b-c.d", "my repo": "'my repo'", "it's": `'it'\''s'`} {
		if got := shellWord(in); got != want {
			t.Errorf("shellWord(%q) = %q, want %q", in, got, want)
		}
	}
}
