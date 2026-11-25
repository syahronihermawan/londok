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

func TestProjectRegistration(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "devdock", "config.yaml") // does not exist yet
	shop := filepath.Join(dir, "shop")
	os.MkdirAll(shop, 0o755)
	os.WriteFile(filepath.Join(shop, "keep.txt"), []byte("mine"), 0o644)
	t.Setenv("SHELL", "/usr/bin/zsh")
	cli := func(args ...string) (int, string, string) {
		t.Helper()
		return run(t, append([]string{"--config", cfg, "project"}, args...)...)
	}
	ok := func(args ...string) string {
		t.Helper()
		code, out, errOut := cli(args...)
		if code != ExitOK {
			t.Fatalf("project %v: code %d\n%s%s", args, code, out, errOut)
		}
		return out
	}

	out := ok("add", "shop", shop, "--workspace", "dev")
	for _, want := range []string{"Added project shop (" + shop + ")", "Workspace dev has a shell (zsh) and a Claude Code agent", "restarted"} {
		if !strings.Contains(out, want) {
			t.Errorf("add output missing %q:\n%s", want, out)
		}
	}
	if out := ok("list"); !strings.Contains(out, "shop  "+shop+"  1") {
		t.Errorf("list:\n%s", out)
	}
	// The config it wrote is valid (the rest depends on installed tools).
	if _, out, _ := run(t, "--config", cfg, "doctor"); !strings.Contains(out, "[ok  ] config: "+cfg+" (version 1, projects: 1)") || !strings.Contains(out, "[ok  ] project shop: root") {
		t.Errorf("doctor:\n%s", out)
	}

	// Same path, different name: allowed with a warning.
	if _, _, errOut := cli("add", "shop2", shop); !strings.Contains(errOut, "warning: project shop is registered at the same path") {
		t.Errorf("same path: %q", errOut)
	}
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"add", "shop", shop}, ExitFailure, `project "shop" already exists`},
		{[]string{"add", "x", filepath.Join(dir, "missing")}, ExitFailure, "no such file or directory"},
		{[]string{"add", "x"}, ExitUsage, "accepts 2 arg(s)"},
		{[]string{"update", "shop"}, ExitUsage, "give --name or --path"},
		{[]string{"remove", "nope"}, ExitFailure, `project "nope" not found`},
	} {
		if code, _, errOut := cli(tc.args...); code != tc.code || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: %d %q, want %d %q", tc.args, code, errOut, tc.code, tc.want)
		}
	}

	moved := filepath.Join(dir, "shop-moved")
	os.MkdirAll(moved, 0o755)
	if out := ok("update", "shop2", "--name", "outlet", "--path", moved); !strings.Contains(out, "renamed to outlet: path is now "+moved) {
		t.Errorf("update:\n%s", out)
	}

	// A project with tasks keeps its name and is removed only once its
	// tasks are closed.
	tasks := taskCLI{t, cfg}
	tasks.ok("add", "shop", "Fix checkout")
	if code, _, errOut := cli("update", "shop", "--name", "store"); code != ExitFailure || !strings.Contains(errOut, "cannot be renamed") {
		t.Errorf("rename with tasks: %d %q", code, errOut)
	}
	if code, _, errOut := cli("remove", "shop"); code != ExitFailure || !strings.Contains(errOut, "has open tasks T1") {
		t.Errorf("remove with open task: %d %q", code, errOut)
	}
	tasks.ok("cancel", "T1")
	out = ok("remove", "shop")
	for _, want := range []string{"Removed project shop", "Its files at " + shop + " were not touched", "Its 1 closed task(s) stay in the task history"} {
		if !strings.Contains(out, want) {
			t.Errorf("remove output missing %q:\n%s", want, out)
		}
	}
	if b, err := os.ReadFile(filepath.Join(shop, "keep.txt")); err != nil || string(b) != "mine" {
		t.Errorf("project files touched: %q %v", b, err)
	}
	if out := ok("list"); strings.Contains(out, "shop ") || !strings.Contains(out, "outlet") {
		t.Errorf("list after remove:\n%s", out)
	}
	if out := tasks.ok("show", "T1"); !strings.Contains(out, "Fix checkout") {
		t.Errorf("task history lost:\n%s", out)
	}
}

// TestTUIProjects starts DevDock without a config, adds a project from the
// TUI, and removes it again.
func TestTUIProjects(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config", "config.yaml")
	shop := filepath.Join(dir, "shop")
	os.MkdirAll(shop, 0o755)
	s := startTUIIn(t, cfg, shop, 120, 36)
	s.waitFor("No projects yet.", "Press n to add your first project.")
	s.send("n")
	s.waitFor("Add project", shop)
	s.send("\r\r\r") // name and path as suggested, workspace dev: save
	s.waitFor("added project shop ("+shop+")", "shop / dev", "shell", "claude")
	s.send("?")
	s.waitFor("Keys: Workspaces", "add a project, workspace, process, or agent")
	s.send("?")
	s.send("D")
	s.waitFor("p  project shop")
	s.send("p")
	s.waitFor("Remove project shop?")
	s.send("y")
	s.waitFor("removed project shop; its files were not touched", "No projects yet.")
	s.send("q")
	select {
	case <-s.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}
	data, err := os.ReadFile(cfg)
	if err != nil || strings.Contains(string(data), "shop") || !strings.HasPrefix(string(data), "version: 1\n") {
		t.Errorf("config after add and remove: %q %v", data, err)
	}
	if _, err := os.Stat(shop); err != nil {
		t.Errorf("project directory: %v", err)
	}
}

// TestTUIProcesses adds a process from a Makefile suggestion in the TUI,
// runs it, edits it, and removes it.
func TestTUIProcesses(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make is not installed")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "app")
	os.MkdirAll(root, 0o755)
	os.WriteFile(filepath.Join(root, "Makefile"), []byte("hello:\n\t@echo hello-from-make\n"), 0o644)
	cfg := filepath.Join(dir, "config.yaml")
	base := `version: 1
projects:
  - name: app
    path: ` + root + `
    workspaces:
      # Day-to-day work.
      - name: dev
        processes:
          - name: shell
            mode: interactive
            executable: bash
            auto_start: false
`
	os.WriteFile(cfg, []byte(base), 0o600)
	s := startTUI(t, cfg, 120, 40)
	s.waitFor("Workspaces", "app / dev")
	s.send("n")
	s.waitFor("r  process in app/dev")
	s.send("r")
	s.waitFor("Add process to app/dev", "(none: type your own)")
	s.send("\x1b[C") // right: the first suggestion
	s.waitFor("make hello", "Makefile: make hello")
	s.send("\x13") // ctrl+s
	s.waitFor("added process hello; press enter to start it")
	s.send("\t")
	s.send("\r")
	s.waitFor("hello-from-make")
	s.send("e")
	s.waitFor("Edit process hello in app/dev")
	s.send("\x13")
	s.waitFor("saved hello")
	s.send("D")
	s.waitFor("r  process hello")
	s.send("r")
	s.waitFor("Remove process hello from app/dev?")
	s.send("y")
	s.waitFor("removed process hello")
	s.send("q")
	select {
	case <-s.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}
	if data, _ := os.ReadFile(cfg); string(data) != base {
		t.Errorf("config after add, edit, and remove:\n%s", data)
	}
}

// TestTUIMouseAndAgents clicks an agent in a real terminal, then adds an
// agent with the form.
func TestTUIMouseAndAgents(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "app")
	os.MkdirAll(root, 0o755)
	cfg := filepath.Join(dir, "config.yaml")
	base := `version: 1
projects:
  - name: app
    path: ` + root + `
    workspaces:
      - name: dev
        processes:
          - name: shell
            mode: interactive
            executable: bash
            auto_start: false
        agents:
          - name: claude
            provider: claude
            permission_mode: manual
`
	os.WriteFile(cfg, []byte(base), 0o600)
	s := startTUI(t, cfg, 120, 36)
	screen := s.waitFor("[3] Agents", "claude  not started")

	// Click the agent's row (terminal coordinates are 1-based).
	for y, line := range strings.Split(screen, "\n") {
		if x := strings.Index(line, "claude  not started"); x >= 0 {
			s.send(fmt.Sprintf("\x1b[<0;%d;%dM\x1b[<0;%d;%dm", x+1, y+1, x+1, y+1))
			break
		}
	}
	s.waitFor("╭─ claude ─", "Not started; press enter to start it")

	s.send("n")
	s.waitFor("a  agent in app/dev")
	s.send("a")
	s.waitFor("Add agent to app/dev", "asks before every action")
	s.send("reviewer")
	s.send("\x13") // ctrl+s
	s.waitFor("added agent reviewer")
	s.send("q")
	select {
	case <-s.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}
	data, _ := os.ReadFile(cfg)
	want := base + "          - name: reviewer\n            provider: claude\n            permission_mode: manual\n"
	if string(data) != want {
		t.Errorf("config:\n%s\nwant:\n%s", data, want)
	}
}
