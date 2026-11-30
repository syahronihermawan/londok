package domain

import (
	"fmt"
	"time"
)

// AgentDefinition configures a coding-agent session. Provider-specific
// options are validated by the provider's adapter, not here.
type AgentDefinition struct {
	Name     string
	Provider string
	// Mode is ModeInteractive (a PTY session the user attaches to) or
	// ModeHeadless (one prompt, no terminal, permissions decided in advance).
	Mode Mode
	// WorkingDir is an absolute, cleaned path, like a process's.
	WorkingDir string
	// Env holds overrides applied on top of the inherited environment, such
	// as CLAUDE_CONFIG_DIR for a second account. Variables the provider sets
	// itself cannot be overridden.
	Env            map[string]string
	Model          string
	PermissionMode string
	AllowedTools   []string
	// ProviderAgent names one of the provider's own agents to run as, for
	// providers that have them; empty means the provider's default.
	ProviderAgent string
	// MaxBudgetUSD caps the spend of a headless session; zero means none.
	MaxBudgetUSD float64
	AutoStart    bool
}

// AgentID identifies one session of an agent definition while DevDock runs,
// in the form "project/workspace/agent#run". It equals the ID of the process
// running the session.
type AgentID string

// AgentState is the lifecycle state of a coding agent. It is separate from
// the state of the process the agent runs in, and from any task state.
type AgentState string

const (
	// AgentStarting: the session was launched; no event has confirmed it yet.
	AgentStarting AgentState = "starting"
	// AgentIdle: the agent finished its turn and waits for a new prompt.
	AgentIdle AgentState = "idle"
	// AgentWorking: the agent is processing a prompt.
	AgentWorking AgentState = "working"
	// AgentWaitingForInput: the agent is blocked on the user mid-turn, for
	// example to approve a tool.
	AgentWaitingForInput AgentState = "waiting_for_input"
	// AgentCompleted: a session with a defined end finished normally.
	// Interactive sessions end as stopped, never completed.
	AgentCompleted AgentState = "completed"
	// AgentFailed: the session ended abnormally.
	AgentFailed AgentState = "failed"
	// AgentStopped: the session ended, normally or because it was stopped.
	AgentStopped AgentState = "stopped"
	// AgentUnknown: DevDock has no reliable signal about the agent's state.
	AgentUnknown AgentState = "unknown"
)

// Terminal reports whether s is a final state.
func (s AgentState) Terminal() bool {
	return s == AgentCompleted || s == AgentFailed || s == AgentStopped
}

// AgentEventKind is a provider-neutral kind of agent event. Provider adapters
// translate their own events into these.
type AgentEventKind string

const (
	AgentEventSessionStarted  AgentEventKind = "session_started"
	AgentEventPromptSubmitted AgentEventKind = "prompt_submitted"
	AgentEventToolStarted     AgentEventKind = "tool_started"
	AgentEventToolFinished    AgentEventKind = "tool_finished"
	// AgentEventWorking reports that the agent is processing, without a
	// more specific event such as a tool starting.
	AgentEventWorking            AgentEventKind = "working"
	AgentEventPermissionRequired AgentEventKind = "permission_required"
	AgentEventTurnFinished       AgentEventKind = "turn_finished"
	// AgentEventIdle reports that the agent has been waiting for a prompt.
	AgentEventIdle         AgentEventKind = "idle"
	AgentEventSessionEnded AgentEventKind = "session_ended"
	// AgentEventOther is an event that carries no state information.
	AgentEventOther AgentEventKind = "other"
)

// AgentEvent is a normalized event from an agent session.
type AgentEvent struct {
	Kind AgentEventKind
	Time time.Time
	// SessionID is the provider's session identifier, used to reject events
	// from other sessions.
	SessionID string
	// Subagent is true for events from a helper agent the main agent started;
	// they do not describe the main agent's state.
	Subagent bool
	// Tool names the tool involved, if any.
	Tool string
	// Target is what the tool acts on, such as a command or a file, when
	// the provider says; it is shown, never interpreted.
	Target string
	// Detail is short, provider-supplied context such as an end reason.
	Detail string
}

// NextAgentState returns the state after ev. Events that carry no state
// information, subagent events, and events after the session ended leave
// the state unchanged.
func NextAgentState(cur AgentState, ev AgentEvent) AgentState {
	if cur.Terminal() || ev.Subagent {
		return cur
	}
	switch ev.Kind {
	case AgentEventSessionStarted, AgentEventTurnFinished, AgentEventIdle:
		return AgentIdle
	case AgentEventPromptSubmitted, AgentEventToolStarted, AgentEventToolFinished, AgentEventWorking:
		return AgentWorking
	case AgentEventPermissionRequired:
		return AgentWaitingForInput
	case AgentEventSessionEnded:
		return AgentStopped
	}
	return cur
}

// NextAgentStateFor is NextAgentState for a session in the given mode. A
// headless session has nobody to answer a permission request, so the
// provider denies it and the agent keeps going; and its end completes it.
func NextAgentStateFor(mode Mode, cur AgentState, ev AgentEvent) AgentState {
	if mode != ModeHeadless || cur.Terminal() || ev.Subagent {
		return NextAgentState(cur, ev)
	}
	switch ev.Kind {
	case AgentEventPermissionRequired:
		return AgentWorking
	case AgentEventSessionEnded:
		return AgentCompleted
	}
	return NextAgentState(cur, ev)
}

// AgentStatus is a snapshot of an agent session. It is plain data.
type AgentStatus struct {
	ID        AgentID
	Project   string
	Workspace string
	Agent     string
	Run       int
	Provider  string
	// ProviderSessionID is the provider's session identifier. It is distinct
	// from the process ID.
	ProviderSessionID string
	// Mode is the session's mode.
	Mode Mode
	// Denied lists tools whose use was denied in a headless session.
	Denied []string
	// ProcessID is the process running the session.
	ProcessID ProcessID
	// TaskID is the task the session was started for, if any.
	TaskID TaskID

	State AgentState
	// Detail explains the state, for example the tool awaiting permission.
	Detail      string
	StartedAt   time.Time
	LastEventAt time.Time
	FinishedAt  time.Time
}

// NewAgentID returns the ID for a run of an agent definition.
func NewAgentID(project, workspace, agent string, run int) AgentID {
	return AgentID(fmt.Sprintf("%s/%s/%s#%d", project, workspace, agent, run))
}

// AgentRisk is a provider's warning about what an agent definition allows.
type AgentRisk struct {
	Message string
	// High marks risks that deserve a strong warning.
	High bool
	// Confirm marks risks that need explicit confirmation when a change
	// introduces them, such as acting without asking.
	Confirm bool
}
