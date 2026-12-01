package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/app"
)

const editBase = `# Londok config
version: 1

projects:
  # The main app.
  - name: web
    path: /srv/web # production checkout
    workspaces:
      - name: dev
        processes:
          - name: server
            mode: managed
            executable: npm
            args: ["start"]
            # auto_start: true

  - name: api
    path: /srv/api
    workspaces:
      - name: dev
        processes:
          - name: server
            mode: managed
            executable: go
            args: ["run", "."]

  # Last one.
  - name: docs
    path: /srv/docs
    workspaces:
      - name: dev
        processes:
          - name: preview
            mode: managed
            executable: hugo

# Run limits.
orchestration:
  max_agents: 2
`

func testFile(t *testing.T, content string) File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return File{Path: path, HomeDir: func() (string, error) { return "/home/test", nil }}
}

func (f File) read(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAddProjectKeepsLayout(t *testing.T) {
	f := testFile(t, editBase)
	if err := f.AddProject(app.NewProject{Name: "hr-ui", Path: "/work/hr ui"}); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(editBase, `            mode: managed
            executable: hugo
`, `            mode: managed
            executable: hugo

  - name: hr-ui
    path: /work/hr ui
`, 1)
	if got := f.read(t); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if info, _ := os.Stat(f.Path); info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v", info.Mode().Perm())
	}
	// Removing it again restores the file exactly.
	if err := f.RemoveProject("hr-ui"); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); got != editBase {
		t.Errorf("after remove:\n%s", got)
	}
}

func TestAddProjectWithWorkspace(t *testing.T) {
	f := testFile(t, editBase)
	if err := f.AddProject(app.NewProject{Name: "hr-ui", Path: "/work/hr", Workspace: "dev", Shell: "zsh"}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cfg.Project("hr-ui")
	ws, ok := p.Workspace("dev")
	if !ok || len(ws.Processes) != 1 || ws.Processes[0].Executable != "zsh" || ws.Processes[0].AutoStart ||
		len(ws.Agents) != 1 || ws.Agents[0].Provider != "claude" || ws.Agents[0].PermissionMode != "manual" {
		t.Errorf("workspace = %+v", ws)
	}
}

func TestAddProjectToOtherLayouts(t *testing.T) {
	for name, tc := range map[string]struct{ before, after string }{
		"no projects key":  {"version: 1\n", "version: 1\n\nprojects:\n  - name: x\n    path: /x\n"},
		"no final newline": {"version: 1", "version: 1\n\nprojects:\n  - name: x\n    path: /x\n"},
		"empty list":       {"version: 1\nprojects: [] # none yet\norchestration:\n  max_agents: 1\n", "version: 1\nprojects: # none yet\n  - name: x\n    path: /x\norchestration:\n  max_agents: 1\n"},
		"null":             {"version: 1\nprojects:\n", "version: 1\nprojects:\n  - name: x\n    path: /x\n"},
		"dash at column 0": {"version: 1\nprojects:\n- name: a\n  path: /a\n", "version: 1\nprojects:\n- name: a\n  path: /a\n\n- name: x\n  path: /x\n"},
		"wide indent":      {"version: 1\nprojects:\n    -   name: a\n        path: /a\n", "version: 1\nprojects:\n    -   name: a\n        path: /a\n\n    -   name: x\n        path: /x\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := testFile(t, tc.before)
			if err := f.AddProject(app.NewProject{Name: "x", Path: "/x"}); err != nil {
				t.Fatal(err)
			}
			if got := f.read(t); got != tc.after {
				t.Errorf("got:\n%q\nwant:\n%q", got, tc.after)
			}
		})
	}
}

func TestAddProjectCreatesFile(t *testing.T) {
	f := testFile(t, "")
	f.Path = filepath.Join(filepath.Dir(f.Path), "londok", "config.yaml")
	if err := f.AddProject(app.NewProject{Name: "x", Path: "/x"}); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); got != "version: 1\n\nprojects:\n  - name: x\n    path: /x\n" {
		t.Errorf("got %q", got)
	}
	if info, _ := os.Stat(f.Path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", info.Mode().Perm())
	}
}

func TestRemoveProject(t *testing.T) {
	cases := map[string]struct{ name, cut string }{
		"first, with its comment": {"web", `  # The main app.
  - name: web
    path: /srv/web # production checkout
    workspaces:
      - name: dev
        processes:
          - name: server
            mode: managed
            executable: npm
            args: ["start"]
            # auto_start: true

`},
		"middle": {"api", `  - name: api
    path: /srv/api
    workspaces:
      - name: dev
        processes:
          - name: server
            mode: managed
            executable: go
            args: ["run", "."]

`},
		"last, keeping what follows": {"docs", `
  # Last one.
  - name: docs
    path: /srv/docs
    workspaces:
      - name: dev
        processes:
          - name: preview
            mode: managed
            executable: hugo
`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := testFile(t, editBase)
			if err := f.RemoveProject(tc.name); err != nil {
				t.Fatal(err)
			}
			want := strings.Replace(editBase, tc.cut, "", 1)
			if got := f.read(t); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}

	f := testFile(t, "version: 1\nprojects:\n  - name: a\n    path: /a\n")
	if err := f.RemoveProject("a"); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); got != "version: 1\nprojects:\n" {
		t.Errorf("only project: %q", got)
	}
	if err := f.RemoveProject("a"); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("missing project: %v", err)
	}
}

func TestUpdateProject(t *testing.T) {
	f := testFile(t, editBase)
	name, path := "website", "/srv/new web"
	if err := f.UpdateProject("web", app.ProjectChange{Name: &name, Path: &path}); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(strings.Replace(editBase, "  - name: web\n", "  - name: website\n", 1),
		"path: /srv/web # production checkout", "path: /srv/new web # production checkout", 1)
	if got := f.read(t); got != want {
		t.Errorf("got:\n%s", got)
	}
	quoted := "yes"
	if err := f.UpdateProject("api", app.ProjectChange{Name: &quoted}); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); !strings.Contains(got, `  - name: "yes"`+"\n") {
		t.Errorf("not quoted:\n%s", got)
	}
}

func TestEditRefusals(t *testing.T) {
	flow := testFile(t, "version: 1\nprojects: [{name: a, path: /a}]\n")
	if err := flow.AddProject(app.NewProject{Name: "x", Path: "/x"}); err == nil || !strings.Contains(err.Error(), "flow style") {
		t.Errorf("flow style: %v", err)
	}
	invalid := testFile(t, "version: 1\nprojects:\n  - name: a\n")
	if err := invalid.AddProject(app.NewProject{Name: "x", Path: "/x"}); err == nil || !strings.Contains(err.Error(), "fix the config before changing it here") {
		t.Errorf("invalid config: %v", err)
	}
	f := testFile(t, editBase)
	if err := f.AddProject(app.NewProject{Name: "bad name!", Path: "/x"}); err == nil || !strings.Contains(err.Error(), "would make the config invalid") {
		t.Errorf("bad name: %v", err)
	}
	if err := f.AddProject(app.NewProject{Name: "x", Path: "/x\nevil: true"}); err == nil {
		t.Error("line break accepted")
	}
	if got := f.read(t); got != editBase {
		t.Errorf("a refused edit changed the file:\n%s", got)
	}

	// The file changed after it was read.
	if err := os.WriteFile(f.Path, []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replaceFile(f.Path, []byte(editBase), []byte("x"), 0o644); !errors.Is(err, ErrConcurrentEdit) {
		t.Errorf("concurrent edit: %v", err)
	}
	if got := f.read(t); got != "version: 1\n" {
		t.Errorf("overwrote a concurrent edit: %q", got)
	}
}

func TestEditFollowsSymlink(t *testing.T) {
	f := testFile(t, editBase)
	link := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.Symlink(f.Path, link); err != nil {
		t.Fatal(err)
	}
	if err := (File{Path: link, HomeDir: f.HomeDir}).AddProject(app.NewProject{Name: "x", Path: "/x"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Error("the symlink was replaced")
	}
	if !strings.Contains(f.read(t), "name: x") {
		t.Error("the target was not edited")
	}
}

func TestEditExampleConfig(t *testing.T) {
	data, err := os.ReadFile("../../configs/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := testFile(t, string(data))
	if err := f.AddProject(app.NewProject{Name: "extra", Path: "/extra", Workspace: "dev", Shell: "bash"}); err != nil {
		t.Fatal(err)
	}
	if err := f.RemoveProject("extra"); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t); got != string(data) {
		t.Errorf("add and remove changed the example config:\n%s", got)
	}
}
