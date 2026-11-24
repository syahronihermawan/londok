package domain

import "testing"

func TestNextAgentState(t *testing.T) {
	ev := func(k AgentEventKind) AgentEvent { return AgentEvent{Kind: k} }
	tests := []struct {
		name string
		cur  AgentState
		ev   AgentEvent
		want AgentState
	}{
		{"session start", AgentStarting, ev(AgentEventSessionStarted), AgentIdle},
		{"prompt", AgentIdle, ev(AgentEventPromptSubmitted), AgentWorking},
		{"tool start", AgentWorking, ev(AgentEventToolStarted), AgentWorking},
		{"permission", AgentWorking, ev(AgentEventPermissionRequired), AgentWaitingForInput},
		{"tool finished after approval", AgentWaitingForInput, ev(AgentEventToolFinished), AgentWorking},
		{"turn finished", AgentWorking, ev(AgentEventTurnFinished), AgentIdle},
		{"idle notification", AgentWorking, ev(AgentEventIdle), AgentIdle},
		{"new prompt after unanswered permission", AgentWaitingForInput, ev(AgentEventPromptSubmitted), AgentWorking},
		{"session end", AgentIdle, ev(AgentEventSessionEnded), AgentStopped},
		{"other events change nothing", AgentWorking, ev(AgentEventOther), AgentWorking},
		{"unknown stays unknown on other", AgentUnknown, ev(AgentEventOther), AgentUnknown},
		{"unknown recovers on a real event", AgentUnknown, ev(AgentEventPromptSubmitted), AgentWorking},
		{"subagent events ignored", AgentIdle, AgentEvent{Kind: AgentEventToolStarted, Subagent: true}, AgentIdle},
		{"nothing after the end", AgentStopped, ev(AgentEventPromptSubmitted), AgentStopped},
		{"failed is final", AgentFailed, ev(AgentEventSessionStarted), AgentFailed},
	}
	for _, tt := range tests {
		if got := NextAgentState(tt.cur, tt.ev); got != tt.want {
			t.Errorf("%s: NextAgentState(%s, %s) = %s, want %s", tt.name, tt.cur, tt.ev.Kind, got, tt.want)
		}
	}
}

func TestAgentStateTerminal(t *testing.T) {
	for s, want := range map[AgentState]bool{
		AgentCompleted: true, AgentFailed: true, AgentStopped: true,
		AgentStarting: false, AgentIdle: false, AgentWorking: false, AgentWaitingForInput: false, AgentUnknown: false,
	} {
		if s.Terminal() != want {
			t.Errorf("%s.Terminal() = %v", s, !want)
		}
	}
}

func TestWorkspaceAgent(t *testing.T) {
	w := Workspace{Agents: []AgentDefinition{{Name: "claude"}}}
	if a, ok := w.Agent("claude"); !ok || a.Name != "claude" {
		t.Error("Agent(claude) not found")
	}
	if _, ok := w.Agent("x"); ok {
		t.Error("Agent(x) found")
	}
	if got := NewAgentID("p", "w", "a", 2); got != "p/w/a#2" {
		t.Errorf("NewAgentID = %s", got)
	}
}

func TestNextAgentStateForHeadless(t *testing.T) {
	ev := func(k AgentEventKind) AgentEvent { return AgentEvent{Kind: k} }
	tests := []struct {
		mode Mode
		cur  AgentState
		ev   AgentEvent
		want AgentState
	}{
		// Nobody can answer: a denied permission does not wait.
		{ModeHeadless, AgentWorking, ev(AgentEventPermissionRequired), AgentWorking},
		{ModeInteractive, AgentWorking, ev(AgentEventPermissionRequired), AgentWaitingForInput},
		// A headless session's end completes it.
		{ModeHeadless, AgentIdle, ev(AgentEventSessionEnded), AgentCompleted},
		{ModeInteractive, AgentIdle, ev(AgentEventSessionEnded), AgentStopped},
		{ModeHeadless, AgentStarting, ev(AgentEventPromptSubmitted), AgentWorking},
		{ModeHeadless, AgentCompleted, ev(AgentEventPromptSubmitted), AgentCompleted},
		{ModeHeadless, AgentWorking, AgentEvent{Kind: AgentEventSessionEnded, Subagent: true}, AgentWorking},
	}
	for _, tt := range tests {
		if got := NextAgentStateFor(tt.mode, tt.cur, tt.ev); got != tt.want {
			t.Errorf("NextAgentStateFor(%s, %s, %s) = %s, want %s", tt.mode, tt.cur, tt.ev.Kind, got, tt.want)
		}
	}
}
