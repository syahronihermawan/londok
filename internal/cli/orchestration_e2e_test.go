package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTUIOrchestrationEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	exe, _ := os.Executable()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(base, "shop")
	gitCmd(t, base, "init", "-q", "-b", "main", repo)
	os.WriteFile(filepath.Join(repo, "README"), []byte("shop\n"), 0o644)
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-q", "-m", "init")
	bin := filepath.Join(base, "bin")
	os.Mkdir(bin, 0o755)
	os.Symlink(exe, filepath.Join(bin, "claude"))

	cfg := filepath.Join(base, "config.yaml")
	os.WriteFile(cfg, []byte(fmt.Sprintf(`version: 1
orchestration:
  max_agents: 2
projects:
  - name: shop
    path: %s
    workspaces:
      - name: dev
        processes:
          - name: check
            mode: managed
            executable: %s
            env: {%s: once}
            auto_start: false
        agents:
          - name: claude
            provider: claude
`, repo, exe, helperEnv)), 0o600)
	t.Setenv("XDG_DATA_HOME", filepath.Join(base, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	c := taskCLI{t, cfg}
	c.ok("add", "shop", "Cart schema", "--workspace", "dev")
	c.ok("add", "shop", "Cart API", "--workspace", "dev", "--verify", "check=checks pass")
	c.ok("add", "shop", "Docs", "--workspace", "dev")
	for _, id := range []string{"T1", "T2", "T3"} {
		c.ok("assign", id, "dev/claude")
	}
	c.ok("depend", "T2", "--on", "T1")
	if code, _, errOut := c.run("depend", "T1", "--on", "T2"); code != ExitFailure || !strings.Contains(errOut, "dependency cycle") {
		t.Errorf("cycle: %d %q", code, errOut)
	}
	out := c.ok("graph")
	for _, want := range []string{"T1  ready", "T3  ready", "T2  waiting  T1", "waiting for T1", "2 ready, 1 waiting, 0 blocked; a run starts at most 2 agents"} {
		if !strings.Contains(out, want) {
			t.Errorf("graph missing %q:\n%s", want, out)
		}
	}

	s := startTUI(t, cfg, 140, 36)
	s.waitFor("Workspaces")
	s.send("o")
	s.waitFor("Run paused", "agents 0/2", "2 ready")
	s.send("R")
	s.waitFor("Start a multi-agent run?", "T1 Cart schema — dev/claude, permission mode manual, starts now", "T3 Docs — dev/claude, permission mode manual, starts now")
	s.send("y")
	s.waitFor("Run active", "agents 2/2")

	// T1's agent asks for permission: it shows up in the inbox.
	s.send("\r") // attach to T1 (first row)
	s.waitFor("[devdock] attached", "initial prompt: Task T1: Cart schema")
	s.send("ask\r")
	s.waitFor("permission?")
	s.send("\x1d")
	s.waitFor("Inbox (1)", "⚑ T1 claude · Write needs permission")

	// Answer from the inbox, then end the session: T1 needs review, and T2
	// still waits because T1 is not completed.
	s.send("i")
	s.waitFor("[devdock] attached")
	s.send("quit\r")
	s.waitFor("needs review", "agents 1/2")
	screen := s.screen.text()
	if !strings.Contains(screen, "waiting for T1") {
		t.Errorf("T2 should still wait for T1:\n%s", screen)
	}

	// Completing T1 from the CLI while the TUI runs lets the run start T2.
	c.ok("done", "T1", "--force")
	s.waitFor("agents 2/2")
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(c.ok("show", "T2"), "State:     in_progress") {
		if time.Now().After(deadline) {
			t.Fatalf("T2 never started:\n%s", s.screen.text())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if out := c.ok("show", "T2"); !strings.Contains(out, "Worktree:  "+filepath.Join(base, "shop.worktrees", "T2-cart-api")) {
		t.Errorf("T2 worktree:\n%s", out)
	}

	s.send("q")
	s.waitFor("Quit DevDock?", "The multi-agent run stops too")
	s.send("y")
	select {
	case <-s.exited:
	case <-time.After(30 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}

	// Nothing was merged, and orchestration never completed a task itself.
	if out := c.ok("list", "--all"); !strings.Contains(out, "T1  completed") || !strings.Contains(out, "T3  in_progress") || !strings.Contains(out, "T2  in_progress") {
		t.Errorf("final states:\n%s", out)
	}
	branch, _ := exec.Command("git", "-C", repo, "log", "--oneline").CombinedOutput()
	if strings.Count(string(branch), "\n") != 1 {
		t.Errorf("main changed:\n%s", branch)
	}
}
