package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// NewProject describes a project to register.
type NewProject struct {
	Name string
	// Path is the project's root directory: absolute, starting with ~/, or
	// relative to the current directory.
	Path string
	// Workspace, if set, names a starter workspace with a shell and a Claude
	// Code agent with manual permissions.
	Workspace string
	// Shell is the starter workspace's shell executable.
	Shell string
}

// ProjectChange describes changes to a registered project; nil fields are
// left as they are.
type ProjectChange struct {
	Name *string
	Path *string
}

// ProjectConfig stores project registrations. Implementations validate the
// whole configuration before saving a change.
type ProjectConfig interface {
	// Projects reads the registered projects.
	Projects() ([]domain.Project, error)
	AddProject(p NewProject) error
	UpdateProject(name string, c ProjectChange) error
	RemoveProject(name string) error
	AddWorkspace(project string, w NewWorkspace) error
	RemoveWorkspace(project, workspace string) error
	// SaveProcess adds a process, or replaces the one named original.
	SaveProcess(project, workspace, original string, p ProcessSpec) error
	RemoveProcess(project, workspace, process string) error
	// Process reads a process as written, and whether saving it would drop
	// comments inside it.
	Process(project, workspace, process string) (ProcessSpec, bool, error)
	// SaveAgent adds an agent, or replaces the one named original.
	SaveAgent(project, workspace, original string, a AgentSpec) error
	RemoveAgent(project, workspace, agent string) error
	// Agent reads an agent as written, and whether saving it would drop
	// comments inside it.
	Agent(project, workspace, agent string) (AgentSpec, bool, error)
}

// ProjectOptions configures a ProjectService.
type ProjectOptions struct {
	HomeDir func() (string, error)
	Getwd   func() (string, error)
	// Workspaces and Tasks, if set, are given the new projects after each
	// change, so a running Londok uses them at once. Projects with running
	// processes are then not removed.
	Workspaces Runtime
	Tasks      *TaskService
	// Suggest finds processes in a project's own scripts.
	Suggest func(dir string) []ProcessSuggestion
	// Providers are the agent providers, by configuration name.
	Providers map[string]AgentProvider
	// Layouts, if set, has the TUI's layouts follow removed and renamed
	// workspaces and projects.
	Layouts LayoutStore
	// LookPath finds executables; nil means exec.LookPath.
	LookPath func(string) (string, error)
}

// Layout is the TUI's layout document for a workspace (ADR-027); only the
// TUI reads its contents.
type Layout struct {
	Project, Workspace string
	Document           string
	// ChangedAt is when the layout changed; an older change never replaces
	// a newer one.
	ChangedAt time.Time
}

// LayoutStore keeps layouts. ProjectService keeps them in step with the
// configuration, best effort: a layout left behind is harmless.
type LayoutStore interface {
	// DeleteLayouts removes a workspace's layout, or all of a project's
	// when workspace is empty.
	DeleteLayouts(ctx context.Context, project, workspace string) error
	RenameLayouts(ctx context.Context, from, to string) error
}

// ProjectService registers, changes, and removes projects. It refuses
// changes that would leave tasks or worktrees pointing at a project that no
// longer matches them, and never touches a project's files.
type ProjectService struct {
	projects  projectList
	config    ProjectConfig
	store     TaskStore // needed to update or remove projects
	homeDir   func() (string, error)
	getwd     func() (string, error)
	ws        Runtime
	tasks     *TaskService
	suggest   func(dir string) []ProcessSuggestion
	providers map[string]AgentProvider
	layouts   LayoutStore
	lookPath  func(string) (string, error)
}

// NewProjectService returns a service for the given registered projects.
// store may be nil when only adding projects.
func NewProjectService(projects []domain.Project, config ProjectConfig, store TaskStore, opts ProjectOptions) *ProjectService {
	s := &ProjectService{projects: projectList{list: projects}, config: config, store: store,
		homeDir: opts.HomeDir, getwd: opts.Getwd, ws: opts.Workspaces, tasks: opts.Tasks, suggest: opts.Suggest, providers: opts.Providers,
		layouts: opts.Layouts, lookPath: opts.LookPath}
	if s.lookPath == nil {
		s.lookPath = exec.LookPath
	}
	if s.homeDir == nil {
		s.homeDir = os.UserHomeDir
	}
	if s.getwd == nil {
		s.getwd = os.Getwd
	}
	return s
}

// Add registers a project. It returns the registered project and warnings
// about things that may be mistakes but are allowed.
func (s *ProjectService) Add(_ context.Context, p NewProject) (NewProject, []string, error) {
	if p.Name == "" {
		return p, nil, errors.New("project name is required")
	}
	if existing, ok := s.find(p.Name); ok {
		return p, nil, fmt.Errorf("project %q already exists (at %s)", p.Name, existing.RootPath)
	}
	path, err := s.directory(p.Path)
	if err != nil {
		return p, nil, err
	}
	p.Path = path
	if p.Shell == "" {
		p.Shell = "bash"
	}
	var warnings []string
	for _, other := range s.projects.all() {
		if other.RootPath == path {
			warnings = append(warnings, fmt.Sprintf("project %s is registered at the same path", other.Name))
		}
	}
	if err := s.config.AddProject(p); err != nil {
		return p, nil, err
	}
	return p, warnings, s.reload()
}

// Projects returns the registered projects.
func (s *ProjectService) Projects() []domain.Project { return s.projects.all() }

// reload reads the projects after a change and hands them to the services.
func (s *ProjectService) reload() error {
	projects, err := s.config.Projects()
	if err != nil {
		return fmt.Errorf("the change was saved, but reading the projects back failed: %w", err)
	}
	s.projects.set(projects)
	if s.ws != nil {
		s.ws.SetProjects(projects)
	}
	if s.tasks != nil {
		s.tasks.SetProjects(projects)
	}
	return nil
}

// Update changes a project's name or path. A project with tasks keeps its
// name, since task history and worktrees refer to it; a project with active
// worktrees keeps its path.
func (s *ProjectService) Update(ctx context.Context, name string, c ProjectChange) (ProjectChange, error) {
	if _, ok := s.find(name); !ok {
		return c, fmt.Errorf("project %q: %w", name, ErrNotFound)
	}
	if c.Name == nil && c.Path == nil {
		return c, errors.New("nothing to change: give a new name or path")
	}
	tasks, active, err := s.usage(ctx, name)
	if err != nil {
		return c, err
	}
	if c.Name != nil {
		if *c.Name == "" {
			return c, errors.New("project name is required")
		}
		if *c.Name == name {
			c.Name = nil
		} else if _, ok := s.find(*c.Name); ok {
			return c, fmt.Errorf("project %q already exists", *c.Name)
		} else if len(tasks) > 0 {
			return c, fmt.Errorf("project %s has %d task(s), whose history refers to it by name, so it cannot be renamed", name, len(tasks))
		}
	}
	if c.Path != nil {
		path, err := s.directory(*c.Path)
		if err != nil {
			return c, err
		}
		if len(active) > 0 {
			return c, fmt.Errorf("project %s has active worktrees for %s; remove them (londok task worktree remove) before moving it", name, joinIDs(active))
		}
		c.Path = &path
	}
	if c.Name == nil && c.Path == nil {
		return c, nil
	}
	if err := s.config.UpdateProject(name, c); err != nil {
		return c, err
	}
	if c.Name != nil && s.layouts != nil {
		s.layouts.RenameLayouts(ctx, name, *c.Name)
	}
	return c, s.reload()
}

// Remove unregisters a project. Its files are not touched, and its closed
// tasks stay in the task history. A project with open tasks or active
// worktrees is not removed. It returns how many closed tasks remain.
func (s *ProjectService) Remove(ctx context.Context, name string) (int, error) {
	if _, ok := s.find(name); !ok {
		return 0, fmt.Errorf("project %q: %w", name, ErrNotFound)
	}
	tasks, active, err := s.usage(ctx, name)
	if err != nil {
		return 0, err
	}
	var open []domain.TaskID
	for _, t := range tasks {
		if !t.State.Closed() {
			open = append(open, t.ID)
		}
	}
	if len(open) > 0 {
		return 0, fmt.Errorf("project %s has open tasks %s; complete or cancel them first", name, joinIDs(open))
	}
	if len(active) > 0 {
		return 0, fmt.Errorf("project %s has active worktrees for %s; remove them (londok task worktree remove) first", name, joinIDs(active))
	}
	if running := s.running(name); len(running) > 0 {
		return 0, fmt.Errorf("project %s has running processes (%s); stop them first", name, strings.Join(running, ", "))
	}
	if err := s.config.RemoveProject(name); err != nil {
		return 0, err
	}
	if s.layouts != nil {
		s.layouts.DeleteLayouts(ctx, name, "")
	}
	return len(tasks), s.reload()
}

// running names a project's processes and agents that have not ended.
func (s *ProjectService) running(project string) []string {
	if s.ws == nil {
		return nil
	}
	var names []string
	for _, st := range s.ws.Processes() {
		if st.Project == project && !st.State.Terminal() {
			names = append(names, st.Workspace+"/"+st.Process)
		}
	}
	slices.Sort(names)
	return names
}

func (s *ProjectService) find(name string) (domain.Project, bool) {
	for _, p := range s.projects.all() {
		if p.Name == name {
			return p, true
		}
	}
	return domain.Project{}, false
}

// usage returns a project's tasks and the tasks with active worktrees.
func (s *ProjectService) usage(ctx context.Context, name string) ([]domain.Task, []domain.TaskID, error) {
	if s.store == nil {
		return nil, nil, errors.New("the task database is not available")
	}
	tasks, err := s.store.Tasks(ctx, TaskFilter{Project: name})
	if err != nil {
		return nil, nil, err
	}
	var active []domain.TaskID
	for _, t := range tasks {
		w, err := s.store.Worktree(ctx, t.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if w.State == domain.WorktreeActive {
			active = append(active, t.ID)
		}
	}
	return tasks, active, nil
}

// directory resolves a path to an absolute, existing directory.
func (s *ProjectService) directory(p string) (string, error) {
	if p == "" {
		return "", errors.New("project path is required")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := s.homeDir()
		if err != nil {
			return "", fmt.Errorf("expand %s: %w", p, err)
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		wd, err := s.getwd()
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", p, err)
		}
		p = filepath.Join(wd, p)
	}
	p = filepath.Clean(p)
	info, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("project path: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project path %s is not a directory", p)
	}
	return p, nil
}

func joinIDs(ids []domain.TaskID) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = id.String()
	}
	return strings.Join(names, ", ")
}
