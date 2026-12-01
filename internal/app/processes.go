package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/syahronihermawan/londok/internal/domain"
)

// ProcessSpec is a process as written in the configuration.
type ProcessSpec struct {
	Name       string
	Mode       domain.Mode
	Executable string
	Args       []string
	// WorkingDir is as written: relative to the project root, absolute, or
	// starting with ~/; empty means the project root.
	WorkingDir string
	Env        map[string]string
	AutoStart  bool
	// NoColor is written as color: false.
	NoColor   bool
	DependsOn []string
	Ready     domain.ReadyCheck
	Restart   domain.RestartPolicy
}

// AgentSpec is an agent as written in the configuration.
type AgentSpec struct {
	Name     string
	Provider string
	Mode     domain.Mode
	// WorkingDir is as written; empty means the project root.
	WorkingDir     string
	Env            map[string]string
	Model          string
	PermissionMode string
	AllowedTools   []string
	ProviderAgent  string
	MaxBudgetUSD   float64
	AutoStart      bool
}

// Definition returns the agent definition the spec describes, with the
// working directory as written.
func (a AgentSpec) Definition() domain.AgentDefinition {
	return domain.AgentDefinition{Name: a.Name, Provider: a.Provider, Mode: a.Mode, WorkingDir: a.WorkingDir, Env: a.Env, Model: a.Model,
		PermissionMode: a.PermissionMode, AllowedTools: a.AllowedTools, ProviderAgent: a.ProviderAgent, MaxBudgetUSD: a.MaxBudgetUSD,
		AutoStart: a.AutoStart}
}

// ProcessSuggestion is a process found in a project's own scripts.
type ProcessSuggestion struct {
	Spec ProcessSpec
	// Source is where it was found, such as "package.json"; Detail is what
	// it runs, such as the script's body.
	Source, Detail string
}

// NewWorkspace describes a workspace to add. A workspace needs something to
// run, so it starts with a shell, and a Claude Code agent with manual
// permissions unless NoAgent is set.
type NewWorkspace struct {
	Name    string
	Shell   string
	NoAgent bool
	// Tools are programs from WorkspaceTools to add as interactive
	// processes, each named after its program.
	Tools []string
}

// WorkspaceTools are the programs a new workspace offers as interactive
// processes, for reviewing an agent's work beside it: an editor and a Git
// tool.
var WorkspaceTools = []string{"nvim", "lazygit"}

// InstalledTools lists the WorkspaceTools found on PATH.
func (s *ProjectService) InstalledTools() []string {
	var found []string
	for _, t := range WorkspaceTools {
		if _, err := s.lookPath(t); err == nil {
			found = append(found, t)
		}
	}
	return found
}

// workspace finds a project and one of its workspaces.
func (s *ProjectService) workspace(project, workspace string) (domain.Project, domain.Workspace, error) {
	p, ok := s.find(project)
	if !ok {
		return p, domain.Workspace{}, fmt.Errorf("project %q: %w", project, ErrNotFound)
	}
	w, ok := p.Workspace(workspace)
	if !ok {
		return p, w, fmt.Errorf("workspace %q in project %q: %w", workspace, project, ErrNotFound)
	}
	return p, w, nil
}

// AddWorkspace adds a starter workspace to a project.
func (s *ProjectService) AddWorkspace(_ context.Context, project string, w NewWorkspace) error {
	p, ok := s.find(project)
	if !ok {
		return fmt.Errorf("project %q: %w", project, ErrNotFound)
	}
	if w.Name == "" {
		return errors.New("workspace name is required")
	}
	if _, exists := p.Workspace(w.Name); exists {
		return fmt.Errorf("project %s already has a workspace %s", project, w.Name)
	}
	if w.Shell == "" {
		w.Shell = "bash"
	}
	for _, t := range w.Tools {
		if !slices.Contains(WorkspaceTools, t) {
			return fmt.Errorf("unknown tool %q (expected one of %s)", t, strings.Join(WorkspaceTools, ", "))
		}
	}
	if err := s.config.AddWorkspace(project, w); err != nil {
		return err
	}
	return s.reload()
}

// RemoveWorkspace removes a workspace with nothing running in it and no open
// tasks that use it or its agents.
func (s *ProjectService) RemoveWorkspace(ctx context.Context, project, workspace string) error {
	if _, _, err := s.workspace(project, workspace); err != nil {
		return err
	}
	var running []string
	for _, name := range s.running(project) {
		if ws, proc, _ := strings.Cut(name, "/"); ws == workspace {
			running = append(running, proc)
		}
	}
	if len(running) > 0 {
		return fmt.Errorf("%s/%s has running processes (%s); stop them first", project, workspace, strings.Join(running, ", "))
	}
	tasks, _, err := s.usage(ctx, project)
	if err != nil {
		return err
	}
	var open []domain.TaskID
	for _, t := range tasks {
		if !t.State.Closed() && (t.Workspace == workspace || strings.HasPrefix(t.Assignee, workspace+"/")) {
			open = append(open, t.ID)
		}
	}
	if len(open) > 0 {
		return fmt.Errorf("open tasks %s use %s/%s; complete, cancel, or reassign them first", joinIDs(open), project, workspace)
	}
	if err := s.config.RemoveWorkspace(project, workspace); err != nil {
		return err
	}
	if s.layouts != nil {
		s.layouts.DeleteLayouts(ctx, project, workspace)
	}
	return s.reload()
}

// Process reads a process as written in the configuration, and whether
// saving it would drop comments inside it.
func (s *ProjectService) Process(project, workspace, process string) (ProcessSpec, bool, error) {
	return s.config.Process(project, workspace, process)
}

// SaveProcess adds a process to a workspace, or replaces the one named
// original. A running process keeps running with its old definition until
// it is restarted, which the result reports; it cannot be renamed, since
// its run history and logs are kept under its name.
func (s *ProjectService) SaveProcess(_ context.Context, project, workspace, original string, p ProcessSpec) (restart bool, err error) {
	proj, ws, err := s.workspace(project, workspace)
	if err != nil {
		return false, err
	}
	if err := domain.ValidateName(p.Name); err != nil {
		return false, err
	}
	if p.Executable == "" {
		return false, errors.New("a command is required")
	}
	if p.Mode != domain.ModeManaged && p.Mode != domain.ModeInteractive {
		return false, fmt.Errorf("mode must be %s or %s", domain.ModeManaged, domain.ModeInteractive)
	}
	if len(p.Args) == 0 {
		p.Args = nil
	}
	if len(p.Env) == 0 {
		p.Env = nil
	}
	for k := range p.Env {
		if k == "" || strings.ContainsAny(k, "= \t") {
			return false, fmt.Errorf("invalid environment variable name %q", k)
		}
	}
	if original != "" && !slices.ContainsFunc(ws.Processes, func(d domain.ProcessDefinition) bool { return d.Name == original }) {
		return false, fmt.Errorf("process %q in %s/%s: %w", original, project, workspace, ErrNotFound)
	}
	if p.Name != original {
		if slices.ContainsFunc(ws.Processes, func(d domain.ProcessDefinition) bool { return d.Name == p.Name }) ||
			slices.ContainsFunc(ws.Agents, func(d domain.AgentDefinition) bool { return d.Name == p.Name }) {
			return false, fmt.Errorf("%s/%s already has a process or agent named %s", project, workspace, p.Name)
		}
	}
	restart = original != "" && s.isRunning(project, workspace, original)
	if restart && p.Name != original {
		return false, fmt.Errorf("%s is running; stop it before renaming it", original)
	}
	if original != "" && p.Name != original {
		if users := dependents(ws, original); len(users) > 0 {
			return false, fmt.Errorf("%s depends on %s; change that first", strings.Join(users, ", "), original)
		}
	}
	if err := s.checkWorkingDir(proj.RootPath, p.WorkingDir); err != nil {
		return false, err
	}
	if err := s.config.SaveProcess(project, workspace, original, p); err != nil {
		return false, err
	}
	return restart, s.reload()
}

// RemoveProcess removes a process that is not running. A workspace keeps at
// least one process or agent; remove the workspace instead.
func (s *ProjectService) RemoveProcess(_ context.Context, project, workspace, process string) error {
	_, ws, err := s.workspace(project, workspace)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(ws.Processes, func(d domain.ProcessDefinition) bool { return d.Name == process }) {
		return fmt.Errorf("process %q in %s/%s: %w", process, project, workspace, ErrNotFound)
	}
	if s.isRunning(project, workspace, process) {
		return fmt.Errorf("%s is running; stop it first", process)
	}
	if len(ws.Processes) == 1 && len(ws.Agents) == 0 {
		return fmt.Errorf("%s is the only thing %s/%s runs; remove the workspace instead", process, project, workspace)
	}
	if users := dependents(ws, process); len(users) > 0 {
		return fmt.Errorf("%s depends on %s; change that first", strings.Join(users, ", "), process)
	}
	if err := s.config.RemoveProcess(project, workspace, process); err != nil {
		return err
	}
	return s.reload()
}

// Suggestions lists processes found in a project's own scripts, leaving out
// commands the workspace already runs.
func (s *ProjectService) Suggestions(project, workspace string) []ProcessSuggestion {
	proj, ws, err := s.workspace(project, workspace)
	if err != nil || s.suggest == nil {
		return nil
	}
	var list []ProcessSuggestion
	for _, sg := range s.suggest(proj.RootPath) {
		if !slices.ContainsFunc(ws.Processes, func(d domain.ProcessDefinition) bool {
			return d.Executable == sg.Spec.Executable && slices.Equal(d.Args, sg.Spec.Args)
		}) {
			list = append(list, sg)
		}
	}
	return list
}

func (s *ProjectService) isRunning(project, workspace, process string) bool {
	if s.ws == nil {
		return false
	}
	for _, st := range s.ws.Processes() {
		if st.Project == project && st.Workspace == workspace && st.Process == process && !st.State.Terminal() {
			return true
		}
	}
	return false
}

// checkWorkingDir requires a process's working directory to exist.
func (s *ProjectService) checkWorkingDir(root, dir string) error {
	if dir == "" {
		return nil
	}
	p := dir
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := s.homeDir()
		if err != nil {
			return fmt.Errorf("expand %s: %w", dir, err)
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	info, err := os.Stat(p)
	if err != nil {
		return fmt.Errorf("working directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("working directory %s is not a directory", p)
	}
	return nil
}

// dependents lists the processes of a workspace that depend on name.
func dependents(ws domain.Workspace, name string) []string {
	var out []string
	for _, d := range ws.Processes {
		if slices.Contains(d.DependsOn, name) {
			out = append(out, d.Name)
		}
	}
	return out
}
