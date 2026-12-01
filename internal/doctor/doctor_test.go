package doctor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/config"
	"github.com/syahronihermawan/londok/internal/domain"
)

func fakeLookPath(found map[string]string) func(string) (string, error) {
	return func(file string) (string, error) {
		if p, ok := found[file]; ok {
			return p, nil
		}
		return "", errors.New(`exec: "` + file + `": executable file not found in $PATH`)
	}
}

func writeFile(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), perm); err != nil {
		t.Fatal(err)
	}
}

func find(t *testing.T, results []Result, check string) Result {
	t.Helper()
	for _, r := range results {
		if r.Check == check {
			return r
		}
	}
	t.Fatalf("no result for check %q in %+v", check, results)
	return Result{}
}

func TestRunProjectChecks(t *testing.T) {
	root := t.TempDir()
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "bin", "server"), 0o755)
	writeFile(t, filepath.Join(root, "bin", "plain"), 0o644)
	writeFile(t, filepath.Join(root, "file.txt"), 0o644)

	cfg := &config.Config{
		Path:    "/cfg.yaml",
		Version: 1,
		Projects: []domain.Project{
			{
				Name:     "app",
				RootPath: root,
				Workspaces: []domain.Workspace{{
					Name: "dev",
					Processes: []domain.ProcessDefinition{
						{Name: "relative-exe", Executable: "./bin/server", WorkingDir: root},
						{Name: "outside-root", Executable: "go", WorkingDir: other},
						{Name: "not-executable", Executable: "bin/plain", WorkingDir: root},
						{Name: "exe-is-dir", Executable: "./bin", WorkingDir: root},
						{Name: "missing-exe", Executable: "pnpm", WorkingDir: root, Env: map[string]string{"PATH": "/opt/bin"}},
						{Name: "missing-dir", Executable: "go", WorkingDir: filepath.Join(root, "nope")},
						{Name: "file-as-dir", Executable: "go", WorkingDir: filepath.Join(root, "file.txt")},
					},
				}},
			},
			{Name: "gone", RootPath: filepath.Join(root, "gone")},
		},
	}
	c := Checker{GOOS: "linux", GOARCH: "amd64", LookPath: fakeLookPath(map[string]string{"go": "/usr/bin/go"})}
	results := c.Run(cfg, nil)

	tests := []struct {
		check  string
		status Status
		detail string
	}{
		{"platform", OK, "linux/amd64"},
		{"config", OK, "/cfg.yaml (version 1, projects: 2)"},
		{"project app: root", OK, root},
		{"process app/dev/relative-exe: executable", OK, filepath.Join(root, "bin", "server")},
		{"process app/dev/outside-root: working_dir", OK, other},
		{"process app/dev/outside-root: executable", OK, "/usr/bin/go"},
		{"process app/dev/not-executable: executable", Fail, "not executable"},
		{"process app/dev/exe-is-dir: executable", Fail, "is a directory"},
		{"process app/dev/missing-exe: executable", Fail, "not the process env override"},
		{"process app/dev/missing-dir: working_dir", Fail, filepath.Join(root, "nope") + " does not exist"},
		{"process app/dev/file-as-dir: working_dir", Fail, "is not a directory"},
		{"project gone: root", Fail, "does not exist"},
	}
	for _, tt := range tests {
		r := find(t, results, tt.check)
		if r.Status != tt.status || !strings.Contains(r.Detail, tt.detail) {
			t.Errorf("%s = %s %q, want %s containing %q", tt.check, r.Status, r.Detail, tt.status, tt.detail)
		}
	}
	if !Failed(results) {
		t.Error("Failed() = false, want true")
	}
}

func TestRunConfigStates(t *testing.T) {
	c := Checker{GOOS: "darwin", GOARCH: "arm64", LookPath: fakeLookPath(nil)}

	t.Run("load error", func(t *testing.T) {
		results := c.Run(nil, errors.New("invalid config x.yaml: line 1: bad"))
		if r := find(t, results, "config"); r.Status != Fail || !strings.Contains(r.Detail, "line 1: bad") {
			t.Errorf("config = %+v", r)
		}
		if r := find(t, results, "platform"); r.Status != Warn {
			t.Errorf("platform = %+v, want warn on darwin", r)
		}
		if !Failed(results) {
			t.Error("Failed() = false")
		}
	})

	t.Run("no projects", func(t *testing.T) {
		results := c.Run(&config.Config{Path: "/c.yaml", Version: 1}, nil)
		if r := find(t, results, "config"); r.Status != Warn {
			t.Errorf("config = %+v, want warn", r)
		}
		if Failed(results) {
			t.Error("Failed() = true, want warnings only")
		}
	})
}

func TestStatusString(t *testing.T) {
	for s, want := range map[Status]string{OK: "ok", Warn: "warn", Fail: "fail", Status(9): "Status(9)"} {
		if got := s.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}

func TestAgentChecks(t *testing.T) {
	dir := t.TempDir()
	def := func(name string) domain.AgentDefinition {
		return domain.AgentDefinition{Name: name, Provider: "claude", Mode: domain.ModeInteractive, WorkingDir: dir}
	}
	cfg := &config.Config{Path: "/c.yaml", Version: 1, Projects: []domain.Project{{
		Name: "app", RootPath: dir,
		Workspaces: []domain.Workspace{{Name: "dev", Agents: []domain.AgentDefinition{def("claude")}}},
	}}}
	tests := []struct {
		name    string
		look    map[string]string
		version func(string) (string, error)
		status  Status
		detail  string
	}{
		{"verified version", map[string]string{"claude": "/usr/bin/claude"}, func(string) (string, error) { return "2.1.311 (Claude Code)", nil }, OK, "/usr/bin/claude (2.1.311 (Claude Code))"},
		{"other version", map[string]string{"claude": "/usr/bin/claude"}, func(string) (string, error) { return "3.0.0 (Claude Code)", nil }, Warn, "verified with 2.1.311"},
		{"version unreadable", map[string]string{"claude": "/usr/bin/claude"}, func(string) (string, error) { return "", errors.New("exit 1") }, Warn, "cannot read version"},
		{"not installed", nil, nil, Fail, "not found"},
	}
	for _, tt := range tests {
		c := New()
		c.GOOS, c.LookPath, c.Version = "linux", fakeLookPath(tt.look), tt.version
		r := find(t, c.Run(cfg, nil), "agent app/dev/claude: claude")
		if r.Status != tt.status || !strings.Contains(r.Detail, tt.detail) {
			t.Errorf("%s: %s %q", tt.name, r.Status, r.Detail)
		}
	}
}

func TestGitChecks(t *testing.T) {
	cfg := &config.Config{Path: "/c.yaml", Version: 1, Projects: []domain.Project{{Name: "repo", RootPath: "/r"}, {Name: "plain", RootPath: "/p"}}}
	c := Checker{GOOS: "linux", LookPath: fakeLookPath(map[string]string{"git": "/usr/bin/git"}),
		Version: func(string) (string, error) { return "git version 2.56.1", nil },
		RepoRoot: func(dir string) (string, error) {
			if dir == "/r" {
				return "/r", nil
			}
			return "", errors.New("not a repository")
		}}
	results := c.Run(cfg, nil)
	if r := find(t, results, "git"); r.Status != OK || r.Detail != "/usr/bin/git (git version 2.56.1)" {
		t.Errorf("git = %+v", r)
	}
	if r := find(t, results, "project repo: git"); r.Status != OK || r.Detail != "/r" {
		t.Errorf("repo = %+v", r)
	}
	if r := find(t, results, "project plain: git"); r.Status != Warn || !strings.Contains(r.Detail, "worktrees are unavailable") {
		t.Errorf("plain = %+v", r)
	}

	c.LookPath = fakeLookPath(nil)
	if r := find(t, c.Run(cfg, nil), "git"); r.Status != Warn {
		t.Errorf("missing git = %+v", r)
	}
}

func TestHeadlessBudgetWarning(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Path: "/c.yaml", Version: 1, Projects: []domain.Project{{Name: "app", RootPath: dir,
		Workspaces: []domain.Workspace{{Name: "dev", Agents: []domain.AgentDefinition{
			{Name: "capped", Provider: "claude", Mode: domain.ModeHeadless, WorkingDir: dir, MaxBudgetUSD: 1},
			{Name: "open", Provider: "claude", Mode: domain.ModeHeadless, WorkingDir: dir},
		}}}}}}
	c := Checker{GOOS: "linux", LookPath: fakeLookPath(map[string]string{"claude": "/usr/bin/claude"}), Providers: New().Providers}
	results := c.Run(cfg, nil)
	if r := find(t, results, "agent app/dev/open: budget"); r.Status != Warn {
		t.Errorf("open = %+v", r)
	}
	for _, r := range results {
		if r.Check == "agent app/dev/capped: budget" {
			t.Errorf("capped agent warned: %+v", r)
		}
	}
}

func TestProviderAgentChecks(t *testing.T) {
	dir := t.TempDir()
	agent := func(name, providerAgent string, mode domain.Mode) domain.AgentDefinition {
		return domain.AgentDefinition{Name: name, Provider: "opencode", Mode: mode, WorkingDir: dir, Model: "a/b", ProviderAgent: providerAgent}
	}
	cfg := &config.Config{Path: "/c.yaml", Version: 1, Projects: []domain.Project{{Name: "app", RootPath: dir,
		Workspaces: []domain.Workspace{{Name: "dev", Agents: []domain.AgentDefinition{
			agent("a", "", domain.ModeInteractive), agent("b", "plna", domain.ModeInteractive), agent("c", "plan", domain.ModeHeadless)}}}}}}
	c := New()
	c.GOOS, c.LookPath = "linux", fakeLookPath(map[string]string{"opencode": "/usr/bin/opencode"})
	c.Version = func(string) (string, error) { return "1.18.29", nil }
	var listedWith string
	c.ProviderAgents = func(_ app.ProviderAgentLister, exe string, _ domain.AgentDefinition) ([]string, error) {
		listedWith = exe
		return []string{"build", "plan"}, nil
	}
	results := c.Run(cfg, nil)
	if r := find(t, results, "agent app/dev/a: opencode"); r.Status != OK {
		t.Errorf("version: %s %q", r.Status, r.Detail)
	}
	if r := find(t, results, "agent app/dev/a: provider_agent"); r.Status != OK || r.Detail != "build" || listedWith != "/usr/bin/opencode" {
		t.Errorf("default agent: %s %q (listed with %q)", r.Status, r.Detail, listedWith)
	}
	if r := find(t, results, "agent app/dev/b: provider_agent"); r.Status != Fail || !strings.Contains(r.Detail, `"plna" is not one of the opencode agents`) {
		t.Errorf("unknown agent: %s %q", r.Status, r.Detail)
	}
	if r := find(t, results, "agent app/dev/c: budget"); r.Status != Warn || r.Detail != "opencode cannot cap a headless run's spend" {
		t.Errorf("budget: %s %q", r.Status, r.Detail)
	}
}
