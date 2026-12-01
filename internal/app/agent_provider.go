package app

import (
	"context"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// AgentProvider adapts one coding-agent CLI. Implementations hold all
// provider-specific knowledge: command-line flags and event formats. The
// application layer only sees normalized domain types.
type AgentProvider interface {
	// Executable is the command that runs the agent, resolved like any
	// process executable.
	Executable() string
	// Info describes the provider's options, for configuration and forms.
	Info() ProviderInfo
	// Validate checks the provider-specific options of a definition.
	Validate(def domain.AgentDefinition) error
	// Launch returns the arguments and environment for a session. The
	// provider must arrange for each of the session's events to be recorded
	// as one line of JSON in req.EventsPath, either by running req.Hook with
	// the event on stdin or by appending to the file itself. A non-empty
	// prompt is submitted as the session's first message.
	Launch(def domain.AgentDefinition, req LaunchRequest) (AgentLaunch, error)
	// ParseEvent converts one recorded event, a single line of JSON, into a
	// normalized event. Events it does not understand map to
	// domain.AgentEventOther rather than to a guessed state.
	ParseEvent(line []byte) (domain.AgentEvent, error)
	// Risks explains what a definition lets the agent do without asking,
	// for warnings when agents are configured.
	Risks(def domain.AgentDefinition) []domain.AgentRisk
}

// ProviderInfo describes a provider's options.
type ProviderInfo struct {
	// PermissionModes are the modes a definition may name, from the one
	// that allows least. The first is used when a definition names none.
	PermissionModes []PermissionMode
	// ToolsExample shows allowed_tools entries in the provider's syntax.
	ToolsExample string
	// ModelExample shows a model name; ModelRequired means a definition
	// must name one.
	ModelExample  string
	ModelRequired bool
	// Budget reports whether a headless session's spend can be capped.
	Budget bool
	// DefaultAgent, if set, means a definition may choose one of the
	// provider's own agents (ProviderAgent); this one runs otherwise.
	DefaultAgent string
}

// PermissionMode is one of a provider's permission modes.
type PermissionMode struct{ Name, Hint string }

// DefaultPermissionMode is the mode a definition naming none gets.
func (i ProviderInfo) DefaultPermissionMode() string {
	if len(i.PermissionModes) == 0 {
		return ""
	}
	return i.PermissionModes[0].Name
}

// ProviderAgentLister is implemented by providers that run one of their own
// agents, chosen by a definition's ProviderAgent.
type ProviderAgentLister interface {
	// ProviderAgents lists the agents a definition may choose, as the
	// provider's executable reports them when run in the definition's
	// working directory with its env.
	ProviderAgents(ctx context.Context, executable string, def domain.AgentDefinition) ([]string, error)
}

// ConversationLister is implemented by providers that can continue an
// earlier conversation (ADR-030). Launch then honors LaunchRequest.Resume.
type ConversationLister interface {
	// Conversations lists the conversations a definition can continue: the
	// provider's own, in the definition's working directory and with its
	// env, whoever started them. The newest come first.
	Conversations(ctx context.Context, def domain.AgentDefinition) ([]Conversation, error)
}

// Conversation is an earlier conversation an agent can continue.
type Conversation struct {
	// ID is the provider's identifier, given back in LaunchRequest.Resume.
	ID string
	// Title is the conversation's name, or its first message; it may be
	// empty.
	Title     string
	UpdatedAt time.Time
	// Size is the provider's record of it, in bytes.
	Size int64
}

// AgentPreparer is implemented by providers that inspect their executable
// before a launch, for example to check the agent a definition chose.
type AgentPreparer interface {
	// Prepare runs before Launch with the resolved executable; its result
	// is passed to Launch as LaunchRequest.Prepared.
	Prepare(ctx context.Context, def domain.AgentDefinition, executable string) (any, error)
}

// LaunchRequest is what Londok gives a provider to launch a session.
type LaunchRequest struct {
	// SessionID is an identifier Londok chose for the session. Providers
	// that let Londok name the session use it.
	SessionID string
	// Hook is a command (an argv) that appends the JSON object on its stdin
	// to EventsPath.
	Hook []string
	// EventsPath is the session's event file; it exists and is empty.
	EventsPath string
	// Dir is a private directory for the files the launch returns.
	Dir string
	// Prompt, if not empty, is the session's first message.
	Prompt string
	// Prepared is what the provider's Prepare returned, if it has one.
	Prepared any
	// Resume, if set, continues that conversation (a Conversation's ID)
	// instead of starting one; only providers that are ConversationListers
	// get it. With Fork, a copy of it is continued under SessionID, and the
	// original is left alone.
	Resume string
	Fork   bool
}

// AgentLaunch describes how to start an agent session.
type AgentLaunch struct {
	Args []string
	// Env holds overrides applied on top of Londok's environment.
	Env map[string]string
	// SessionID is the provider's identifier for the session, if it is known
	// at launch. When it is empty the provider assigns one, and the first
	// event of a main session tells it.
	SessionID string
	// Files are written into the request's Dir, by name, before the session
	// starts.
	Files map[string][]byte
}
