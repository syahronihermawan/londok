package app

import "github.com/helloEmsah/devdock/internal/domain"

// AgentProvider adapts one coding-agent CLI. Implementations hold all
// provider-specific knowledge: command-line flags and event formats. The
// application layer only sees normalized domain types.
type AgentProvider interface {
	// Executable is the command that runs the agent, resolved like any
	// process executable.
	Executable() string
	// Validate checks the provider-specific options of a definition.
	Validate(def domain.AgentDefinition) error
	// Launch returns the arguments and environment for an interactive
	// session. The provider must arrange for hook (an argv) to run for each
	// event, with the event's JSON object on stdin, and must use sessionID as
	// the session's identifier. A non-empty prompt is submitted as the
	// session's first message.
	Launch(def domain.AgentDefinition, sessionID string, hook []string, prompt string) (AgentLaunch, error)
	// ParseEvent converts one recorded event, a single line of JSON, into a
	// normalized event. Events it does not understand map to
	// domain.AgentEventOther rather than to a guessed state.
	ParseEvent(line []byte) (domain.AgentEvent, error)
	// Risks explains what a definition lets the agent do without asking,
	// for warnings when agents are configured.
	Risks(def domain.AgentDefinition) []domain.AgentRisk
}

// AgentLaunch describes how to start an agent session.
type AgentLaunch struct {
	Args []string
	// Env holds overrides applied on top of DevDock's environment.
	Env map[string]string
}
