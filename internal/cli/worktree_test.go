package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func gitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestTaskWorktreeWorkflow(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	exe, _ := os.Executable()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(base, "shop")
	gitCmd(t, base, "init", "-q", "-b", "main", repo)
	os.WriteFile(filepath.Join(repo, "app.txt"), []byte("v1\n"), 0o644)
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-q", "-m", "init")

	pwdOut := filepath.Join(base, "pwd.txt")
	cfg := filepath.Join(base, "config.yaml")
	os.WriteFile(cfg, []byte(fmt.Sprintf(`version: 1
projects:
  - name: shop
    path: %s
    workspaces:
      - name: dev
        processes:
          - name: check
            mode: managed
            executable: %s
            env: {%s: pwd, PWD_OUT: %s}
            auto_start: false
`, repo, exe, helperEnv, pwdOut)), 0o600)
	t.Setenv("XDG_DATA_HOME", filepath.Join(base, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	c := taskCLI{t, cfg}

	c.ok("add", "shop", "Add cart!", "--workspace", "dev", "--verify", "check=runs in the worktree")
	out := c.ok("worktree", "add", "T1")
	wt := filepath.Join(base, "shop.worktrees", "T1-add-cart")
	if !strings.Contains(out, "path:   "+wt) || !strings.Contains(out, "branch: devdock/T1-add-cart (from main)") {
		t.Fatalf("worktree add:\n%s", out)
	}
	if out := c.ok("show", "T1"); !strings.Contains(out, "Worktree:  "+wt+" (branch devdock/T1-add-cart)") || !strings.Contains(out, "worktree_created") {
		t.Errorf("show:\n%s", out)
	}

	// Criteria run inside the worktree.
	c.ok("verify", "T1")
	if got, _ := os.ReadFile(pwdOut); string(got) != wt {
		t.Errorf("criterion ran in %q, want %q", got, wt)
	}

	// Work in the worktree: an uncommitted change blocks removal.
	os.WriteFile(filepath.Join(wt, "app.txt"), []byte("v2\n"), 0o644)
	out = c.ok("review", "T1")
	if !strings.Contains(out, "Uncommitted changes (1)") || !strings.Contains(out, " M app.txt") || !strings.Contains(out, "Commits on the branch: 0") {
		t.Errorf("review dirty:\n%s", out)
	}
	code, _, errOut := c.run("worktree", "remove", "T1")
	if code != ExitFailure || !strings.Contains(errOut, "1 uncommitted or untracked changes") || !strings.Contains(errOut, " M app.txt") {
		t.Fatalf("remove dirty: %d\n%s", code, errOut)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatal("dirty worktree was removed")
	}

	gitCmd(t, wt, "commit", "-q", "-am", "cart")
	out = c.ok("review", "T1")
	for _, want := range []string{"Commits on the branch: 1", "app.txt | 2 +-", "merge it yourself", "git -C " + repo + " switch main", "git -C " + repo + " merge --no-ff devdock/T1-add-cart"} {
		if !strings.Contains(out, want) {
			t.Errorf("review missing %q:\n%s", want, out)
		}
	}
	// --diff shows the committed change; a new file is listed, not diffed.
	os.WriteFile(filepath.Join(wt, "todo.txt"), []byte("x\n"), 0o644)
	out = c.ok("review", "T1", "--diff")
	for _, want := range []string{"=== Committed on devdock/T1-add-cart", "-v1", "+v2", "=== Not committed yet", "nothing", "new file, not added: todo.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("review --diff missing %q:\n%s", want, out)
		}
	}
	os.Remove(filepath.Join(wt, "todo.txt"))
	// Nothing was merged into main.
	if data, _ := os.ReadFile(filepath.Join(repo, "app.txt")); string(data) != "v1\n" {
		t.Error("main changed")
	}

	code, out, errOut = c.run("worktree", "remove", "T1", "--delete-branch")
	if code != ExitFailure || !strings.Contains(out, "removed the worktree of T1") || !strings.Contains(errOut, "branch devdock/T1-add-cart was kept") {
		t.Errorf("remove clean: %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Error("worktree still exists")
	}
	if out := c.ok("review", "T1"); !strings.Contains(out, "Worktree removed") || !strings.Contains(out, "Commits on the branch: 1") {
		t.Errorf("review after removal:\n%s", out)
	}

	// Errors are clear.
	if code, _, errOut := c.run("worktree", "remove", "T1"); code != ExitFailure || !strings.Contains(errOut, "T1 has no worktree") {
		t.Errorf("second remove: %q", errOut)
	}
	if code, _, errOut := c.run("worktree", "add", "T1", "--base", "nope"); code != ExitFailure || !strings.Contains(errOut, `base "nope"`) {
		t.Errorf("bad base: %q", errOut)
	}
}
