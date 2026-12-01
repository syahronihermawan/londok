package cli

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// configureCLI runs commands on a config with comments, to check that
// edits keep them.
type configureCLI struct {
	t        *testing.T
	cfg, dir string
}

const configureBase = `version: 1
# Projects I work on.
projects:
  - name: shop
    path: %s
    workspaces:
      - name: dev
        processes:
          # The database comes first.
          - name: db
            mode: managed
            executable: postgres
            auto_start: false
`

func newConfigureCLI(t *testing.T) configureCLI {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "shop")
	os.MkdirAll(filepath.Join(root, "web"), 0o755)
	os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"scripts": {"dev": "vite", "test": "vitest run"}}`), 0o644)
	os.WriteFile(filepath.Join(root, "pnpm-lock.yaml"), nil, 0o644)
	cfg := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfg, []byte(strings.Replace(configureBase, "%s", root, 1)), 0o600)
	// A task database of its own: other tests use a project "shop" too.
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	return configureCLI{t, cfg, root}
}

func (c configureCLI) run(args ...string) (int, string, string) {
	c.t.Helper()
	return run(c.t, append([]string{"--config", c.cfg}, args...)...)
}

func (c configureCLI) ok(args ...string) string {
	c.t.Helper()
	code, out, errOut := c.run(args...)
	if code != ExitOK {
		c.t.Fatalf("%v: code %d\n%s%s", args, code, out, errOut)
	}
	return out
}

func (c configureCLI) fails(code int, want string, args ...string) {
	c.t.Helper()
	got, _, errOut := c.run(args...)
	if got != code || !strings.Contains(errOut, want) {
		c.t.Errorf("%v: code %d, stderr %q; want %d and %q", args, got, errOut, code, want)
	}
}

func (c configureCLI) file() string {
	c.t.Helper()
	b, err := os.ReadFile(c.cfg)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

func TestProcessCommands(t *testing.T) {
	c := newConfigureCLI(t)
	out := c.ok("process", "add", "shop", "dev", "web", "--dir", "web", "--env", "PORT=5007", "--depends-on", "db",
		"--ready", "log ready in", "--ready-timeout", "45s", "--restart", "on-failure", "--auto-start",
		"--", "pnpm", "run", "dev", "--title", "my shop & co", "$HOME")
	if !strings.Contains(out, `Added process web to shop/dev: pnpm run dev --title 'my shop & co' '$HOME'`) {
		t.Errorf("add output:\n%s", out)
	}
	file := c.file()
	for _, want := range []string{
		"# Projects I work on.", "          # The database comes first.",
		`            args: ["run", "dev", "--title", "my shop & co", "$HOME"]`,
		"            working_dir: web", "              PORT: \"5007\"", "            auto_start: true",
		`            depends_on: ["db"]`, "              log: ready in\n              timeout: 45s", "            restart: on-failure",
	} {
		if !strings.Contains(file, want) {
			t.Errorf("config missing %q:\n%s", want, file)
		}
	}
	if out := c.ok("project", "inspect", "shop"); !strings.Contains(out, "web") {
		t.Errorf("inspect:\n%s", out)
	}

	// Only the flags given change.
	c.ok("process", "edit", "shop", "dev", "web", "--restart", "always", "--unset-env", "PORT", "--depends-on", "")
	file = c.file()
	for _, want := range []string{"restart: always", "log: ready in", "working_dir: web", `"$HOME"`} {
		if !strings.Contains(file, want) {
			t.Errorf("edit lost %q:\n%s", want, file)
		}
	}
	for _, gone := range []string{"PORT", "depends_on"} {
		if strings.Contains(file, gone) {
			t.Errorf("edit kept %q:\n%s", gone, file)
		}
	}
	c.ok("process", "edit", "shop", "dev", "web", "--", "pnpm", "run", "dev", "--host")
	if !strings.Contains(c.file(), `args: ["run", "dev", "--host"]`) {
		t.Errorf("new command:\n%s", c.file())
	}

	// A process others depend on keeps its name and stays.
	c.ok("process", "edit", "shop", "dev", "web", "--depends-on", "db")
	c.fails(ExitFailure, "web depends on db; change that first", "process", "remove", "shop", "dev", "db")
	c.fails(ExitFailure, "web depends on db", "process", "edit", "shop", "dev", "db", "--name", "pg")

	// Suggestions, and adding from one.
	out = c.ok("process", "suggest", "shop", "dev")
	if !strings.Contains(out, "test  pnpm run test  package.json: vitest run") || strings.Contains(out, "dev  pnpm run dev") {
		t.Errorf("suggest:\n%s", out)
	}
	if out := c.ok("process", "add", "shop", "dev", "--script", "test", "--restart", "never"); !strings.Contains(out, "Added process test to shop/dev: pnpm run test") {
		t.Errorf("add --script:\n%s", out)
	}

	c.ok("process", "remove", "shop", "dev", "test")
	if strings.Contains(c.file(), "name: test") {
		t.Error("test was not removed")
	}

	// Usage errors.
	c.fails(ExitUsage, "give the command after --", "process", "add", "shop", "dev", "api")
	c.fails(ExitUsage, "--mode must be managed or interactive", "process", "add", "shop", "dev", "api", "--mode", "daemon", "--", "x")
	c.fails(ExitUsage, `"tcp" (expected port, http, or log)`, "process", "add", "shop", "dev", "api", "--ready", "tcp 80", "--", "x")
	c.fails(ExitUsage, "--ready-timeout needs a ready check", "process", "add", "shop", "dev", "api", "--ready-timeout", "5s", "--", "x")
	c.fails(ExitUsage, "--env \"PORT\": expected KEY=VALUE", "process", "add", "shop", "dev", "api", "--env", "PORT", "--", "x")
	c.fails(ExitFailure, `no script "lint"`, "process", "add", "shop", "dev", "--script", "lint")
	c.fails(ExitFailure, `no script "run"`, "process", "add", "shop", "dev", "--script", "run")
	c.fails(ExitFailure, "restart applies to managed processes only", "process", "add", "shop", "dev", "tty", "--mode", "interactive", "--restart", "always", "--", "bash")
	// The shell warning.
	if _, _, errOut := c.run("process", "add", "shop", "dev", "both", "--", "pnpm", "build", "&&", "pnpm", "preview"); !strings.Contains(errOut, "warning: && (run the next command) mean nothing without a shell") {
		t.Errorf("no shell warning: %q", errOut)
	}
}

func TestWorkspaceCommands(t *testing.T) {
	c := newConfigureCLI(t)
	c.ok("workspace", "add", "shop", "ci", "--no-agent")
	if out := c.ok("workspace", "list", "shop"); !strings.Contains(out, "shop     ci         shell") {
		t.Errorf("list:\n%s", out)
	}
	c.fails(ExitFailure, "already has a workspace ci", "workspace", "add", "shop", "ci")
	c.ok("workspace", "remove", "shop", "ci")
	if strings.Contains(c.file(), "name: ci") || !strings.Contains(c.file(), "# The database comes first.") {
		t.Errorf("after remove:\n%s", c.file())
	}
	c.fails(ExitFailure, `workspace "nope" in project "shop": not found`, "workspace", "remove", "shop", "nope")
}

func TestAgentCommands(t *testing.T) {
	c := newConfigureCLI(t)
	out := c.ok("agent", "add", "shop", "dev", "fixer", "--headless", "--tools", "Read,Grep,Edit")
	if !strings.Contains(out, "Added agent fixer to shop/dev (headless, permission mode manual).") {
		t.Errorf("add:\n%s", out)
	}
	if file := c.file(); !strings.Contains(file, "max_budget_usd: 1") || !strings.Contains(file, `allowed_tools: ["Read", "Grep", "Edit"]`) {
		t.Errorf("config:\n%s", file)
	}

	// Raising what an agent may do without asking needs --yes in a script.
	c.fails(ExitFailure, "pass --yes to confirm", "agent", "edit", "shop", "dev", "fixer", "--permission-mode", "acceptEdits")
	if strings.Contains(c.file(), "acceptEdits") {
		t.Fatal("saved without confirmation")
	}
	_, _, errOut := c.run("agent", "edit", "shop", "dev", "fixer", "--permission-mode", "acceptEdits", "--yes")
	if !strings.Contains(errOut, "warning: acceptEdits: file edits are made without asking you") || !strings.Contains(c.file(), "permission_mode: acceptEdits") {
		t.Errorf("--yes: %q\n%s", errOut, c.file())
	}
	// A risk the agent already had is not asked about again.
	c.ok("agent", "edit", "shop", "dev", "fixer", "--budget", "2")
	if !strings.Contains(c.file(), "max_budget_usd: 2") || !strings.Contains(c.file(), "acceptEdits") {
		t.Errorf("budget edit:\n%s", c.file())
	}

	// On a terminal, the question is asked.
	answer := "n"
	old := confirmPrompt
	confirmPrompt = func(out io.Writer, q string) (bool, error) { return answer == "y", nil }
	t.Cleanup(func() { confirmPrompt = old })
	c.fails(ExitFailure, "not saved", "agent", "edit", "shop", "dev", "fixer", "--tools", "Bash")
	answer = "y"
	c.ok("agent", "edit", "shop", "dev", "fixer", "--tools", "Bash")
	if !strings.Contains(c.file(), `allowed_tools: ["Bash"]`) {
		t.Errorf("tools:\n%s", c.file())
	}

	c.fails(ExitFailure, "bypassPermissions", "agent", "add", "shop", "dev", "bad", "--permission-mode", "bypassPermissions", "--yes")
	c.fails(ExitFailure, "headless agents need a task", "agent", "add", "shop", "dev", "bad", "--headless", "--auto-start")
	c.fails(ExitFailure, "a budget applies to headless agents only", "agent", "add", "shop", "dev", "bad", "--budget", "1")

	// An agent with an open task keeps its name.
	taskCLI{t, c.cfg}.ok("add", "shop", "Fix it", "--workspace", "dev")
	taskCLI{t, c.cfg}.ok("assign", "T1", "dev/fixer")
	c.fails(ExitFailure, "open tasks T1 are assigned to fixer", "agent", "edit", "shop", "dev", "fixer", "--name", "helper")
	c.fails(ExitFailure, "open tasks T1 are assigned to fixer", "agent", "remove", "shop", "dev", "fixer")
	taskCLI{t, c.cfg}.ok("cancel", "T1")
	c.ok("agent", "remove", "shop", "dev", "fixer")
	if strings.Contains(c.file(), "fixer") || !strings.Contains(c.file(), "# Projects I work on.") {
		t.Errorf("after remove:\n%s", c.file())
	}
}

// An agent's env runs a second account of a provider.
func TestAgentEnvCommands(t *testing.T) {
	c := newConfigureCLI(t)
	c.ok("agent", "add", "shop", "dev", "personal", "--env", "CLAUDE_CONFIG_DIR=/home/me/.claude-personal", "--env", "B=1")
	if file := c.file(); !strings.Contains(file, "env:\n              B: \"1\"\n              CLAUDE_CONFIG_DIR: /home/me/.claude-personal\n") {
		t.Errorf("add:\n%s", file)
	}
	c.ok("agent", "edit", "shop", "dev", "personal", "--unset-env", "B")
	if file := c.file(); strings.Contains(file, "B: ") || !strings.Contains(file, "CLAUDE_CONFIG_DIR: /home/me/.claude-personal") {
		t.Errorf("unset:\n%s", file)
	}
	c.ok("agent", "edit", "shop", "dev", "personal", "--model", "haiku")
	if !strings.Contains(c.file(), "CLAUDE_CONFIG_DIR") {
		t.Errorf("an edit without --env dropped it:\n%s", c.file())
	}
	c.fails(ExitUsage, "expected KEY=VALUE", "agent", "edit", "shop", "dev", "personal", "--env", "NOVALUE")
}

// agent conversations lists what the TUI can resume, from the provider's
// records in the agent's configuration directory.
func TestAgentConversationsCommand(t *testing.T) {
	c := newConfigureCLI(t)
	home := t.TempDir()
	c.ok("agent", "add", "shop", "dev", "personal", "--env", "CLAUDE_CONFIG_DIR="+home)
	if out := c.ok("agent", "conversations", "shop", "dev", "personal"); !strings.Contains(out, "No earlier conversations for personal in shop/dev.") {
		t.Errorf("none:\n%s", out)
	}
	dir := filepath.Join(home, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(c.dir, "-"))
	os.MkdirAll(dir, 0o700)
	id := "0f0e0d0c-0b0a-4908-8706-050403020100"
	os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(`{"type":"user","message":{"role":"user","content":"fix the build"}}`+"\n"), 0o600)
	if out := c.ok("agent", "conversations", "shop", "dev", "personal"); !strings.Contains(out, id) || !strings.Contains(out, "fix the build") {
		t.Errorf("list:\n%s", out)
	}
	c.ok("agent", "add", "shop", "dev", "oc", "--provider", "opencode", "--model", "opencode/free")
	c.fails(ExitFailure, "the opencode provider cannot resume conversations", "agent", "conversations", "shop", "dev", "oc")
}

func TestOpencodeAgentCommands(t *testing.T) {
	c := newConfigureCLI(t)
	c.fails(ExitFailure, "model is required for opencode", "agent", "add", "shop", "dev", "oc", "--provider", "opencode")
	out := c.ok("agent", "add", "shop", "dev", "oc", "--provider", "opencode", "--model", "opencode/free", "--provider-agent", "plan", "--headless")
	if !strings.Contains(out, "Added agent oc to shop/dev (headless, permission mode ask).") {
		t.Errorf("add:\n%s", out)
	}
	file := c.file()
	if !strings.Contains(file, "provider_agent: plan") || !strings.Contains(file, "permission_mode: ask") || strings.Contains(file, "max_budget_usd") {
		t.Errorf("config:\n%s", file)
	}
	_, _, errOut := c.run("agent", "edit", "shop", "dev", "oc", "--tools", "edit,bash(git status*)", "--yes")
	if !strings.Contains(errOut, "warning: edit: file edits are made without asking you") || !strings.Contains(c.file(), `allowed_tools: ["edit", "bash(git status*)"]`) {
		t.Errorf("tools: %q\n%s", errOut, c.file())
	}
	c.fails(ExitFailure, "max_budget_usd is not supported by opencode", "agent", "edit", "shop", "dev", "oc", "--budget", "1")
	// Changing the provider takes the new one's permission mode and drops
	// the agent, which Claude Code does not have.
	c.ok("agent", "edit", "shop", "dev", "oc", "--provider", "claude", "--tools", "")
	if file := c.file(); strings.Contains(file, "provider_agent") || !strings.Contains(file, "permission_mode: manual") {
		t.Errorf("after switching to claude:\n%s", file)
	}
}

func TestWorkspaceAddTools(t *testing.T) {
	c := newConfigureCLI(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "nvim"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if out := c.ok("workspace", "add", "shop", "review", "--no-agent"); !strings.Contains(out, "Added workspace shop/review with nvim.") {
		t.Errorf("add:\n%s", out)
	}
	file := c.file()
	if !strings.Contains(file, "      - name: review\n        processes:\n          - name: shell") ||
		!strings.Contains(file, "          - name: nvim\n            mode: interactive\n            executable: nvim\n            auto_start: false\n") ||
		strings.Contains(file, "lazygit") {
		t.Errorf("config:\n%s", file)
	}
	if out := c.ok("workspace", "add", "shop", "bare", "--no-agent", "--no-tools"); !strings.Contains(out, "Added workspace shop/bare.") {
		t.Errorf("add --no-tools:\n%s", out)
	}
}
