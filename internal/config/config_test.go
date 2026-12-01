package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/domain"
)

func fakeHome() (string, error) { return "/home/test", nil }

func noHome() (string, error) { return "", errors.New("$HOME is not defined") }

// TestExampleConfigIsValid uses the shipped example as a golden fixture so it
// cannot drift from the schema.
func TestExampleConfigIsValid(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "configs", "config.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse("config.example.yaml", data, fakeHome)
	if err != nil {
		t.Fatalf("example config is invalid: %v", err)
	}
	want := &Config{
		Path:          "config.example.yaml",
		Version:       1,
		Orchestration: Orchestration{MaxAgents: 2},
		UI:            DefaultUI,
		Projects: []domain.Project{{
			Name:     "example-app",
			RootPath: "/home/test/Projects/example-app",
			Workspaces: []domain.Workspace{{
				Name: "development",
				Processes: []domain.ProcessDefinition{
					{
						Name:       "frontend",
						Executable: "pnpm",
						Args:       []string{"run", "dev"},
						WorkingDir: "/home/test/Projects/example-app",
						Env:        map[string]string{"PORT": "3000"},
						Mode:       domain.ModeManaged,
						AutoStart:  true,
					},
					{
						Name:       "backend",
						Executable: "go",
						Args:       []string{"run", "./cmd/api"},
						WorkingDir: "/home/test/Projects/example-api",
						Mode:       domain.ModeManaged,
						AutoStart:  true,
					},
					{
						Name:       "unit-tests",
						Executable: "pnpm",
						Args:       []string{"run", "test"},
						WorkingDir: "/home/test/Projects/example-app",
						Mode:       domain.ModeManaged,
						AutoStart:  false,
					},
					{
						Name:       "shell",
						Executable: "bash",
						WorkingDir: "/home/test/Projects/example-app",
						Mode:       domain.ModeInteractive,
						AutoStart:  false,
					},
				},
				Agents: []domain.AgentDefinition{
					{
						Name:           "claude",
						Provider:       "claude",
						Mode:           domain.ModeInteractive,
						WorkingDir:     "/home/test/Projects/example-app",
						PermissionMode: "manual",
					},
					{
						Name:           "fixer",
						Provider:       "claude",
						Mode:           domain.ModeHeadless,
						WorkingDir:     "/home/test/Projects/example-app",
						PermissionMode: "manual",
						AllowedTools:   []string{"Read", "Grep", "Edit"},
						MaxBudgetUSD:   1,
					},
				},
			}},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Parse(example) mismatch\n got: %+v\nwant: %+v", got, want)
	}
}

func TestParseDefaultsAndPaths(t *testing.T) {
	const src = `
version: 1
projects:
  - name: app
    path: /srv/app/
    workspaces:
      - name: dev
        processes:
          - name: default-dir
            mode: managed
            executable: ./bin/server
          - name: absolute-dir
            mode: managed
            executable: make
            working_dir: /tmp/../opt/other
          - name: home-dir
            mode: interactive
            executable: bash
            working_dir: ~/scratch
          - name: numeric-values
            mode: managed
            executable: server
            args: [--port, 8080]
            env:
              PORT: 8080
`
	cfg, err := Parse("test.yaml", []byte(src), fakeHome)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := cfg.Project("app")
	if !ok {
		t.Fatal("project app not found")
	}
	if p.RootPath != "/srv/app" {
		t.Errorf("RootPath = %q, want cleaned /srv/app", p.RootPath)
	}
	procs := p.Workspaces[0].Processes
	tests := []struct {
		idx        int
		workingDir string
	}{
		{0, "/srv/app"},
		{1, "/opt/other"},
		{2, "/home/test/scratch"},
	}
	for _, tt := range tests {
		if got := procs[tt.idx].WorkingDir; got != tt.workingDir {
			t.Errorf("%s WorkingDir = %q, want %q", procs[tt.idx].Name, got, tt.workingDir)
		}
	}
	if !procs[0].AutoStart {
		t.Error("AutoStart should default to true")
	}
	if procs[0].Executable != "./bin/server" {
		t.Errorf("Executable = %q, want it kept as written", procs[0].Executable)
	}
	if got := procs[3].Args; !reflect.DeepEqual(got, []string{"--port", "8080"}) {
		t.Errorf("Args = %q", got)
	}
	if got := procs[3].Env["PORT"]; got != "8080" {
		t.Errorf("Env[PORT] = %q, want 8080", got)
	}
	if _, ok := cfg.Project("missing"); ok {
		t.Error("Project(missing) found")
	}
}

func TestParseNoProjects(t *testing.T) {
	cfg, err := Parse("test.yaml", []byte("version: 1\n"), fakeHome)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Projects) != 0 {
		t.Fatalf("Projects = %v, want none", cfg.Projects)
	}
}

// wantProblem matches a problem by line and message substring.
type wantProblem struct {
	line int
	msg  string
}

func TestParseInvalid(t *testing.T) {
	tests := []struct {
		name string
		src  string
		home func() (string, error)
		want []wantProblem
	}{
		{
			name: "empty file",
			src:  "",
			want: []wantProblem{{0, "config is empty"}},
		},
		{
			name: "comments only",
			src:  "# nothing here\n",
			want: []wantProblem{{0, "config is empty"}},
		},
		{
			name: "syntax error",
			src:  "version: 1\nprojects: [\n",
			want: []wantProblem{{2, "did not find expected node content"}},
		},
		{
			name: "top level sequence",
			src:  "- version: 1\n",
			want: []wantProblem{{1, "top level must be a mapping"}},
		},
		{
			name: "multiple documents",
			src:  "version: 1\n---\nversion: 1\n",
			want: []wantProblem{{2, "multiple YAML documents"}},
		},
		{
			name: "missing version",
			src:  "projects: []\n",
			want: []wantProblem{{1, "version is required"}},
		},
		{
			name: "unsupported version reported before unknown fields",
			src:  "version: 2\nfuture_field: true\n",
			want: []wantProblem{{1, "unsupported version 2 (supported: 1)"}},
		},
		{
			name: "version wrong type",
			src:  "version: one\n",
			want: []wantProblem{{1, "cannot unmarshal"}},
		},
		{
			name: "unknown fields and type errors collected",
			src: `version: 1
projects:
  - name: app
    path: /app
    colour: blue
    workspaces:
      - name: dev
        processes:
          - name: web
            mode: managed
            executable: web
            auto_start: maybe
`,
			want: []wantProblem{
				{5, `unknown field "colour"`},
				{12, "cannot unmarshal"},
			},
		},
		{
			name: "semantic problems collected",
			src: `version: 1
projects:
  - name: App
    path: relative/path
    workspaces:
      - name: dev
        processes: []
  - name: ok
    path: /ok
    workspaces:
      - name: dev
        processes:
          - name: web
            mode: pty
            executable: ""
          - name: web
            executable: web
            env:
              "A=B": x
`,
			want: []wantProblem{
				{3, "invalid name \"App\""},
				{4, `path "relative/path" must be absolute`},
				{7, "at least one process"},
				{14, `unsupported mode "pty"`},
				{15, "executable is required"},
				{16, `duplicate process name "web" (first defined at line 13)`},
				{16, "mode is required"},
				{19, `invalid environment variable name "A=B"`},
			},
		},
		{
			name: "duplicate project and workspace names",
			src: `version: 1
projects:
  - name: app
    path: /a
    workspaces:
      - name: dev
        processes: [{name: p, mode: managed, executable: x}]
      - name: dev
        processes: [{name: p, mode: managed, executable: x}]
  - name: app
    path: /b
`,
			want: []wantProblem{
				{8, `duplicate workspace name "dev" (first defined at line 6)`},
				{10, `duplicate project name "app" (first defined at line 3)`},
			},
		},
		{
			name: "missing name and path",
			src:  "version: 1\nprojects:\n  - workspaces: []\n",
			want: []wantProblem{
				{3, "name is required"},
				{3, "path is required"},
			},
		},
		{
			name: "tilde user not supported",
			src:  "version: 1\nprojects:\n  - name: app\n    path: ~bob/app\n",
			want: []wantProblem{{4, `only ~ and ~/ are supported`}},
		},
		{
			name: "home unavailable",
			src:  "version: 1\nprojects:\n  - name: app\n    path: ~/app\n",
			home: noHome,
			want: []wantProblem{{4, "$HOME is not defined"}},
		},
		{
			name: "NUL bytes rejected",
			src: `version: 1
projects:
  - name: app
    path: /app
    workspaces:
      - name: dev
        processes:
          - name: p
            mode: managed
            executable: "a\0b"
            args: ["ok", "x\0y"]
`,
			want: []wantProblem{
				{10, "NUL"},
				{11, "NUL"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := tt.home
			if home == nil {
				home = fakeHome
			}
			_, err := Parse("test.yaml", []byte(tt.src), home)
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("Parse error = %v, want *ValidationError", err)
			}
			if len(verr.Problems) != len(tt.want) {
				t.Fatalf("got %d problems, want %d:\n%v", len(verr.Problems), len(tt.want), err)
			}
			for _, w := range tt.want {
				if !hasProblem(verr.Problems, w) {
					t.Errorf("missing problem at line %d containing %q; got:\n%v", w.line, w.msg, err)
				}
			}
		})
	}
}

func hasProblem(problems []Problem, w wantProblem) bool {
	for _, p := range problems {
		if p.Line == w.line && strings.Contains(p.Message, w.msg) {
			return true
		}
	}
	return false
}

func TestValidationErrorMessage(t *testing.T) {
	one := &ValidationError{Source: "c.yaml", Problems: []Problem{{Line: 3, Field: "projects[0].name", Message: "bad"}}}
	if got, want := one.Error(), "invalid config c.yaml: line 3: projects[0].name: bad"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	many := &ValidationError{Source: "c.yaml", Problems: []Problem{{Message: "a"}, {Line: 2, Message: "b"}}}
	if got, want := many.Error(), "invalid config c.yaml: 2 problems:\n  - a\n  - line 2: b"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestFieldPathString(t *testing.T) {
	p := fieldPath{"projects", 0, "workspaces", 2, "env", "PORT"}
	if got, want := p.String(), "projects[0].workspaces[2].env.PORT"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()

	t.Run("not found", func(t *testing.T) {
		_, err := Load(filepath.Join(dir, "missing.yaml"))
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Load error = %v, want fs.ErrNotExist", err)
		}
		if !strings.Contains(err.Error(), "config.example.yaml") {
			t.Errorf("error %q should point to the example config", err)
		}
	})

	t.Run("valid", func(t *testing.T) {
		path := filepath.Join(dir, "config.yaml")
		if err := os.WriteFile(path, []byte("version: 1\nprojects:\n  - name: app\n    path: /app\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Path != path || len(cfg.Projects) != 1 {
			t.Fatalf("Load = %+v", cfg)
		}
	})
}

func TestParseAgents(t *testing.T) {
	const src = `
version: 1
projects:
  - name: app
    path: /srv/app
    workspaces:
      - name: dev
        agents:
          - name: claude
            provider: claude
          - name: reviewer
            provider: claude
            working_dir: sub
            model: haiku
            permission_mode: plan
            allowed_tools: [Read, "Bash(git *)"]
            auto_start: true
`
	cfg, err := Parse("test.yaml", []byte(src), fakeHome)
	if err != nil {
		t.Fatal(err)
	}
	agents := cfg.Projects[0].Workspaces[0].Agents
	want := []domain.AgentDefinition{
		{Name: "claude", Provider: "claude", Mode: domain.ModeInteractive, WorkingDir: "/srv/app", PermissionMode: "manual"},
		{Name: "reviewer", Provider: "claude", Mode: domain.ModeInteractive, WorkingDir: "/srv/app/sub", Model: "haiku",
			PermissionMode: "plan", AllowedTools: []string{"Read", "Bash(git *)"}, AutoStart: true},
	}
	if !reflect.DeepEqual(agents, want) {
		t.Errorf("agents = %+v\nwant %+v", agents, want)
	}
}

func TestParseAgentsInvalid(t *testing.T) {
	const src = `version: 1
projects:
  - name: app
    path: /srv/app
    workspaces:
      - name: dev
        processes:
          - name: web
            mode: managed
            executable: web
        agents:
          - name: web
            provider: claude
          - name: a
          - name: b
            provider: codex
          - name: c
            provider: claude
            permission_mode: bypassPermissions
          - name: d
            provider: claude
            mode: headless
          - name: e
            provider: claude
            mode: pty
`
	_, err := Parse("test.yaml", []byte(src), fakeHome)
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("error = %v", err)
	}
	for _, w := range []wantProblem{
		{12, `duplicate process or agent name "web" (first defined at line 8)`},
		{14, "provider is required"},
		{16, `unsupported provider "codex"`},
		{17, `permission_mode "bypassPermissions" is not allowed`},
		{25, `unsupported agent mode "pty"`},
	} {
		if !hasProblem(verr.Problems, w) {
			t.Errorf("missing problem at line %d containing %q; got:\n%v", w.line, w.msg, err)
		}
	}
	if len(verr.Problems) != 5 { // mode headless (agent d) is valid
		t.Errorf("got %d problems:\n%v", len(verr.Problems), err)
	}
}

func TestOrchestrationConfig(t *testing.T) {
	cfg, err := Parse("t.yaml", []byte("version: 1\n"), fakeHome)
	if err != nil || cfg.Orchestration.MaxAgents != DefaultMaxAgents {
		t.Fatalf("default: %+v, %v", cfg, err)
	}
	cfg, err = Parse("t.yaml", []byte("version: 1\norchestration:\n  max_agents: 4\n"), fakeHome)
	if err != nil || cfg.Orchestration.MaxAgents != 4 {
		t.Fatalf("4: %+v, %v", cfg, err)
	}
	for _, bad := range []string{"0", "17", "-1"} {
		_, err := Parse("t.yaml", []byte("version: 1\norchestration:\n  max_agents: "+bad+"\n"), fakeHome)
		if err == nil || !strings.Contains(err.Error(), "line 3: orchestration.max_agents: max_agents must be between 1 and 16") {
			t.Errorf("max_agents %s: %v", bad, err)
		}
	}
	if _, err := Parse("t.yaml", []byte("version: 1\norchestration:\n  parallel: 2\n"), fakeHome); err == nil {
		t.Error("unknown orchestration field accepted")
	}
}

func TestParseHeadlessAgents(t *testing.T) {
	cfg, err := Parse("t.yaml", []byte(`version: 1
projects:
  - name: app
    path: /srv/app
    workspaces:
      - name: dev
        agents:
          - name: bot
            provider: claude
            mode: headless
            max_budget_usd: 1.5
            allowed_tools: [Read, Edit]
`), fakeHome)
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Projects[0].Workspaces[0].Agents[0]
	if a.Mode != domain.ModeHeadless || a.MaxBudgetUSD != 1.5 || a.PermissionMode != "manual" {
		t.Errorf("agent = %+v", a)
	}
	_, err = Parse("t.yaml", []byte(`version: 1
projects:
  - name: app
    path: /srv/app
    workspaces:
      - name: dev
        agents:
          - name: a
            provider: claude
            mode: headless
            auto_start: true
          - name: b
            provider: claude
            max_budget_usd: 2
          - name: c
            provider: claude
            mode: headless
            max_budget_usd: -1
`), fakeHome)
	for _, want := range []string{"line 11: projects[0].workspaces[0].agents[0].auto_start: headless agents need a task", "line 14: projects[0].workspaces[0].agents[1].max_budget_usd: max_budget_usd applies to headless agents only", "line 18: projects[0].workspaces[0].agents[2].max_budget_usd: max_budget_usd must not be negative"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestParseUI(t *testing.T) {
	home := func() (string, error) { return "/home/test", nil }
	cfg, err := Parse("c.yaml", []byte("version: 1\n"), home)
	if err != nil || cfg.UI != DefaultUI {
		t.Fatalf("default ui = %+v, %v", cfg.UI, err)
	}
	cfg, err = Parse("c.yaml", []byte("version: 1\nui:\n  theme: light\n  mouse: false\n  notify: bell\n"), home)
	if err != nil || cfg.UI != (UI{Theme: ThemeLight, Mouse: false, Notify: NotifyBell}) {
		t.Errorf("ui = %+v, %v", cfg.UI, err)
	}
	_, err = Parse("c.yaml", []byte("version: 1\nui:\n  theme: neon\n  notify: loud\n  colour: x\n"), home)
	if err == nil || !strings.Contains(err.Error(), "colour") {
		t.Errorf("unknown field: %v", err)
	}
	_, err = Parse("c.yaml", []byte("version: 1\nui:\n  theme: neon\n  notify: loud\n"), home)
	if err == nil || !strings.Contains(err.Error(), `unsupported theme "neon"`) || !strings.Contains(err.Error(), `unsupported notify "loud"`) {
		t.Errorf("invalid values: %v", err)
	}
}

func TestParseReadinessAndRestart(t *testing.T) {
	home := func() (string, error) { return "/home/test", nil }
	cfg := func(procs string) error {
		_, err := Parse("c.yaml", []byte("version: 1\nprojects:\n  - name: app\n    path: /app\n    workspaces:\n      - name: dev\n        processes:\n"+procs), home)
		return err
	}
	proc := func(name, extra string) string {
		return "          - name: " + name + "\n            mode: managed\n            executable: x\n" + extra
	}
	ok := proc("db", "            ready: {port: 5432, timeout: 1m}\n            restart: always\n") +
		proc("api", "            depends_on: [db]\n            ready: {http: \"http://localhost:8080/health\"}\n            restart: on-failure\n") +
		proc("web", "            depends_on: [api]\n            ready: {log: \"ready in\"}\n            restart: never\n")
	if err := cfg(ok); err != nil {
		t.Fatalf("valid: %v", err)
	}
	for name, tc := range map[string]struct{ procs, want string }{
		"unknown":    {proc("a", "            depends_on: [b]\n"), `depends on "b", which is not a process`},
		"self":       {proc("a", "            depends_on: [a]\n"), "cannot depend on itself"},
		"cycle":      {proc("a", "            depends_on: [b]\n") + proc("b", "            depends_on: [c]\n") + proc("c", "            depends_on: [a]\n"), "dependency cycle: a → b → c → a"},
		"two checks": {proc("a", "            ready: {port: 1, log: x}\n"), "exactly one of port, http, and log"},
		"no check":   {proc("a", "            ready: {timeout: 5s}\n"), "exactly one of port, http, and log"},
		"port":       {proc("a", "            ready: {port: 70000}\n"), "port must be between 1 and 65535"},
		"url":        {proc("a", "            ready: {http: \"localhost:80\"}\n"), "http:// or https:// URL"},
		"timeout":    {proc("a", "            ready: {port: 1, timeout: forever}\n"), "timeout must be a duration"},
		"policy":     {proc("a", "            restart: sometimes\n"), `unsupported restart "sometimes"`},
		"tty":        {"          - name: a\n            mode: interactive\n            executable: x\n            restart: always\n", "managed processes only"},
	} {
		if err := cfg(tc.procs); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestParseOpencodeAgents(t *testing.T) {
	cfg, err := Parse("t.yaml", []byte(`version: 1
projects:
  - name: app
    path: /srv/app
    workspaces:
      - name: dev
        agents:
          - name: oc
            provider: opencode
            model: opencode/free
`), fakeHome)
	if err != nil {
		t.Fatal(err)
	}
	if a := cfg.Projects[0].Workspaces[0].Agents[0]; a.PermissionMode != "ask" || a.ProviderAgent != "" {
		t.Errorf("agent = %+v", a)
	}
	_, err = Parse("t.yaml", []byte(`version: 1
projects:
  - name: app
    path: /srv/app
    workspaces:
      - name: dev
        agents:
          - name: a
            provider: opencode
          - name: b
            provider: opencode
            model: x/y
            mode: headless
            max_budget_usd: 1
          - name: c
            provider: claude
            provider_agent: plan
`), fakeHome)
	for _, want := range []string{"agents[0]: model is required for opencode", "agents[1]: max_budget_usd is not supported by opencode", "agents[2]: provider_agent is not supported by claude"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}
