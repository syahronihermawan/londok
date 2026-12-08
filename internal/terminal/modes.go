// Package terminal implements the pieces of interactive attach that deal with
// terminal protocol: tracking the modes an application enabled, recognizing
// the detach key, and proxying a raw terminal to a PTY session.
//
// It is not a terminal emulator. It only follows the handful of mode-setting
// escape sequences needed to restore or reset a terminal when a user attaches
// to or detaches from a running program.
package terminal

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	esc = 0x1b
	// maxPending bounds an incomplete escape sequence carried between chunks.
	maxPending = 64
)

// DEC private modes followed by ModeTracker. Mode 25 (cursor visible) is on
// by default; every other mode is off by default.
var trackedModes = []int{
	1,    // application cursor keys
	25,   // cursor visible
	47,   // alternate screen (legacy)
	1047, // alternate screen
	1049, // alternate screen with saved cursor
	1000, // mouse: button events
	1002, // mouse: button and drag events
	1003, // mouse: all motion
	1004, // focus in/out events
	1005, // mouse: UTF-8 encoding
	1006, // mouse: SGR encoding
	1015, // mouse: urxvt encoding
	2004, // bracketed paste
}

var altScreenModes = []int{1049, 1047, 47}

// ModeTracker follows the terminal modes a program enables by scanning its
// output. The zero value is not usable; use NewModeTracker.
type ModeTracker struct {
	set     map[int]bool // tracked modes that differ from their default
	keypad  bool         // application keypad (DECKPAM)
	kitty   []int        // kitty keyboard protocol flag stack
	pending []byte       // incomplete escape sequence from the previous chunk
}

// NewModeTracker returns a tracker for a terminal in its default state.
func NewModeTracker() *ModeTracker {
	return &ModeTracker{set: map[int]bool{}}
}

// Clone returns an independent copy of t.
func (t *ModeTracker) Clone() *ModeTracker {
	c := &ModeTracker{set: map[int]bool{}, keypad: t.keypad, kitty: slices.Clone(t.kitty), pending: slices.Clone(t.pending)}
	for k, v := range t.set {
		c.set[k] = v
	}
	return c
}

// Feed scans program output. Escape sequences may be split across calls.
func (t *ModeTracker) Feed(p []byte) {
	if len(t.pending) > 0 {
		p = append(t.pending, p...)
		t.pending = nil
	}
	for {
		i := bytes.IndexByte(p, esc)
		if i < 0 {
			return
		}
		p = p[i:]
		n, complete := t.sequence(p)
		if !complete {
			if len(p) <= maxPending {
				t.pending = slices.Clone(p)
			}
			return
		}
		p = p[n:]
	}
}

// sequence handles the escape sequence at the start of p (p[0] == ESC) and
// returns its length, or complete=false if p ends before the sequence does.
func (t *ModeTracker) sequence(p []byte) (n int, complete bool) {
	if len(p) < 2 {
		return 0, false
	}
	switch p[1] {
	case '[':
		params, final, n, ok := parseCSI(p)
		if !ok {
			return 0, false
		}
		t.csi(params, final)
		return n, true
	case '=':
		t.keypad = true
	case '>':
		t.keypad = false
	case 'c': // full reset
		*t = *NewModeTracker()
	}
	return 2, true
}

// parseCSI parses "ESC [ params final" at the start of p.
func parseCSI(p []byte) (params string, final byte, n int, ok bool) {
	for i := 2; i < len(p); i++ {
		switch c := p[i]; {
		case c >= 0x40 && c <= 0x7e:
			return string(p[2:i]), c, i + 1, true
		case c < 0x20 || c > 0x7e:
			// Not a well-formed CSI; skip the introducer.
			return "", 0, 2, true
		}
	}
	return "", 0, 0, false
}

func (t *ModeTracker) csi(params string, final byte) {
	switch {
	case strings.HasPrefix(params, "?") && (final == 'h' || final == 'l'):
		for _, f := range strings.Split(params[1:], ";") {
			if mode, err := strconv.Atoi(f); err == nil && slices.Contains(trackedModes, mode) {
				on := final == 'h'
				if mode == 25 {
					on = !on // tracked as "hidden", the non-default state
				}
				t.set[mode] = on
			}
		}
	case final == 'u' && strings.HasPrefix(params, ">"):
		flags, _ := strconv.Atoi(params[1:])
		t.kitty = append(t.kitty, flags)
	case final == 'u' && strings.HasPrefix(params, "<"):
		n := 1
		if params != "<" {
			n, _ = strconv.Atoi(params[1:])
		}
		t.kitty = t.kitty[:max(len(t.kitty)-n, 0)]
	case final == 'u' && strings.HasPrefix(params, "="):
		flagStr, _, _ := strings.Cut(params[1:], ";")
		flags, _ := strconv.Atoi(flagStr)
		if len(t.kitty) == 0 {
			t.kitty = append(t.kitty, flags)
		} else {
			t.kitty[len(t.kitty)-1] = flags
		}
	}
}

// CursorKeys reports whether the program asked for application cursor keys,
// which change how arrow keys are sent.
func (t *ModeTracker) CursorKeys() bool { return t.set[1] }

// BracketedPaste reports whether the program asked for pasted text to be
// marked.
func (t *ModeTracker) BracketedPaste() bool { return t.set[2004] }

// MouseTracking reports whether the program asked for mouse events (button,
// drag, or all motion).
func (t *ModeTracker) MouseTracking() bool { return t.set[1000] || t.set[1002] || t.set[1003] }

// MouseDrag reports whether the program asked for motion events while a
// button is held (button-event or any-event tracking).
func (t *ModeTracker) MouseDrag() bool { return t.set[1002] || t.set[1003] }

// MouseSGR reports whether the program asked for mouse events in the SGR
// encoding, rather than the original one limited to 223 columns and rows.
func (t *ModeTracker) MouseSGR() bool { return t.set[1006] }

// KittyFlags returns the kitty keyboard protocol flags in effect, 0 if the
// program did not enable the protocol.
func (t *ModeTracker) KittyFlags() int {
	if len(t.kitty) == 0 {
		return 0
	}
	return t.kitty[len(t.kitty)-1]
}

// AltScreen reports whether the program is using the alternate screen.
func (t *ModeTracker) AltScreen() bool {
	return t.altMode() != 0
}

func (t *ModeTracker) altMode() int {
	for _, m := range altScreenModes {
		if t.set[m] {
			return m
		}
	}
	return 0
}

// RestoreSequence returns escape sequences that put a terminal in the
// default state into the tracked state. The alternate screen comes first so
// later modes apply to it.
func (t *ModeTracker) RestoreSequence() []byte {
	var b bytes.Buffer
	if m := t.altMode(); m != 0 {
		fmt.Fprintf(&b, "\x1b[?%dh", m)
	}
	for _, m := range trackedModes {
		if !t.set[m] || slices.Contains(altScreenModes, m) {
			continue
		}
		if m == 25 {
			b.WriteString("\x1b[?25l")
		} else {
			fmt.Fprintf(&b, "\x1b[?%dh", m)
		}
	}
	if t.keypad {
		b.WriteString("\x1b=")
	}
	for _, flags := range t.kitty {
		fmt.Fprintf(&b, "\x1b[>%du", flags)
	}
	return b.Bytes()
}

// ResetSequence returns escape sequences that return a terminal in the
// tracked state to the default state, so the program's modes do not leak
// into whatever uses the terminal next.
func (t *ModeTracker) ResetSequence() []byte {
	var b bytes.Buffer
	if n := len(t.kitty); n > 0 {
		fmt.Fprintf(&b, "\x1b[<%du", n)
	}
	for _, m := range slices.Backward(trackedModes) {
		if !t.set[m] || slices.Contains(altScreenModes, m) {
			continue
		}
		if m == 25 {
			b.WriteString("\x1b[?25h")
		} else {
			fmt.Fprintf(&b, "\x1b[?%dl", m)
		}
	}
	if t.keypad {
		b.WriteString("\x1b>")
	}
	b.WriteString("\x1b[0m")
	if m := t.altMode(); m != 0 {
		fmt.Fprintf(&b, "\x1b[?%dl", m)
	}
	return b.Bytes()
}
