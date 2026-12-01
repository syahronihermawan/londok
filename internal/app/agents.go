package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/syahronihermawan/londok/internal/domain"
)

// Agent reads an agent as written in the configuration, and whether saving
// it would drop comments inside it.
func (s *ProjectService) Agent(project, workspace, agent string) (AgentSpec, bool, error) {
	return s.config.Agent(project, workspace, agent)
}

// Conversations lists the earlier conversations an agent can resume, newest
// first (ADR-030). It reads the provider's own records, so it works without
// the daemon.
func (s *ProjectService) Conversations(ctx context.Context, project, workspace, agent string) ([]Conversation, error) {
	_, ws, err := s.workspace(project, workspace)
	if err != nil {
		return nil, err
	}
	def, ok := ws.Agent(agent)
	if !ok {
		return nil, fmt.Errorf("agent %q in %s/%s: %w", agent, project, workspace, ErrNotFound)
	}
	lister, ok := s.providers[def.Provider].(ConversationLister)
	if !ok {
		return nil, fmt.Errorf("the %s provider cannot resume conversations", def.Provider)
	}
	return lister.Conversations(ctx, def)
}

// AgentProviders names the configured agent providers.
func (s *ProjectService) AgentProviders() []string {
	names := make([]string, 0, len(s.providers))
	for n := range s.providers {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// AgentProviderInfo describes a provider's options; an unknown provider has
// none.
func (s *ProjectService) AgentProviderInfo(provider string) ProviderInfo {
	if p, ok := s.providers[provider]; ok {
		return p.Info()
	}
	return ProviderInfo{}
}

// AgentRisks explains what an agent definition lets the agent do without
// asking. The provider decides; an unknown provider has no warnings.
func (s *ProjectService) AgentRisks(a AgentSpec) []domain.AgentRisk {
	p, ok := s.providers[a.Provider]
	if !ok {
		return nil
	}
	return p.Risks(a.Definition())
}

// SaveAgent adds an agent to a workspace, or replaces the one named
// original. A running agent keeps its session until it is restarted, which
// the result reports; it cannot be renamed or removed. An agent with open
// tasks assigned keeps its name, since the tasks refer to it.
func (s *ProjectService) SaveAgent(ctx context.Context, project, workspace, original string, a AgentSpec) (restart bool, err error) {
	proj, ws, err := s.workspace(project, workspace)
	if err != nil {
		return false, err
	}
	if err := domain.ValidateName(a.Name); err != nil {
		return false, err
	}
	provider, ok := s.providers[a.Provider]
	if !ok {
		return false, fmt.Errorf("unsupported provider %q (supported: %s)", a.Provider, strings.Join(s.AgentProviders(), ", "))
	}
	switch {
	case a.Mode != domain.ModeInteractive && a.Mode != domain.ModeHeadless:
		return false, fmt.Errorf("mode must be %s or %s", domain.ModeInteractive, domain.ModeHeadless)
	case a.Mode == domain.ModeHeadless && a.AutoStart:
		return false, errors.New("headless agents need a task to work on and cannot auto start")
	case a.MaxBudgetUSD < 0:
		return false, errors.New("the budget must not be negative")
	case a.MaxBudgetUSD > 0 && a.Mode != domain.ModeHeadless:
		return false, errors.New("a budget applies to headless agents only")
	}
	if len(a.AllowedTools) == 0 {
		a.AllowedTools = nil
	}
	if err := provider.Validate(a.Definition()); err != nil {
		return false, err
	}
	if original != "" && !slices.ContainsFunc(ws.Agents, func(d domain.AgentDefinition) bool { return d.Name == original }) {
		return false, fmt.Errorf("agent %q in %s/%s: %w", original, project, workspace, ErrNotFound)
	}
	if a.Name != original {
		if slices.ContainsFunc(ws.Processes, func(d domain.ProcessDefinition) bool { return d.Name == a.Name }) ||
			slices.ContainsFunc(ws.Agents, func(d domain.AgentDefinition) bool { return d.Name == a.Name }) {
			return false, fmt.Errorf("%s/%s already has a process or agent named %s", project, workspace, a.Name)
		}
	}
	restart = original != "" && s.agentRunning(project, workspace, original)
	if original != "" && a.Name != original {
		if restart {
			return false, fmt.Errorf("%s is running; stop it before renaming it", original)
		}
		if open, err := s.assignedTasks(ctx, project, workspace, original); err != nil {
			return false, err
		} else if len(open) > 0 {
			return false, fmt.Errorf("open tasks %s are assigned to %s; reassign them before renaming it", joinIDs(open), original)
		}
	}
	if err := s.checkWorkingDir(proj.RootPath, a.WorkingDir); err != nil {
		return false, err
	}
	if err := s.config.SaveAgent(project, workspace, original, a); err != nil {
		return false, err
	}
	return restart, s.reload()
}

// RemoveAgent removes an agent with no running session and no open tasks
// assigned. A workspace keeps at least one process or agent.
func (s *ProjectService) RemoveAgent(ctx context.Context, project, workspace, agent string) error {
	_, ws, err := s.workspace(project, workspace)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(ws.Agents, func(d domain.AgentDefinition) bool { return d.Name == agent }) {
		return fmt.Errorf("agent %q in %s/%s: %w", agent, project, workspace, ErrNotFound)
	}
	if s.agentRunning(project, workspace, agent) {
		return fmt.Errorf("%s is running; stop it first", agent)
	}
	open, err := s.assignedTasks(ctx, project, workspace, agent)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		return fmt.Errorf("open tasks %s are assigned to %s; reassign or close them first", joinIDs(open), agent)
	}
	if len(ws.Agents) == 1 && len(ws.Processes) == 0 {
		return fmt.Errorf("%s is the only thing %s/%s runs; remove the workspace instead", agent, project, workspace)
	}
	if err := s.config.RemoveAgent(project, workspace, agent); err != nil {
		return err
	}
	return s.reload()
}

// agentRunning reports whether a session of the agent, including one for a
// task, has not ended.
func (s *ProjectService) agentRunning(project, workspace, agent string) bool {
	if s.ws == nil {
		return false
	}
	for _, a := range s.ws.Agents() {
		if a.Project == project && a.Workspace == workspace && a.Agent == agent && !a.State.Terminal() {
			return true
		}
	}
	return false
}

// assignedTasks lists the open tasks assigned to an agent.
func (s *ProjectService) assignedTasks(ctx context.Context, project, workspace, agent string) ([]domain.TaskID, error) {
	if s.store == nil {
		return nil, nil
	}
	tasks, err := s.store.Tasks(ctx, TaskFilter{Project: project})
	if err != nil {
		return nil, err
	}
	var open []domain.TaskID
	for _, t := range tasks {
		if !t.State.Closed() && t.Assignee == workspace+"/"+agent {
			open = append(open, t.ID)
		}
	}
	return open, nil
}
