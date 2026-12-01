package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/domain"
)

// fakeProjectConfig records project registration changes.
type fakeProjectConfig struct {
	calls    []string
	projects []domain.Project
}

func (f *fakeProjectConfig) Projects() ([]domain.Project, error) { return f.projects, nil }

func (f *fakeProjectConfig) AddProject(p NewProject) error {
	f.calls = append(f.calls, fmt.Sprintf("add %s %s %q %s", p.Name, p.Path, p.Workspace, p.Shell))
	f.projects = append(slices.Clone(f.projects), domain.Project{Name: p.Name, RootPath: p.Path})
	return nil
}

func (f *fakeProjectConfig) UpdateProject(name string, c ProjectChange) error {
	call := "update " + name
	if c.Name != nil {
		call += " name=" + *c.Name
	}
	if c.Path != nil {
		call += " path=" + *c.Path
	}
	f.calls = append(f.calls, call)
	f.projects = slices.Clone(f.projects)
	for i, p := range f.projects {
		if p.Name == name {
			if c.Name != nil {
				f.projects[i].Name = *c.Name
			}
			if c.Path != nil {
				f.projects[i].RootPath = *c.Path
			}
		}
	}
	return nil
}

// change applies f to one workspace of the in-memory projects.
func (f *fakeProjectConfig) change(project, workspace string, change func(root string, w *domain.Workspace)) {
	f.projects = slices.Clone(f.projects)
	for i, p := range f.projects {
		if p.Name != project {
			continue
		}
		p.Workspaces = slices.Clone(p.Workspaces)
		for j := range p.Workspaces {
			if p.Workspaces[j].Name == workspace {
				change(p.RootPath, &p.Workspaces[j])
			}
		}
		f.projects[i] = p
	}
}

func (f *fakeProjectConfig) AddWorkspace(project string, w NewWorkspace) error {
	f.calls = append(f.calls, fmt.Sprintf("add workspace %s/%s shell=%s agent=%v", project, w.Name, w.Shell, !w.NoAgent))
	f.projects = slices.Clone(f.projects)
	for i, p := range f.projects {
		if p.Name == project {
			p.Workspaces = append(slices.Clone(p.Workspaces), domain.Workspace{Name: w.Name,
				Processes: []domain.ProcessDefinition{{Name: "shell", Executable: w.Shell, Mode: domain.ModeInteractive}}})
			f.projects[i] = p
		}
	}
	return nil
}

func (f *fakeProjectConfig) RemoveWorkspace(project, workspace string) error {
	f.calls = append(f.calls, "remove workspace "+project+"/"+workspace)
	f.projects = slices.Clone(f.projects)
	for i, p := range f.projects {
		if p.Name == project {
			p.Workspaces = slices.DeleteFunc(slices.Clone(p.Workspaces), func(w domain.Workspace) bool { return w.Name == workspace })
			f.projects[i] = p
		}
	}
	return nil
}

func (f *fakeProjectConfig) SaveProcess(project, workspace, original string, p ProcessSpec) error {
	f.calls = append(f.calls, fmt.Sprintf("save %s/%s %q: %s %s %v", project, workspace, original, p.Name, JoinCommand(append([]string{p.Executable}, p.Args...)), p.Env))
	def := domain.ProcessDefinition{Name: p.Name, Executable: p.Executable, Args: p.Args, Env: p.Env, Mode: p.Mode, AutoStart: p.AutoStart, DependsOn: p.DependsOn}
	f.change(project, workspace, func(root string, w *domain.Workspace) {
		def.WorkingDir = filepath.Join(root, p.WorkingDir)
		w.Processes = slices.Clone(w.Processes)
		if i := slices.IndexFunc(w.Processes, func(d domain.ProcessDefinition) bool { return d.Name == original }); original != "" && i >= 0 {
			w.Processes[i] = def
		} else {
			w.Processes = append(w.Processes, def)
		}
	})
	return nil
}

func (f *fakeProjectConfig) RemoveProcess(project, workspace, process string) error {
	f.calls = append(f.calls, "remove process "+project+"/"+workspace+"/"+process)
	f.change(project, workspace, func(_ string, w *domain.Workspace) {
		w.Processes = slices.DeleteFunc(slices.Clone(w.Processes), func(d domain.ProcessDefinition) bool { return d.Name == process })
	})
	return nil
}

func (f *fakeProjectConfig) SaveAgent(project, workspace, original string, a AgentSpec) error {
	f.calls = append(f.calls, fmt.Sprintf("save agent %s/%s %q: %s %s %s %v", project, workspace, original, a.Name, a.Mode, a.PermissionMode, a.AllowedTools))
	def := a.Definition()
	f.change(project, workspace, func(root string, w *domain.Workspace) {
		def.WorkingDir = filepath.Join(root, a.WorkingDir)
		w.Agents = slices.Clone(w.Agents)
		if i := slices.IndexFunc(w.Agents, func(d domain.AgentDefinition) bool { return d.Name == original }); original != "" && i >= 0 {
			w.Agents[i] = def
		} else {
			w.Agents = append(w.Agents, def)
		}
	})
	return nil
}

func (f *fakeProjectConfig) RemoveAgent(project, workspace, agent string) error {
	f.calls = append(f.calls, "remove agent "+project+"/"+workspace+"/"+agent)
	f.change(project, workspace, func(_ string, w *domain.Workspace) {
		w.Agents = slices.DeleteFunc(slices.Clone(w.Agents), func(d domain.AgentDefinition) bool { return d.Name == agent })
	})
	return nil
}

func (f *fakeProjectConfig) Agent(project, workspace, agent string) (AgentSpec, bool, error) {
	return AgentSpec{Name: agent}, false, nil
}

func (f *fakeProjectConfig) Process(project, workspace, process string) (ProcessSpec, bool, error) {
	return ProcessSpec{Name: process}, true, nil
}

func (f *fakeProjectConfig) RemoveProject(name string) error {
	f.calls = append(f.calls, "remove "+name)
	f.projects = slices.DeleteFunc(slices.Clone(f.projects), func(p domain.Project) bool { return p.Name == name })
	return nil
}

func projectFixture(t *testing.T) (*ProjectService, *fakeProjectConfig, *memStore, string) {
	t.Helper()
	home := t.TempDir()
	for _, d := range []string{"code/app", "code/lib", "code/new"} {
		os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	os.WriteFile(filepath.Join(home, "file"), nil, 0o644)
	projects := []domain.Project{
		{Name: "app", RootPath: filepath.Join(home, "code/app")},
		{Name: "lib", RootPath: filepath.Join(home, "code/lib")},
	}
	cfg, store := &fakeProjectConfig{projects: projects}, newMemStore()
	svc := NewProjectService(projects, cfg, store, ProjectOptions{
		HomeDir: func() (string, error) { return home, nil },
		Getwd:   func() (string, error) { return filepath.Join(home, "code"), nil },
	})
	return svc, cfg, store, home
}

func TestAddProject(t *testing.T) {
	for _, path := range []string{"~/code/new", "new", "/code/new/"} {
		svc, cfg, _, home := projectFixture(t)
		if strings.HasPrefix(path, "/") {
			path = home + path
		}
		p, warnings, err := svc.Add(bg, NewProject{Name: "new", Path: path, Workspace: "dev"})
		if err != nil || len(warnings) != 0 {
			t.Fatalf("%s: %v %v", path, warnings, err)
		}
		want := fmt.Sprintf("add new %s %q bash", filepath.Join(home, "code/new"), "dev")
		if p.Path != filepath.Join(home, "code/new") || strings.Join(cfg.calls, ";") != want {
			t.Errorf("%s: %+v %v", path, p, cfg.calls)
		}
		if names := projectNames(svc); names != "app lib new" {
			t.Errorf("projects after add = %s", names)
		}
	}
	svc, cfg, _, _ := projectFixture(t)
	if _, warnings, _ := svc.Add(bg, NewProject{Name: "app2", Path: "~/code/app"}); len(warnings) != 1 || !strings.Contains(warnings[0], "project app is registered at the same path") {
		t.Errorf("same path warnings = %v", warnings)
	}

	cfg.calls = nil
	svc, cfg, _, _ = projectFixture(t)
	for _, tc := range []struct {
		p    NewProject
		want string
	}{
		{NewProject{Name: "app", Path: "~/code/new"}, `project "app" already exists`},
		{NewProject{Name: "", Path: "~/code/new"}, "project name is required"},
		{NewProject{Name: "x", Path: "~/missing"}, "no such file or directory"},
		{NewProject{Name: "x", Path: "~/file"}, "is not a directory"},
		{NewProject{Name: "x"}, "project path is required"},
	} {
		if _, _, err := svc.Add(bg, tc.p); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.p, err, tc.want)
		}
	}
	if len(cfg.calls) != 0 {
		t.Errorf("refused adds reached the config: %v", cfg.calls)
	}
}

func TestUpdateProjectChecksTasks(t *testing.T) {
	svc, cfg, store, home := projectFixture(t)
	name, path := "web", "~/code/new"
	if _, err := svc.Update(bg, "app", ProjectChange{Name: &name, Path: &path}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.calls, ";"); got != "update app name=web path="+filepath.Join(home, "code/new") {
		t.Errorf("calls = %q", got)
	}
	if names := projectNames(svc); names != "web lib" {
		t.Errorf("projects after update = %s", names)
	}

	task, _ := store.CreateTask(bg, domain.Task{Project: "web", Title: "x", State: domain.TaskCompleted})
	name = "site"
	if _, err := svc.Update(bg, "web", ProjectChange{Name: &name}); err == nil || !strings.Contains(err.Error(), "has 1 task(s), whose history refers to it by name") {
		t.Errorf("rename with tasks: %v", err)
	}
	taken := "lib"
	if _, err := svc.Update(bg, "web", ProjectChange{Name: &taken}); err == nil || !strings.Contains(err.Error(), `"lib" already exists`) {
		t.Errorf("rename to existing: %v", err)
	}
	store.SaveWorktree(bg, domain.Worktree{TaskID: task.ID, Project: "web", State: domain.WorktreeActive})
	if _, err := svc.Update(bg, "web", ProjectChange{Path: &path}); err == nil || !strings.Contains(err.Error(), "active worktrees for T1") {
		t.Errorf("move with worktree: %v", err)
	}
	same := "web"
	if c, err := svc.Update(bg, "web", ProjectChange{Name: &same}); err != nil || c.Name != nil {
		t.Errorf("same name: %+v %v", c, err)
	}
	if _, err := svc.Update(bg, "nope", ProjectChange{Name: &name}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	if len(cfg.calls) != 1 {
		t.Errorf("refused updates reached the config: %v", cfg.calls)
	}
}

func TestRemoveProjectChecksTasks(t *testing.T) {
	svc, cfg, store, _ := projectFixture(t)
	open, _ := store.CreateTask(bg, domain.Task{Project: "app", Title: "x", State: domain.TaskInProgress})
	store.CreateTask(bg, domain.Task{Project: "app", Title: "y", State: domain.TaskCompleted})
	if _, err := svc.Remove(bg, "app"); err == nil || !strings.Contains(err.Error(), "has open tasks T1") {
		t.Errorf("open task: %v", err)
	}
	open.State = domain.TaskCancelled
	store.UpdateTask(bg, open)
	store.SaveWorktree(bg, domain.Worktree{TaskID: open.ID, Project: "app", State: domain.WorktreeActive})
	if _, err := svc.Remove(bg, "app"); err == nil || !strings.Contains(err.Error(), "active worktrees for T1") {
		t.Errorf("worktree: %v", err)
	}
	store.SaveWorktree(bg, domain.Worktree{TaskID: open.ID, Project: "app", State: domain.WorktreeRemoved})
	if n, err := svc.Remove(bg, "app"); err != nil || n != 2 {
		t.Errorf("remove = %d, %v", n, err)
	}
	if got := strings.Join(cfg.calls, ";"); got != "remove app" {
		t.Errorf("calls = %q", got)
	}
}

func projectNames(s *ProjectService) string {
	var names []string
	for _, p := range s.Projects() {
		names = append(names, p.Name)
	}
	return strings.Join(names, " ")
}

func TestProjectChangesReachRunningServices(t *testing.T) {
	f := newTaskFixture(t)
	projects := []domain.Project{{Name: "app", RootPath: t.TempDir()}}
	cfg := &fakeProjectConfig{projects: projects}
	svc := NewProjectService(projects, cfg, f.store, ProjectOptions{Workspaces: f.ws, Tasks: f.svc})

	id, err := f.ws.StartProcess(bg, "app", "dev", "tests", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Remove(bg, "app"); err == nil || !strings.Contains(err.Error(), "has running processes (dev/tests); stop them first") {
		t.Fatalf("remove with a running process: %v", err)
	}
	f.sup.setState(id, domain.StateExited, 0)
	if _, err := svc.Remove(bg, "app"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ws.StartProcess(bg, "app", "dev", "tests", StartOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("workspace service still knows the project: %v", err)
	}
	if _, err := f.svc.AddTask(bg, NewTask{Project: "app", Title: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("task service still knows the project: %v", err)
	}

	added := t.TempDir()
	if _, _, err := svc.Add(bg, NewProject{Name: "web", Path: added}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddTask(bg, NewTask{Project: "web", Title: "x"}); err != nil {
		t.Errorf("task service does not know the new project: %v", err)
	}
}
