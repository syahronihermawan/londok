package terminal

import (
	"fmt"
	"reflect"
	"testing"
)

func TestModeTracker(t *testing.T) {
	tests := []struct {
		name    string
		chunks  []string
		alt     bool
		restore string
		reset   string
	}{
		{
			name:  "default state",
			reset: "\x1b[0m",
		},
		{
			name:    "full-screen app",
			chunks:  []string{"\x1b[?1049h\x1b[?1h\x1b=\x1b[?25l", "hello\x1b[?2004h\x1b[?1000;1006h"},
			alt:     true,
			restore: "\x1b[?1049h\x1b[?1h\x1b[?25l\x1b[?1000h\x1b[?1006h\x1b[?2004h\x1b=",
			reset:   "\x1b[?2004l\x1b[?1006l\x1b[?1000l\x1b[?25h\x1b[?1l\x1b>\x1b[0m\x1b[?1049l",
		},
		{
			name:    "sequence split across chunks",
			chunks:  []string{"text\x1b[?10", "49h more \x1b", "[?25", "l"},
			alt:     true,
			restore: "\x1b[?1049h\x1b[?25l",
			reset:   "\x1b[?25h\x1b[0m\x1b[?1049l",
		},
		{
			name:   "modes turned off again",
			chunks: []string{"\x1b[?1049h\x1b[?2004h", "\x1b[?2004l\x1b[?1049l\x1b[?25l\x1b[?25h"},
			reset:  "\x1b[0m",
		},
		{
			name:    "kitty keyboard stack",
			chunks:  []string{"\x1b[>1u\x1b[>3u\x1b[>5u\x1b[<u"},
			restore: "\x1b[>1u\x1b[>3u",
			reset:   "\x1b[<2u\x1b[0m",
		},
		{
			name:    "kitty set and pop many",
			chunks:  []string{"\x1b[=7;1u", "\x1b[>1u\x1b[<5u\x1b[>2u"},
			restore: "\x1b[>2u",
			reset:   "\x1b[<1u\x1b[0m",
		},
		{
			name:   "full reset",
			chunks: []string{"\x1b[?1049h\x1b[?2004h\x1bc"},
			reset:  "\x1b[0m",
		},
		{
			name:    "untracked and malformed sequences ignored",
			chunks:  []string{"\x1b[31mred\x1b[0m\x1b[?9999h\x1b[\x07\x1b]0;title\x07\x1b[?1004h"},
			restore: "\x1b[?1004h",
			reset:   "\x1b[?1004l\x1b[0m",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewModeTracker()
			for _, c := range tt.chunks {
				m.Feed([]byte(c))
			}
			if m.AltScreen() != tt.alt {
				t.Errorf("AltScreen = %v, want %v", m.AltScreen(), tt.alt)
			}
			if got := string(m.RestoreSequence()); got != tt.restore {
				t.Errorf("RestoreSequence = %q, want %q", got, tt.restore)
			}
			if got := string(m.ResetSequence()); got != tt.reset {
				t.Errorf("ResetSequence = %q, want %q", got, tt.reset)
			}
		})
	}
}

func TestModeTrackerCloneIsIndependent(t *testing.T) {
	m := NewModeTracker()
	m.Feed([]byte("\x1b[?1049h\x1b[>1u"))
	c := m.Clone()
	m.Feed([]byte("\x1b[?1049l\x1b[<u"))
	if !c.AltScreen() || string(c.RestoreSequence()) != "\x1b[?1049h\x1b[>1u" {
		t.Errorf("clone changed: %q", c.RestoreSequence())
	}
}

func TestModeTrackerDropsOverlongPending(t *testing.T) {
	m := NewModeTracker()
	m.Feed([]byte("\x1b[?" + fmt.Sprint(make([]byte, 100))))
	m.Feed([]byte("\x1b[?2004h"))
	if got := string(m.RestoreSequence()); got != "\x1b[?2004h" {
		t.Errorf("RestoreSequence = %q", got)
	}
}

func data(s string) InputEvent { return InputEvent{Data: []byte(s)} }

var detach = InputEvent{Detach: true}

func TestDetachScanner(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   []InputEvent
		flush  string
	}{
		{"plain text", []string{"hello"}, []InputEvent{data("hello")}, ""},
		{"ctrl-]", []string{"ab\x1dcd"}, []InputEvent{data("ab"), detach, data("cd")}, ""},
		{"double ctrl-]", []string{"\x1d\x1d"}, []InputEvent{detach, detach}, ""},
		{"kitty press", []string{"x\x1b[93;5u"}, []InputEvent{data("x"), detach}, ""},
		{"kitty press with event type", []string{"\x1b[93;5:1u"}, []InputEvent{detach}, ""},
		{"kitty repeat", []string{"\x1b[93;5:2u"}, []InputEvent{detach}, ""},
		{"kitty release swallowed", []string{"\x1b[93;5:3uz"}, []InputEvent{data("z")}, ""},
		{"modifyOtherKeys", []string{"\x1b[27;5;93~"}, []InputEvent{detach}, ""},
		{"split kitty sequence", []string{"a\x1b[93", ";5u"}, []InputEvent{data("a"), detach}, ""},
		{"other CSI passes through", []string{"\x1b[A\x1b[97;5u"}, []InputEvent{data("\x1b[A\x1b[97;5u")}, ""},
		{"lone escape not held", []string{"\x1b"}, []InputEvent{data("\x1b")}, ""},
		{"escape then letter", []string{"\x1bx"}, []InputEvent{data("\x1bx")}, ""},
		{"incomplete CSI held until flush", []string{"\x1b[9"}, nil, "\x1b[9"},
		{"incomplete CSI completed as other key", []string{"\x1b[", "B"}, []InputEvent{data("\x1b[B")}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s DetachScanner
			var got []InputEvent
			for _, c := range tt.chunks {
				got = append(got, s.Scan([]byte(c))...)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("events = %+v, want %+v", got, tt.want)
			}
			if f := string(s.Flush()); f != tt.flush {
				t.Errorf("Flush = %q, want %q", f, tt.flush)
			}
		})
	}
}

// Button tracking alone asks for clicks; button-event or any-event tracking
// also for drags, as Neovim's mouse=a does.
func TestModeTrackerMouse(t *testing.T) {
	m := NewModeTracker()
	m.Feed([]byte("\x1b[?1000h\x1b[?1006h"))
	if !m.MouseTracking() || !m.MouseSGR() || m.MouseDrag() {
		t.Errorf("1000: tracking %v sgr %v drag %v", m.MouseTracking(), m.MouseSGR(), m.MouseDrag())
	}
	m.Feed([]byte("\x1b[?1002h"))
	if !m.MouseDrag() {
		t.Error("1002 does not report drags")
	}
	m.Feed([]byte("\x1b[?1002l\x1b[?1000l"))
	if m.MouseTracking() || m.MouseDrag() {
		t.Error("still tracking after reset")
	}
}
