package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/domain"
)

// processFixture: project app (root dir) with workspace dev running nothing,
// holding processes tests and shell and agent claude.
func processFixture(t *testing.T) (*ProjectService, *fakeProjectConfig, *taskFixture) {
	t.Helper()
	f := newTaskFixture(t)
	projects := f.ws.projects.all()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "web"), 0o755)
	projects[0].RootPath = root
	f.ws.SetProjects(projects)
	cfg := &fakeProjectConfig{projects: projects}
	svc := NewProjectService(projects, cfg, f.store, ProjectOptions{Workspaces: f.ws, Tasks: f.svc,
		Suggest: func(string) []ProcessSuggestion {
			return []ProcessSuggestion{
				{Spec: ProcessSpec{Name: "tests", Executable: "tests"}, Source: "Makefile"}, // already configured
				{Spec: ProcessSpec{Name: "dev", Executable: "pnpm", Args: []string{"run", "dev"}}, Source: "package.json"},
			}
		}})
	return svc, cfg, f
}

var webProcess = ProcessSpec{Name: "web", Mode: domain.ModeManaged, Executable: "pnpm", Args: []string{"run", "dev"},
	WorkingDir: "web", Env: map[string]string{"PORT": "5007"}}

func TestSaveProcess(t *testing.T) {
	svc, cfg, f := processFixture(t)
	for _, tc := range []struct {
		change func(*ProcessSpec)
		want   string
	}{
		{func(p *ProcessSpec) { p.Name = "Web!" }, "invalid name"},
		{func(p *ProcessSpec) { p.Executable = "" }, "a command is required"},
		{func(p *ProcessSpec) { p.Mode = domain.ModeHeadless }, "mode must be managed or interactive"},
		{func(p *ProcessSpec) { p.Name = "claude" }, "already has a process or agent named claude"},
		{func(p *ProcessSpec) { p.Name = "shell" }, "already has a process or agent named shell"},
		{func(p *ProcessSpec) { p.Env = map[string]string{"A B": "x"} }, "invalid environment variable name"},
		{func(p *ProcessSpec) { p.WorkingDir = "missing" }, "working directory"},
	} {
		p := webProcess
		tc.change(&p)
		if _, err := svc.SaveProcess(bg, "app", "dev", "", p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", p, err, tc.want)
		}
	}
	if _, err := svc.SaveProcess(bg, "app", "nope", "", webProcess); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing workspace: %v", err)
	}
	if len(cfg.calls) != 0 {
		t.Fatalf("refused saves reached the config: %v", cfg.calls)
	}
	// Suggestions leave out what the workspace already runs.
	if s := svc.Suggestions("app", "dev"); len(s) != 1 || s[0].Spec.Name != "dev" {
		t.Errorf("suggestions = %+v", s)
	}

	if restart, err := svc.SaveProcess(bg, "app", "dev", "", webProcess); err != nil || restart {
		t.Fatalf("add: %v %v", restart, err)
	}
	if got := cfg.calls[0]; got != `save app/dev "": web pnpm run dev map[PORT:5007]` {
		t.Errorf("call = %q", got)
	}
	// The running services know the new process at once.
	if _, err := f.ws.StartProcess(bg, "app", "dev", "web", StartOptions{}); err != nil {
		t.Errorf("start the new process: %v", err)
	}
	// Including the one just added.
	if s := svc.Suggestions("app", "dev"); len(s) != 0 {
		t.Errorf("suggestions after adding web = %+v", s)
	}
}

func TestEditRunningProcess(t *testing.T) {
	svc, _, f := processFixture(t)
	id, err := f.ws.StartProcess(bg, "app", "dev", "tests", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p := ProcessSpec{Name: "tests", Mode: domain.ModeManaged, Executable: "go", Args: []string{"test", "./..."}}
	if restart, err := svc.SaveProcess(bg, "app", "dev", "tests", p); err != nil || !restart {
		t.Errorf("edit running: restart=%v %v", restart, err)
	}
	p.Name = "unit"
	if _, err := svc.SaveProcess(bg, "app", "dev", "tests", p); err == nil || !strings.Contains(err.Error(), "stop it before renaming it") {
		t.Errorf("rename running: %v", err)
	}
	if err := svc.RemoveProcess(bg, "app", "dev", "tests"); err == nil || !strings.Contains(err.Error(), "tests is running; stop it first") {
		t.Errorf("remove running: %v", err)
	}
	f.sup.setState(id, domain.StateExited, 0)
	if restart, err := svc.SaveProcess(bg, "app", "dev", "tests", p); err != nil || restart {
		t.Errorf("rename stopped: restart=%v %v", restart, err)
	}
	if err := svc.RemoveProcess(bg, "app", "dev", "unit"); err != nil {
		t.Errorf("remove stopped: %v", err)
	}
}

func TestRemoveLastProcess(t *testing.T) {
	svc, cfg, _ := processFixture(t)
	if err := svc.AddWorkspace(bg, "app", NewWorkspace{Name: "ci", NoAgent: true}); err != nil {
		t.Fatal(err)
	}
	if cfg.calls[0] != "add workspace app/ci shell=bash agent=false" {
		t.Errorf("call = %q", cfg.calls[0])
	}
	if err := svc.AddWorkspace(bg, "app", NewWorkspace{Name: "ci"}); err == nil || !strings.Contains(err.Error(), "already has a workspace ci") {
		t.Errorf("duplicate workspace: %v", err)
	}
	if err := svc.RemoveProcess(bg, "app", "ci", "shell"); err == nil || !strings.Contains(err.Error(), "remove the workspace instead") {
		t.Errorf("last process: %v", err)
	}
}

func TestRemoveWorkspace(t *testing.T) {
	svc, cfg, f := processFixture(t)
	id, _ := f.ws.StartProcess(bg, "app", "dev", "tests", StartOptions{})
	if err := svc.RemoveWorkspace(bg, "app", "dev"); err == nil || !strings.Contains(err.Error(), "app/dev has running processes (tests)") {
		t.Errorf("running: %v", err)
	}
	f.sup.setState(id, domain.StateExited, 0)
	task := f.add(t, NewTask{Title: "x"})
	f.svc.Assign(bg, task.ID, "dev/claude")
	if err := svc.RemoveWorkspace(bg, "app", "dev"); err == nil || !strings.Contains(err.Error(), "open tasks T1 use app/dev") {
		t.Errorf("open task: %v", err)
	}
	f.svc.SetState(bg, task.ID, domain.TaskCancelled, "")
	if err := svc.RemoveWorkspace(bg, "app", "dev"); err != nil {
		t.Fatal(err)
	}
	if cfg.calls[len(cfg.calls)-1] != "remove workspace app/dev" {
		t.Errorf("calls = %v", cfg.calls)
	}
	if _, err := f.ws.StartProcess(bg, "app", "dev", "tests", StartOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("the workspace is still known: %v", err)
	}
}

func TestDependedOnProcess(t *testing.T) {
	svc, cfg, _ := processFixture(t)
	p := webProcess
	p.WorkingDir, p.DependsOn = "", []string{"tests"}
	if _, err := svc.SaveProcess(bg, "app", "dev", "", p); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveProcess(bg, "app", "dev", "tests"); err == nil || !strings.Contains(err.Error(), "web depends on tests; change that first") {
		t.Errorf("remove: %v", err)
	}
	renamed := ProcessSpec{Name: "unit", Mode: domain.ModeManaged, Executable: "go"}
	if _, err := svc.SaveProcess(bg, "app", "dev", "tests", renamed); err == nil || !strings.Contains(err.Error(), "web depends on tests") {
		t.Errorf("rename: %v", err)
	}
	if len(cfg.calls) != 1 {
		t.Errorf("calls = %v", cfg.calls)
	}
}

type layoutCalls struct{ calls []string }

func (l *layoutCalls) DeleteLayouts(_ context.Context, project, workspace string) error {
	l.calls = append(l.calls, "delete "+project+"/"+workspace)
	return nil
}

func (l *layoutCalls) RenameLayouts(_ context.Context, from, to string) error {
	l.calls = append(l.calls, "rename "+from+" "+to)
	return nil
}

// Layouts follow removed workspaces and projects, and renamed projects.
func TestLayoutsFollowTheConfiguration(t *testing.T) {
	f := newTaskFixture(t)
	projects := f.ws.projects.all()
	projects[0].RootPath = t.TempDir()
	layouts := &layoutCalls{}
	cfg := &fakeProjectConfig{projects: projects}
	svc := NewProjectService(projects, cfg, f.store, ProjectOptions{Layouts: layouts})
	if err := svc.RemoveWorkspace(bg, "app", "dev"); err != nil {
		t.Fatal(err)
	}
	name := "shop"
	if _, err := svc.Update(bg, "app", ProjectChange{Name: &name}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Remove(bg, "shop"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(layouts.calls, "; "); got != "delete app/dev; rename app shop; delete shop/" {
		t.Errorf("layout calls = %q", got)
	}
}

func TestWorkspaceTools(t *testing.T) {
	svc, _, _ := processFixture(t)
	svc.lookPath = func(name string) (string, error) {
		if name == "lazygit" {
			return "/usr/bin/lazygit", nil
		}
		return "", errors.New("not found")
	}
	if got := svc.InstalledTools(); !slices.Equal(got, []string{"lazygit"}) {
		t.Errorf("installed = %q", got)
	}
	err := svc.AddWorkspace(bg, "app", NewWorkspace{Name: "review", Tools: []string{"htop"}})
	if err == nil || !strings.Contains(err.Error(), `unknown tool "htop"`) {
		t.Errorf("unknown tool: %v", err)
	}
}
