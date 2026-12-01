package config

import (
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

var webSpec = app.ProcessSpec{Name: "web", Mode: domain.ModeManaged, Executable: "pnpm", Args: []string{"run", "dev", "--port", "5007"},
	WorkingDir: "frontend", Env: map[string]string{"PORT": "5007", "NODE_ENV": "development"}}

func TestAddProcess(t *testing.T) {
	f := testFile(t, editBase)
	if err := f.SaveProcess("api", "dev", "", webSpec); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(editBase, `            args: ["run", "."]
`, `            args: ["run", "."]
          - name: web
            mode: managed
            executable: pnpm
            args: ["run", "dev", "--port", "5007"]
            working_dir: frontend
            env:
              NODE_ENV: development
              PORT: "5007"
            auto_start: false
`, 1)
	if got := f.read(t); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	cfg, err := Load(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cfg.Project("api")
	ws, _ := p.Workspace("dev")
	if def := ws.Processes[1]; def.WorkingDir != "/srv/api/frontend" || def.Env["PORT"] != "5007" || def.AutoStart {
		t.Errorf("read back: %+v", def)
	}
	if err := f.RemoveProcess("api", "dev", "web"); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); got != editBase {
		t.Errorf("after remove:\n%s", got)
	}
}

func TestEditProcess(t *testing.T) {
	f := testFile(t, editBase)
	spec, comments, err := f.Process("web", "dev", "server")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Executable != "npm" || len(spec.Args) != 1 || spec.Args[0] != "start" || !spec.AutoStart || !comments {
		t.Errorf("process = %+v, comments %v", spec, comments)
	}
	spec.Name, spec.Args, spec.AutoStart = "app", []string{"run", "serve"}, false
	if err := f.SaveProcess("web", "dev", "server", spec); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(editBase, `          - name: server
            mode: managed
            executable: npm
            args: ["start"]
            # auto_start: true
`, `          - name: app
            mode: managed
            executable: npm
            args: ["run", "serve"]
            auto_start: false
`, 1)
	if got := f.read(t); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, comments, _ := f.Process("web", "dev", "app"); comments {
		t.Error("the rewritten process still reports comments")
	}
	if _, _, err := f.Process("web", "dev", "nope"); err == nil {
		t.Error("missing process read")
	}
}

func TestWorkspaces(t *testing.T) {
	f := testFile(t, editBase)
	if err := f.AddWorkspace("api", app.NewWorkspace{Name: "ci", Shell: "bash", NoAgent: true}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cfg.Project("api")
	if ws, ok := p.Workspace("ci"); !ok || len(ws.Processes) != 1 || ws.Processes[0].Name != "shell" || len(ws.Agents) != 0 {
		t.Errorf("workspace = %+v", ws)
	}
	if err := f.RemoveWorkspace("api", "ci"); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); got != editBase {
		t.Errorf("after remove:\n%s", got)
	}
	// Removing a project's only workspace leaves it without workspaces.
	if err := f.RemoveWorkspace("docs", "dev"); err != nil {
		t.Fatal(err)
	}
	cfg, _ = Load(f.Path)
	if p, _ := cfg.Project("docs"); len(p.Workspaces) != 0 {
		t.Errorf("docs = %+v", p)
	}
	// And a workspace can be added to it again.
	if err := f.AddWorkspace("docs", app.NewWorkspace{Name: "dev", Shell: "zsh"}); err != nil {
		t.Fatal(err)
	}
	cfg, _ = Load(f.Path)
	if p, _ := cfg.Project("docs"); len(p.Workspaces) != 1 || len(p.Workspaces[0].Agents) != 1 {
		t.Errorf("docs = %+v", p)
	}
}

func TestAddProcessToWorkspaceWithoutProcesses(t *testing.T) {
	base := `version: 1
projects:
  - name: app
    path: /app
    workspaces:
      - name: dev
        agents:
          - name: claude
            provider: claude
      - name: ci
        processes:
          - name: test
            mode: managed
            executable: go
`
	f := testFile(t, base)
	if err := f.SaveProcess("app", "dev", "", app.ProcessSpec{Name: "web", Mode: domain.ModeInteractive, Executable: "bash"}); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(base, "            provider: claude\n", `            provider: claude
        processes:
          - name: web
            mode: interactive
            executable: bash
            auto_start: false
`, 1)
	if got := f.read(t); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestNestedEditRefusals(t *testing.T) {
	f := testFile(t, editBase)
	for _, err := range []error{
		f.SaveProcess("web", "nope", "", webSpec),
		f.SaveProcess("nope", "dev", "", webSpec),
		f.RemoveProcess("web", "dev", "nope"),
		f.RemoveWorkspace("web", "nope"),
	} {
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Errorf("err = %v", err)
		}
	}
	// The only process of a workspace without agents: the workspace would
	// be invalid, so the edit is refused.
	if err := f.RemoveProcess("web", "dev", "server"); err == nil || !strings.Contains(err.Error(), "would make the config invalid") {
		t.Errorf("last process: %v", err)
	}
	dup := webSpec
	dup.Name = "server"
	if err := f.SaveProcess("web", "dev", "", dup); err == nil || !strings.Contains(err.Error(), "duplicate process name") {
		t.Errorf("duplicate: %v", err)
	}
	bad := webSpec
	bad.Args = []string{"a\nb"}
	if err := f.SaveProcess("web", "dev", "", bad); err == nil || !strings.Contains(err.Error(), "line breaks") {
		t.Errorf("line break: %v", err)
	}
	flow := testFile(t, "version: 1\nprojects:\n  - name: a\n    path: /a\n    workspaces:\n      - {name: dev, processes: [{name: x, mode: managed, executable: y}]}\n")
	if err := flow.SaveProcess("a", "dev", "", webSpec); err == nil || !strings.Contains(err.Error(), "block mappings") {
		t.Errorf("flow: %v", err)
	}
	if got := f.read(t); got != editBase {
		t.Errorf("refused edits changed the file:\n%s", got)
	}
}

func TestNestedEditsOnExampleConfig(t *testing.T) {
	data, err := os.ReadFile("../../configs/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := testFile(t, string(data))
	cfg, err := Load(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	p, ws := cfg.Projects[0], cfg.Projects[0].Workspaces[0]
	if err := f.SaveProcess(p.Name, ws.Name, "", webSpec); err != nil {
		t.Fatal(err)
	}
	if err := f.RemoveProcess(p.Name, ws.Name, "web"); err != nil {
		t.Fatal(err)
	}
	if err := f.AddWorkspace(p.Name, app.NewWorkspace{Name: "extra", Shell: "bash"}); err != nil {
		t.Fatal(err)
	}
	if err := f.RemoveWorkspace(p.Name, "extra"); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); got != string(data) {
		t.Errorf("edits did not undo cleanly:\n%s", got)
	}
}

func TestProcessColor(t *testing.T) {
	f := testFile(t, editBase)
	spec := webSpec
	spec.NoColor = true
	if err := f.SaveProcess("api", "dev", "", spec); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.read(t), "            color: false\n") {
		t.Errorf("no color line:\n%s", f.read(t))
	}
	cfg, _ := Load(f.Path)
	p, _ := cfg.Project("api")
	ws, _ := p.Workspace("dev")
	if !ws.Processes[1].NoColor || ws.Processes[0].NoColor {
		t.Errorf("processes = %+v", ws.Processes)
	}
	read, _, err := f.Process("api", "dev", "web")
	if err != nil || !read.NoColor {
		t.Errorf("read back = %+v %v", read, err)
	}
}

var fixerSpec = app.AgentSpec{Name: "fixer", Provider: "claude", Mode: domain.ModeHeadless, PermissionMode: "acceptEdits",
	AllowedTools: []string{"Read", "Bash(git status:*)"}, MaxBudgetUSD: 0.5, Model: "haiku"}

func TestAgents(t *testing.T) {
	f := testFile(t, editBase)
	// The workspace has no agents key yet: it is added.
	if err := f.SaveAgent("api", "dev", "", fixerSpec); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(editBase, `            args: ["run", "."]
`, `            args: ["run", "."]
        agents:
          - name: fixer
            provider: claude
            mode: headless
            permission_mode: acceptEdits
            model: haiku
            allowed_tools: ["Read", "Bash(git status:*)"]
            max_budget_usd: 0.5
`, 1)
	if got := f.read(t); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	read, comments, err := f.Agent("api", "dev", "fixer")
	if err != nil || comments || read.Mode != domain.ModeHeadless || read.MaxBudgetUSD != 0.5 || len(read.AllowedTools) != 2 || read.Model != "haiku" {
		t.Errorf("read = %+v %v %v", read, comments, err)
	}
	edited := fixerSpec
	edited.Name, edited.Mode, edited.MaxBudgetUSD, edited.PermissionMode, edited.AllowedTools = "helper", domain.ModeInteractive, 0, "manual", nil
	if err := f.SaveAgent("api", "dev", "fixer", edited); err != nil {
		t.Fatal(err)
	}
	cfg, _ := Load(f.Path)
	p, _ := cfg.Project("api")
	ws, _ := p.Workspace("dev")
	if len(ws.Agents) != 1 || ws.Agents[0].Name != "helper" || ws.Agents[0].Mode != domain.ModeInteractive || ws.Agents[0].PermissionMode != "manual" {
		t.Errorf("agents = %+v", ws.Agents)
	}
	if err := f.RemoveAgent("api", "dev", "helper"); err != nil {
		t.Fatal(err)
	}
	// The empty agents key stays behind, and reads as no agents.
	cfg, _ = Load(f.Path)
	p, _ = cfg.Project("api")
	if ws, _ := p.Workspace("dev"); len(ws.Agents) != 0 || len(ws.Processes) != 1 {
		t.Errorf("after remove: %+v", ws)
	}
}

// An agent's env is written sorted, read back, and removed when emptied.
func TestAgentEnv(t *testing.T) {
	f := testFile(t, editBase)
	spec := app.AgentSpec{Name: "personal", Provider: "claude", Mode: domain.ModeInteractive,
		Env: map[string]string{"CLAUDE_CONFIG_DIR": "/home/me/.claude-personal", "B": "two words"}}
	if err := f.SaveAgent("api", "dev", "", spec); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); !strings.Contains(got, `          - name: personal
            provider: claude
            permission_mode: manual
            env:
              B: two words
              CLAUDE_CONFIG_DIR: /home/me/.claude-personal
`) {
		t.Errorf("got:\n%s", got)
	}
	read, _, err := f.Agent("api", "dev", "personal")
	if err != nil || !maps.Equal(read.Env, spec.Env) {
		t.Errorf("read = %+v %v", read, err)
	}
	cfg, _ := Load(f.Path)
	p, _ := cfg.Project("api")
	ws, _ := p.Workspace("dev")
	if !maps.Equal(ws.Agents[0].Env, spec.Env) {
		t.Errorf("loaded env = %v", ws.Agents[0].Env)
	}

	spec.Env = nil
	if err := f.SaveAgent("api", "dev", "personal", spec); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); strings.Contains(got, "env:") {
		t.Errorf("env kept:\n%s", got)
	}

	spec.Env = map[string]string{"A=B": "x"}
	if err := f.SaveAgent("api", "dev", "personal", spec); err == nil || !strings.Contains(err.Error(), `invalid environment variable name "A=B"`) {
		t.Errorf("bad name: %v", err)
	}
	spec.Env = map[string]string{"A": "x\ny"}
	if err := f.SaveAgent("api", "dev", "personal", spec); err == nil || !strings.Contains(err.Error(), "line breaks") {
		t.Errorf("line break: %v", err)
	}
}

func TestAgentRefusals(t *testing.T) {
	f := testFile(t, editBase)
	bad := fixerSpec
	bad.PermissionMode = "bypassPermissions"
	if err := f.SaveAgent("api", "dev", "", bad); err == nil || !strings.Contains(err.Error(), "bypassPermissions") {
		t.Errorf("bypass: %v", err)
	}
	bad = fixerSpec
	bad.Mode, bad.MaxBudgetUSD = domain.ModeInteractive, 1
	if err := f.SaveAgent("api", "dev", "", bad); err == nil || !strings.Contains(err.Error(), "headless agents only") {
		t.Errorf("budget on interactive: %v", err)
	}
	if got := f.read(t); got != editBase {
		t.Errorf("refused edits changed the file:\n%s", got)
	}
}

func TestAgentEditsOnExampleConfig(t *testing.T) {
	data, err := os.ReadFile("../../configs/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := testFile(t, string(data))
	cfg, _ := Load(f.Path)
	p, ws := cfg.Projects[0], cfg.Projects[0].Workspaces[0]
	if err := f.SaveAgent(p.Name, ws.Name, "", fixerSpec); err == nil {
		// The example already has a "fixer"; use another name.
		t.Fatal("duplicate agent accepted")
	}
	spec := fixerSpec
	spec.Name = "extra"
	if err := f.SaveAgent(p.Name, ws.Name, "", spec); err != nil {
		t.Fatal(err)
	}
	if err := f.RemoveAgent(p.Name, ws.Name, "extra"); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); got != string(data) {
		t.Errorf("edits did not undo cleanly:\n%s", got)
	}
}

func TestProcessReadinessAndRestart(t *testing.T) {
	f := testFile(t, editBase)
	spec := webSpec
	spec.DependsOn = []string{"server"}
	spec.Ready = domain.ReadyCheck{HTTP: "http://localhost:5007/", Timeout: 90 * time.Second}
	spec.Restart = domain.RestartOnFailure
	if err := f.SaveProcess("api", "dev", "", spec); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`            depends_on: ["server"]`, "            ready:\n              http: http://localhost:5007/\n              timeout: 1m30s", "            restart: on-failure"} {
		if !strings.Contains(f.read(t), want) {
			t.Errorf("missing %q:\n%s", want, f.read(t))
		}
	}
	read, _, err := f.Process("api", "dev", "web")
	if err != nil || read.Restart != domain.RestartOnFailure || read.Ready != spec.Ready || len(read.DependsOn) != 1 {
		t.Errorf("read back = %+v %v", read, err)
	}
	cfg, _ := Load(f.Path)
	p, _ := cfg.Project("api")
	ws, _ := p.Workspace("dev")
	if def := ws.Processes[1]; def.Ready.Wait() != 90*time.Second || def.DependsOn[0] != "server" {
		t.Errorf("def = %+v", def)
	}
	// Removing what web depends on would leave an unknown dependency.
	if err := f.RemoveProcess("api", "dev", "server"); err == nil || !strings.Contains(err.Error(), `depends on "server"`) {
		t.Errorf("remove a dependency: %v", err)
	}
}

func TestOpencodeAgent(t *testing.T) {
	f := testFile(t, editBase)
	spec := app.AgentSpec{Name: "oc", Provider: "opencode", Mode: domain.ModeInteractive, Model: "opencode/deepseek-v4.1-flash-free",
		ProviderAgent: "plan", AllowedTools: []string{"bash(git status*)"}}
	if err := f.SaveAgent("api", "dev", "", spec); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); !strings.Contains(got, `          - name: oc
            provider: opencode
            provider_agent: plan
            permission_mode: ask
            model: opencode/deepseek-v4.1-flash-free
            allowed_tools: ["bash(git status*)"]
`) {
		t.Errorf("got:\n%s", got)
	}
	read, _, err := f.Agent("api", "dev", "oc")
	if err != nil || read.ProviderAgent != "plan" || read.PermissionMode != "ask" {
		t.Errorf("read = %+v, %v", read, err)
	}
	cfg, err := Load(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cfg.Project("api")
	ws, _ := p.Workspace("dev")
	if a := ws.Agents[0]; a.ProviderAgent != "plan" || a.PermissionMode != "ask" || a.Provider != "opencode" {
		t.Errorf("agent = %+v", a)
	}
}
