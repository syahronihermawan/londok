package domain

import "testing"

func TestNewProcessID(t *testing.T) {
	if got, want := NewProcessID("app", "dev", "web", 3), ProcessID("app/dev/web#3"); got != want {
		t.Fatalf("NewProcessID = %q, want %q", got, want)
	}
}

func TestCanTransition(t *testing.T) {
	all := []ProcessState{StateStarting, StateRunning, StateStopping, StateExited, StateFailed, StateUnknown}
	allowed := map[[2]ProcessState]bool{
		{StateStarting, StateRunning}: true,
		{StateStarting, StateFailed}:  true,
		{StateRunning, StateStopping}: true,
		{StateRunning, StateExited}:   true,
		{StateRunning, StateFailed}:   true,
		{StateStopping, StateExited}:  true,
		{StateStopping, StateUnknown}: true,
		{StateUnknown, StateExited}:   true,
		{StateUnknown, StateFailed}:   true,
	}
	for _, from := range all {
		for _, to := range all {
			want := allowed[[2]ProcessState{from, to}]
			if got := CanTransition(from, to); got != want {
				t.Errorf("CanTransition(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestTerminal(t *testing.T) {
	for _, s := range []ProcessState{StateExited, StateFailed} {
		if !s.Terminal() {
			t.Errorf("%s.Terminal() = false", s)
		}
	}
	for _, s := range []ProcessState{StateStarting, StateRunning, StateStopping, StateUnknown} {
		if s.Terminal() {
			t.Errorf("%s.Terminal() = true", s)
		}
	}
}

func TestTerminalSizeValid(t *testing.T) {
	for _, tt := range []struct {
		size TerminalSize
		want bool
	}{
		{TerminalSize{80, 24}, true},
		{TerminalSize{0, 24}, false},
		{TerminalSize{80, -1}, false},
		{TerminalSize{70000, 24}, false},
	} {
		if got := tt.size.Valid(); got != tt.want {
			t.Errorf("%+v.Valid() = %v, want %v", tt.size, got, tt.want)
		}
	}
}
