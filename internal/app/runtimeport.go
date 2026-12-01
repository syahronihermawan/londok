package app

import (
	"context"

	"github.com/syahronihermawan/londok/internal/domain"
)

// Runtime is what the task, orchestration, and project services need from
// the processes and agent sessions that run: a WorkspaceService in the same
// process, or a client of the Londok daemon that runs one (ADR-026).
type Runtime interface {
	StartProcess(ctx context.Context, project, workspace, process string, opts StartOptions) (domain.ProcessID, error)
	StopProcess(ctx context.Context, id domain.ProcessID, opts StopOptions) error
	Status(id domain.ProcessID) (domain.ProcessStatus, error)
	Processes() []domain.ProcessStatus
	StartAgent(ctx context.Context, project, workspace, agent string, opts StartOptions) (domain.AgentID, error)
	Agents() []domain.AgentStatus
	// SetProjects hands over the projects read back after a configuration
	// change.
	SetProjects(projects []domain.Project)
}

var _ Runtime = (*WorkspaceService)(nil)
