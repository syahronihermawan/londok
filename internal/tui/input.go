package tui

import (
	"fmt"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/syahronihermawan/londok/internal/app"
)

// Typing into a process from the main pane: keys are encoded the way an
// xterm-compatible terminal sends them, following the modes the program set.
// Attach (internal/terminal) does not need this: there the user's own
// terminal encodes keys.

// cursorKeys are keys sent as "CSI <final>", or "SS3 <final>" in application
// cursor keys mode, and "CSI 1;<mod> <final>" with modifiers.
var cursorKeys = map[rune]byte{
	tea.KeyUp: 'A', tea.KeyDown: 'B', tea.KeyRight: 'C', tea.KeyLeft: 'D',
	tea.KeyHome: 'H', tea.KeyEnd: 'F',
}

// ss3Keys are F1-F4, sent as "SS3 <final>", or "CSI 1;<mod> <final>" with
// modifiers.
var ss3Keys = map[rune]byte{tea.KeyF1: 'P', tea.KeyF2: 'Q', tea.KeyF3: 'R', tea.KeyF4: 'S'}

// tildeKeys are sent as "CSI <n> ~", or "CSI <n>;<mod> ~" with modifiers.
var tildeKeys = map[rune]int{
	tea.KeyInsert: 2, tea.KeyDelete: 3, tea.KeyPgUp: 5, tea.KeyPgDown: 6,
	tea.KeyF5: 15, tea.KeyF6: 17, tea.KeyF7: 18, tea.KeyF8: 19,
	tea.KeyF9: 20, tea.KeyF10: 21, tea.KeyF11: 23, tea.KeyF12: 24,
}

// modParam is the xterm modifier parameter: 1 plus shift 1, alt 2, ctrl 4.
// It is 1 for no modifiers.
func modParam(mod tea.KeyMod) int {
	n := 1
	if mod.Contains(tea.ModShift) {
		n++
	}
	if mod.Contains(tea.ModAlt) {
		n += 2
	}
	if mod.Contains(tea.ModCtrl) {
		n += 4
	}
	return n
}

// encodeKey returns what a terminal sends for a key press, or nil for keys
// it cannot send.
func encodeKey(k tea.Key, modes app.TerminalInputModes) []byte {
	mod := k.Mod &^ (tea.ModCapsLock | tea.ModNumLock | tea.ModScrollLock)
	if final, ok := cursorKeys[k.Code]; ok {
		switch {
		case mod != 0:
			return fmt.Appendf(nil, "\x1b[1;%d%c", modParam(mod), final)
		case modes.CursorKeys:
			return []byte{0x1b, 'O', final}
		}
		return []byte{0x1b, '[', final}
	}
	if final, ok := ss3Keys[k.Code]; ok {
		if mod != 0 {
			return fmt.Appendf(nil, "\x1b[1;%d%c", modParam(mod), final)
		}
		return []byte{0x1b, 'O', final}
	}
	if n, ok := tildeKeys[k.Code]; ok {
		if mod != 0 {
			return fmt.Appendf(nil, "\x1b[%d;%d~", n, modParam(mod))
		}
		return fmt.Appendf(nil, "\x1b[%d~", n)
	}
	if modes.KittyFlags&1 != 0 {
		if b, ok := kittyKey(k.Code, mod); ok {
			return b
		}
	}

	alt := mod.Contains(tea.ModAlt)
	mod &^= tea.ModAlt
	var b []byte
	switch {
	case k.Code == tea.KeyEnter && mod == tea.ModShift:
		// A newline without submitting, as Claude Code and others read it.
		return []byte("\x1b\r")
	case k.Code == tea.KeyEnter:
		b = []byte{'\r'}
	case k.Code == tea.KeyTab && mod == tea.ModShift:
		b = []byte("\x1b[Z")
	case k.Code == tea.KeyTab:
		b = []byte{'\t'}
	case k.Code == tea.KeyBackspace && mod == tea.ModCtrl:
		b = []byte{0x08}
	case k.Code == tea.KeyBackspace:
		b = []byte{0x7f}
	case k.Code == tea.KeyEscape:
		b = []byte{0x1b}
	case mod.Contains(tea.ModCtrl):
		c, ok := ctrlByte(k.Code)
		if !ok {
			return nil
		}
		b = []byte{c}
	case k.Text != "":
		b = []byte(k.Text)
	case k.Code == tea.KeySpace:
		b = []byte{' '}
	case k.Code > 0 && k.Code < tea.KeyExtended && unicode.IsPrint(k.Code):
		r := k.Code
		if mod.Contains(tea.ModShift) {
			r = unicode.ToUpper(r)
		}
		b = []byte(string(r))
	default:
		return nil
	}
	if alt {
		return append([]byte{0x1b}, b...)
	}
	return b
}

// ctrlByte is the control character Ctrl sends with a key.
func ctrlByte(r rune) (byte, bool) {
	switch {
	case r >= 'a' && r <= 'z':
		return byte(r-'a') + 1, true
	case r == tea.KeySpace || r == '@' || r == '2':
		return 0, true
	case r >= '[' && r <= '_': // [ \ ] ^ _
		return byte(r-'[') + 0x1b, true
	case r == '?':
		return 0x7f, true
	}
	return 0, false
}

// kittyKey encodes the keys the kitty keyboard protocol's "disambiguate"
// flag changes: Escape, and keys with Ctrl or Alt, and Enter, Tab, and
// Backspace with any modifier, become "CSI <code>;<mod> u". Other flags
// are not supported; keys they would change are sent as without them.
func kittyKey(code rune, mod tea.KeyMod) ([]byte, bool) {
	special := code == tea.KeyEnter || code == tea.KeyTab || code == tea.KeyBackspace
	switch {
	case code == tea.KeyEscape:
	case special && mod != 0:
	case code < tea.KeyExtended && mod&(tea.ModCtrl|tea.ModAlt) != 0:
	default:
		return nil, false
	}
	if mod == 0 {
		return fmt.Appendf(nil, "\x1b[%du", code), true
	}
	return fmt.Appendf(nil, "\x1b[%d;%du", code, modParam(mod)), true
}

// encodePaste returns what a terminal sends for pasted text: line breaks
// as carriage returns and, if the program asked, the text marked as
// pasted. A marker inside the text could end the paste early and is
// removed.
func encodePaste(text string, modes app.TerminalInputModes) []byte {
	text = strings.ReplaceAll(text, "\r\n", "\r")
	text = strings.ReplaceAll(text, "\n", "\r")
	if !modes.BracketedPaste {
		return []byte(text)
	}
	text = strings.ReplaceAll(text, "\x1b[201~", "")
	return []byte("\x1b[200~" + text + "\x1b[201~")
}

// Mouse buttons as xterm reports them.
const (
	mouseLeft      = 0
	mouseMiddle    = 1
	mouseRight     = 2
	mouseWheelUp   = 64
	mouseWheelDown = 65
)

// mouseButton is the xterm code of a button, or false for one a terminal
// does not report.
func mouseButton(b tea.MouseButton) (int, bool) {
	switch b {
	case tea.MouseLeft:
		return mouseLeft, true
	case tea.MouseMiddle:
		return mouseMiddle, true
	case tea.MouseRight:
		return mouseRight, true
	}
	return 0, false
}

// mouseEvent is a mouse event to send to a program: a button pressed,
// released, or held while the mouse moves (motion), at cell x, y from 0.
type mouseEvent struct {
	button          int
	release, motion bool
	mod             tea.KeyMod
	x, y            int
}

// encodeMouse returns what a terminal sends to a program that asked for
// mouse events, or nil if the program did not ask or the cell cannot be
// encoded. Without SGR, a release does not say which button, and the
// original encoding only reaches 223 columns and rows.
func encodeMouse(ev mouseEvent, modes app.TerminalInputModes) []byte {
	if !modes.Mouse || ev.x < 0 || ev.y < 0 || (ev.motion && !modes.MouseDrag) {
		return nil
	}
	code := ev.button
	if ev.release && !modes.MouseSGR {
		code = 3
	}
	if ev.motion {
		code += 32
	}
	if ev.mod.Contains(tea.ModShift) {
		code += 4
	}
	if ev.mod.Contains(tea.ModAlt) {
		code += 8
	}
	if ev.mod.Contains(tea.ModCtrl) {
		code += 16
	}
	if modes.MouseSGR {
		final := 'M'
		if ev.release {
			final = 'm'
		}
		return fmt.Appendf(nil, "\x1b[<%d;%d;%d%c", code, ev.x+1, ev.y+1, final)
	}
	if ev.x+1+32 > 255 || ev.y+1+32 > 255 {
		return nil
	}
	return []byte{0x1b, '[', 'M', byte(32 + code), byte(32 + ev.x + 1), byte(32 + ev.y + 1)}
}

// encodeWheel is encodeMouse for the wheel turning over cell x, y.
func encodeWheel(up bool, x, y int, modes app.TerminalInputModes) []byte {
	button := mouseWheelDown
	if up {
		button = mouseWheelUp
	}
	return encodeMouse(mouseEvent{button: button, x: x, y: y}, modes)
}
