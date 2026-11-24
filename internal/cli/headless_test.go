package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskWorkHeadless(t *testing.T) {
	exe, _ := os.Executable()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	os.Symlink(exe, filepath.Join(bin, "claude"))
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte(fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %[1]s
    workspaces:
      - name: dev
        processes:
          - name: check
            mode: managed
            executable: %[2]s
            env: {%[3]s: once}
            auto_start: false
        agents:
          - name: bot
            provider: claude
            mode: headless
            max_budget_usd: 0.25
            allowed_tools: [Read, Edit]
          - name: claude
            provider: claude
`, dir, exe, helperEnv)), 0o600)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// DevDock runs in this test process here, so the hook commands it gives
	// the agent run this test binary: make them act as devdock, not as tests.
	t.Setenv(mainEnv, "1")

	c := taskCLI{t, cfg}
	c.ok("add", "app", "Fix typo", "--workspace", "dev", "--verify", "check=checks pass")
	c.ok("assign", "T1", "dev/bot")
	code, out, errOut := c.run("work", "T1")
	if code != ExitOK {
		t.Fatalf("work: code %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "DONE: Task T1: Fix typo (budget 0.25)") {
		t.Errorf("agent output missing:\n%s", out)
	}
	for _, want := range []string{
		"app/dev/bot.t1#1 is working on T1 (headless, permission mode manual, budget $0.25)",
		"agent session completed (denied: Bash)",
		"1. checks pass: running check…", "passed",
		"review the work with: devdock task review T1",
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("stderr missing %q:\n%s", want, errOut)
		}
	}
	show := c.ok("show", "T1")
	for _, want := range []string{"State:     in_progress", "1. [✓] checks pass", "app/dev/bot.t1#1  completed"} {
		if !strings.Contains(show, want) {
			t.Errorf("show missing %q:\n%s", want, show)
		}
	}

	// Interactive agents are started from the TUI.
	c.ok("add", "app", "Other", "--workspace", "dev")
	c.ok("assign", "T2", "dev/claude")
	if code, _, errOut := c.run("work", "T2"); code != ExitFailure || !strings.Contains(errOut, "is interactive: start it from the TUI") {
		t.Errorf("interactive work: %d %q", code, errOut)
	}
}
