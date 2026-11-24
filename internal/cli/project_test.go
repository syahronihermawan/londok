package cli

import (
	"os"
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
	s.waitFor("Keys: Workspaces", "remove project")
	s.send("?")
	s.send("D")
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
