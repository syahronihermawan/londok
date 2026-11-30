package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeTaskConfig writes a config whose "tests" and "lint" processes run
// this test binary as helpers that pass and fail.
func writeTaskConfig(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %[1]s
    workspaces:
      - name: dev
        processes:
          - name: tests
            mode: managed
            executable: %[2]s
            env: {%[3]s: once}
            auto_start: false
          - name: lint
            mode: managed
            executable: %[2]s
            env: {%[3]s: fail}
            auto_start: false
        agents:
          - name: claude
            provider: claude
`, dir, exe, helperEnv)
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	return path
}

type taskCLI struct {
	t   *testing.T
	cfg string
}

func (c taskCLI) run(args ...string) (int, string, string) {
	c.t.Helper()
	return run(c.t, append([]string{"--config", c.cfg, "task"}, args...)...)
}

func (c taskCLI) ok(args ...string) string {
	c.t.Helper()
	code, out, errOut := c.run(args...)
	if code != ExitOK {
		c.t.Fatalf("task %v: code %d\nstdout:\n%s\nstderr:\n%s", args, code, out, errOut)
	}
	return out
}

func TestTaskWorkflow(t *testing.T) {
	c := taskCLI{t, writeTaskConfig(t)}
	if out := c.ok("list"); !strings.Contains(out, "No tasks.") {
		t.Errorf("empty list: %q", out)
	}
	if out := c.ok("add", "app", "Add email validation", "--workspace", "dev", "--description", "Reject invalid emails.",
		"--criterion", "has tests", "--verify", "tests=unit tests pass", "--verify", "lint=lint is clean"); out != "created T1: Add email validation\n" {
		t.Errorf("add: %q", out)
	}
	c.ok("add", "app", "Fix README typo")

	out := c.ok("list")
	for _, want := range []string{"T1  pending", "0/3", "Add email validation", "T2", "Fix README typo"} {
		if !strings.Contains(out, want) {
			t.Errorf("list missing %q:\n%s", want, out)
		}
	}

	c.ok("assign", "T1", "dev/claude")
	c.ok("start", "t1")

	// Completion is refused while criteria are unmet.
	code, _, errOut := c.run("done", "T1")
	if code != ExitFailure || !strings.Contains(errOut, "unmet criteria (1, 2, 3)") {
		t.Fatalf("done: %d %q", code, errOut)
	}

	// Verifying records evidence; a failing criterion fails the command.
	code, out, errOut = c.run("verify", "T1")
	if code != ExitFailure || !strings.Contains(out, "2. unit tests pass: running tests…\n   passed") ||
		!strings.Contains(out, "3. lint is clean: running lint…\n   FAILED (exited with code 1)") || !strings.Contains(errOut, "1 of 2 criteria failed") {
		t.Fatalf("verify: %d\n%s\n%s", code, out, errOut)
	}
	c.ok("verify", "T1", "2")
	c.ok("check", "T1", "1")

	out = c.ok("show", "T1")
	for _, want := range []string{
		"State:     in_progress", "Assignee:  dev/claude", "Reject invalid emails.",
		"1. [x] has tests", "2. [✓] unit tests pass (runs tests", "3. [✗] lint is clean (runs lint",
		"pending → assigned", "assigned → in_progress", "criterion_run: 3. lint: failed", "criterion_checked: 1. has tests",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show missing %q:\n%s", want, out)
		}
	}

	if out := c.ok("prompt", "T1"); !strings.HasPrefix(out, "Task T1: Add email validation\n") || !strings.Contains(out, `- lint is clean (verified by running "lint")`) {
		t.Errorf("prompt:\n%s", out)
	}

	c.ok("done", "T1", "--force", "--note", "lint fixed separately")
	c.ok("cancel", "T2", "--note", "duplicate")
	if out := c.ok("list"); !strings.Contains(out, "No tasks.") {
		t.Errorf("closed tasks listed by default:\n%s", out)
	}
	out = c.ok("list", "--all")
	if !strings.Contains(out, "T1  completed") || !strings.Contains(out, "T2  cancelled") {
		t.Errorf("list --all:\n%s", out)
	}
	if out := c.ok("list", "--state", "cancelled"); strings.Contains(out, "T1") || !strings.Contains(out, "T2") {
		t.Errorf("list --state:\n%s", out)
	}

	// The data survives: a new process (another CLI invocation) reads it,
	// and the export contains the full history.
	var export struct {
		Tasks []struct {
			ID      int
			State   string
			History []struct{ Kind, Note string }
		}
	}
	if err := json.Unmarshal([]byte(c.ok("export")), &export); err != nil {
		t.Fatal(err)
	}
	if len(export.Tasks) != 2 || export.Tasks[0].State != "completed" {
		t.Fatalf("export = %+v", export)
	}
	last := export.Tasks[0].History[len(export.Tasks[0].History)-1]
	if !strings.Contains(last.Note, "lint fixed separately (completed with 1 unmet criteria)") {
		t.Errorf("forced completion not recorded: %+v", last)
	}
}

func TestTaskErrors(t *testing.T) {
	c := taskCLI{t, writeTaskConfig(t)}
	c.ok("add", "app", "t")
	tests := []struct {
		args    []string
		code    int
		wantErr string
	}{
		{[]string{"add", "nope", "x"}, ExitFailure, `project "nope"`},
		{[]string{"add", "app", "x", "--verify", "tests"}, ExitUsage, `invalid --verify "tests"`},
		{[]string{"add", "app", "x", "--verify", "tests=t"}, ExitFailure, "needs a workspace"},
		{[]string{"show", "T9"}, ExitFailure, "T9: not found"},
		{[]string{"show", "nine"}, ExitUsage, "invalid task id"},
		{[]string{"done", "T1"}, ExitFailure, "pending -> completed"},
		{[]string{"assign", "T1", "dev/ghost"}, ExitFailure, `agent "ghost"`},
		{[]string{"check", "T1", "1"}, ExitFailure, "has no criterion 1"},
		{[]string{"edit", "T1"}, ExitFailure, "nothing to change"},
		{[]string{"verify", "T1", "1"}, ExitFailure, "no criterion 1 with a process"},
	}
	for _, tt := range tests {
		code, _, errOut := c.run(tt.args...)
		if code != tt.code || !strings.Contains(errOut, tt.wantErr) {
			t.Errorf("task %v: code %d, stderr %q; want %d containing %q", tt.args, code, errOut, tt.code, tt.wantErr)
		}
	}
	c.ok("assign", "T1", "dev/claude")
	if out := c.ok("assign", "T1", "--none"); !strings.Contains(out, "assignee -, state pending") {
		t.Errorf("unassign: %q", out)
	}
	if out := c.ok("edit", "T1", "--title", "renamed", "--description-file", "-"); !strings.Contains(out, "updated T1") {
		t.Errorf("edit: %q", out)
	}
}

// TestTUITaskForm creates a task through the TUI form in a real terminal,
// where ctrl+s must reach DevDock rather than act as flow control.
func TestTUITaskForm(t *testing.T) {
	cfg := writeTaskConfig(t)
	s := startTUI(t, cfg, 120, 36)
	s.waitFor("Workspaces")
	s.send("t")
	s.waitFor("No tasks yet. Press n to create one.")
	s.send("n")
	s.waitFor("New task", "ctrl+s save")
	s.send("Ship the form")
	s.send("\t")
	s.send("From the TUI.")
	s.send("\t")
	s.send("run:tests suite passes")
	s.send("\x13") // ctrl+s
	s.waitFor("created T1: Ship the form", "T1   pending     Ship the form")
	s.send("q")
	select {
	case <-s.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}
	out := taskCLI{t, cfg}.ok("show", "T1")
	for _, want := range []string{"T1  Ship the form", "From the TUI.", "1. [ ] suite passes (runs tests"} {
		if !strings.Contains(out, want) {
			t.Errorf("show missing %q:\n%s", want, out)
		}
	}
}

func TestTaskDelete(t *testing.T) {
	c := taskCLI{t, writeTaskConfig(t)}
	c.ok("add", "app", "Typo")
	c.ok("add", "app", "Later")
	c.ok("depend", "T2", "--on", "T1")
	if code, _, errOut := c.run("delete", "T1", "--yes"); code != ExitFailure || !strings.Contains(errOut, "T1 cannot be deleted: T2 depend on it; cancel it instead") {
		t.Errorf("delete with a dependent: %d %q", code, errOut)
	}
	if code, _, errOut := c.run("delete", "T2"); code != ExitFailure || !strings.Contains(errOut, "pass --yes to confirm") {
		t.Errorf("delete without --yes in a script: %d %q", code, errOut)
	}
	if out := c.ok("delete", "T2", "--yes"); !strings.Contains(out, "Deleted T2.") {
		t.Errorf("delete: %q", out)
	}
	c.ok("delete", "T1", "--yes")
	if out := c.ok("list", "--all"); !strings.Contains(out, "No tasks.") {
		t.Errorf("after delete:\n%s", out)
	}
}
