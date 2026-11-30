package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/helloEmsah/devdock/internal/domain"
)

var ctx = context.Background()

// isolate keeps tests independent of the developer's Git configuration
// (signing, hooks, default branch) and gives commits an identity.
func isolate(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
}

func sh(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func newRepo(t *testing.T) string {
	t.Helper()
	isolate(t)
	repo := filepath.Join(t.TempDir(), "repo")
	sh(t, filepath.Dir(repo), "init", "-q", "-b", "main", repo)
	os.WriteFile(filepath.Join(repo, "README"), []byte("hi\n"), 0o644)
	sh(t, repo, "add", ".")
	sh(t, repo, "commit", "-q", "-m", "init")
	return repo
}

func TestRepoAndRefs(t *testing.T) {
	repo := newRepo(t)
	g := Git{}
	sub := filepath.Join(repo, "pkg")
	os.Mkdir(sub, 0o755)
	if root, err := g.RepoRoot(ctx, sub); err != nil || root != repo {
		t.Errorf("RepoRoot = %q, %v", root, err)
	}
	if _, err := g.RepoRoot(ctx, t.TempDir()); err == nil {
		t.Error("RepoRoot outside a repository succeeded")
	}
	if b, err := g.CurrentBranch(ctx, repo); err != nil || b != "main" {
		t.Errorf("CurrentBranch = %q, %v", b, err)
	}
	head, err := g.ResolveCommit(ctx, repo, "main")
	if err != nil || len(head) != 40 {
		t.Fatalf("ResolveCommit = %q, %v", head, err)
	}
	if _, err := g.ResolveCommit(ctx, repo, "no-such-ref"); err == nil {
		t.Error("ResolveCommit of a missing ref succeeded")
	}
	if _, err := g.ResolveCommit(ctx, repo, "--output=/tmp/x"); err == nil {
		t.Error("an option-like ref was accepted")
	}
	sh(t, repo, "checkout", "-q", "--detach")
	if b, err := g.CurrentBranch(ctx, repo); err != nil || b != "" {
		t.Errorf("detached CurrentBranch = %q, %v", b, err)
	}
	if err := g.CheckBranchName(ctx, "devdock/T1-ok"); err != nil {
		t.Error(err)
	}
	if err := g.CheckBranchName(ctx, "bad..name"); err == nil {
		t.Error("invalid branch name accepted")
	}
	if v, err := g.Version(ctx); err != nil || v == "" {
		t.Errorf("Version = %q, %v", v, err)
	}
}

func TestWorktreeLifecycle(t *testing.T) {
	repo := newRepo(t)
	g := Git{}
	wt := filepath.Join(filepath.Dir(repo), "repo.worktrees", "T1-x")
	os.MkdirAll(filepath.Dir(wt), 0o755)

	if ok, err := g.BranchExists(ctx, repo, "devdock/T1-x"); err != nil || ok {
		t.Fatalf("BranchExists before = %v, %v", ok, err)
	}
	if err := g.AddWorktree(ctx, repo, wt, "devdock/T1-x", "main", true); err != nil {
		t.Fatal(err)
	}
	if ok, _ := g.BranchExists(ctx, repo, "devdock/T1-x"); !ok {
		t.Error("branch not created")
	}
	if err := g.AddWorktree(ctx, repo, wt+"-2", "devdock/T1-x", "main", true); err == nil {
		t.Error("creating an existing branch succeeded")
	}
	branches, err := g.WorktreeBranches(ctx, repo)
	if err != nil || branches[wt] != "devdock/T1-x" || branches[repo] != "main" {
		t.Errorf("WorktreeBranches = %v, %v", branches, err)
	}

	// Changes, commits, and the diff summary.
	os.WriteFile(filepath.Join(wt, "README"), []byte("changed\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "new file.txt"), []byte("x\n"), 0o644)
	changes, err := g.Changes(ctx, wt)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(changes, []domain.FileChange{{Code: " M", Path: "README"}, {Code: "??", Path: "new file.txt"}}) {
		t.Errorf("Changes = %+v", changes)
	}
	if err := g.RemoveWorktree(ctx, repo, wt, false); err == nil {
		t.Fatal("removing a dirty worktree without force succeeded")
	}
	sh(t, wt, "add", ".")
	sh(t, wt, "commit", "-q", "-m", "work")
	if n, err := g.CommitsAhead(ctx, repo, "main", "devdock/T1-x"); err != nil || n != 1 {
		t.Errorf("CommitsAhead = %d, %v", n, err)
	}
	if stat, err := g.DiffStat(ctx, repo, "main", "devdock/T1-x"); err != nil || stat == "" {
		t.Errorf("DiffStat = %q, %v", stat, err)
	}
	if changes, _ := g.Changes(ctx, wt); len(changes) != 0 {
		t.Errorf("clean worktree has changes: %+v", changes)
	}

	if err := g.RemoveWorktree(ctx, repo, wt, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Error("worktree directory still exists")
	}
	// The branch survives removal and refuses deletion while unmerged.
	if err := g.DeleteMergedBranch(ctx, repo, "devdock/T1-x"); err == nil {
		t.Error("deleted an unmerged branch")
	}
	// It can be checked out again in a new worktree.
	if err := g.AddWorktree(ctx, repo, wt, "devdock/T1-x", "", false); err != nil {
		t.Fatal(err)
	}
	// A directory deleted by hand is cleaned up by prune.
	os.RemoveAll(wt)
	if err := g.PruneWorktrees(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if branches, _ := g.WorktreeBranches(ctx, repo); len(branches) != 1 {
		t.Errorf("after prune: %v", branches)
	}
	sh(t, repo, "merge", "-q", "--no-ff", "-m", "merge", "devdock/T1-x")
	if err := g.DeleteMergedBranch(ctx, repo, "devdock/T1-x"); err != nil {
		t.Errorf("deleting a merged branch: %v", err)
	}
}

func TestErrorMessage(t *testing.T) {
	isolate(t)
	_, err := Git{}.line(ctx, t.TempDir(), "rev-parse", "HEAD")
	if err == nil {
		t.Fatal("no error")
	}
	if got := err.Error(); !strings.Contains(got, "git rev-parse HEAD:") {
		t.Errorf("error = %q", got)
	}
}

func TestDiff(t *testing.T) {
	repo := newRepo(t)
	g := Git{}
	wt := filepath.Join(filepath.Dir(repo), "repo.worktrees", "T1-x")
	os.MkdirAll(filepath.Dir(wt), 0o755)
	if err := g.AddWorktree(ctx, repo, wt, "devdock/T1-x", "main", true); err != nil {
		t.Fatal(err)
	}
	// A textconv driver from the repository's attributes must not run.
	marker := filepath.Join(t.TempDir(), "ran")
	sh(t, wt, "config", "diff.evil.textconv", "touch "+marker+"; cat")
	os.WriteFile(filepath.Join(wt, ".gitattributes"), []byte("* diff=evil\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "README"), []byte("committed\n"), 0o644)
	sh(t, wt, "add", ".")
	sh(t, wt, "commit", "-q", "-m", "work")
	os.WriteFile(filepath.Join(wt, "README"), []byte("committed\nnot yet\n"), 0o644)

	patch, cut, err := g.Diff(ctx, repo, "main", "devdock/T1-x", 1<<20)
	if err != nil || cut || !strings.Contains(patch, "+committed") || strings.Contains(patch, "not yet") {
		t.Errorf("Diff = %q, %v, %v", patch, cut, err)
	}
	patch, cut, err = g.WorktreeDiff(ctx, wt, 1<<20)
	if err != nil || cut || !strings.Contains(patch, "+not yet") || strings.Contains(patch, "+committed") {
		t.Errorf("WorktreeDiff = %q, %v, %v", patch, cut, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Error("showing a diff ran the repository's textconv driver")
	}
	patch, cut, err = g.Diff(ctx, repo, "main", "devdock/T1-x", 10)
	if err != nil || !cut || len(patch) != 10 {
		t.Errorf("limited Diff = %q, %v, %v", patch, cut, err)
	}
}
