package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/syahronihermawan/londok/internal/app"
)

func TestEncodeKey(t *testing.T) {
	appKeys := app.TerminalInputModes{CursorKeys: true}
	kitty := app.TerminalInputModes{KittyFlags: 1}
	for _, c := range []struct {
		name  string
		key   tea.Key
		modes app.TerminalInputModes
		want  string
	}{
		{"letter", tea.Key{Code: 'a', Text: "a"}, app.TerminalInputModes{}, "a"},
		{"shifted letter", tea.Key{Code: 'a', Text: "A", Mod: tea.ModShift}, app.TerminalInputModes{}, "A"},
		{"unicode", tea.Key{Code: 'é', Text: "é"}, app.TerminalInputModes{}, "é"},
		{"colon", tea.Key{Code: ':', Text: ":"}, app.TerminalInputModes{}, ":"},
		{"space", tea.Key{Code: tea.KeySpace, Text: " "}, app.TerminalInputModes{}, " "},
		{"enter", tea.Key{Code: tea.KeyEnter}, app.TerminalInputModes{}, "\r"},
		{"shift+enter", tea.Key{Code: tea.KeyEnter, Mod: tea.ModShift}, app.TerminalInputModes{}, "\x1b\r"},
		{"alt+enter", tea.Key{Code: tea.KeyEnter, Mod: tea.ModAlt}, app.TerminalInputModes{}, "\x1b\r"},
		{"tab", tea.Key{Code: tea.KeyTab}, app.TerminalInputModes{}, "\t"},
		{"shift+tab", tea.Key{Code: tea.KeyTab, Mod: tea.ModShift}, app.TerminalInputModes{}, "\x1b[Z"},
		{"backspace", tea.Key{Code: tea.KeyBackspace}, app.TerminalInputModes{}, "\x7f"},
		{"ctrl+backspace", tea.Key{Code: tea.KeyBackspace, Mod: tea.ModCtrl}, app.TerminalInputModes{}, "\x08"},
		{"esc", tea.Key{Code: tea.KeyEscape}, app.TerminalInputModes{}, "\x1b"},
		{"ctrl+c", tea.Key{Code: 'c', Mod: tea.ModCtrl}, app.TerminalInputModes{}, "\x03"},
		{"ctrl+space", tea.Key{Code: tea.KeySpace, Mod: tea.ModCtrl}, app.TerminalInputModes{}, "\x00"},
		{"ctrl+\\", tea.Key{Code: '\\', Mod: tea.ModCtrl}, app.TerminalInputModes{}, "\x1c"},
		{"alt+b", tea.Key{Code: 'b', Mod: tea.ModAlt}, app.TerminalInputModes{}, "\x1bb"},
		{"alt+ctrl+a", tea.Key{Code: 'a', Mod: tea.ModAlt | tea.ModCtrl}, app.TerminalInputModes{}, "\x1b\x01"},
		{"up", tea.Key{Code: tea.KeyUp}, app.TerminalInputModes{}, "\x1b[A"},
		{"up, application keys", tea.Key{Code: tea.KeyUp}, appKeys, "\x1bOA"},
		{"ctrl+left", tea.Key{Code: tea.KeyLeft, Mod: tea.ModCtrl}, appKeys, "\x1b[1;5D"},
		{"home", tea.Key{Code: tea.KeyHome}, app.TerminalInputModes{}, "\x1b[H"},
		{"shift+end", tea.Key{Code: tea.KeyEnd, Mod: tea.ModShift}, app.TerminalInputModes{}, "\x1b[1;2F"},
		{"pgup", tea.Key{Code: tea.KeyPgUp}, app.TerminalInputModes{}, "\x1b[5~"},
		{"delete", tea.Key{Code: tea.KeyDelete}, app.TerminalInputModes{}, "\x1b[3~"},
		{"alt+delete", tea.Key{Code: tea.KeyDelete, Mod: tea.ModAlt}, app.TerminalInputModes{}, "\x1b[3;3~"},
		{"f1", tea.Key{Code: tea.KeyF1}, app.TerminalInputModes{}, "\x1bOP"},
		{"shift+f1", tea.Key{Code: tea.KeyF1, Mod: tea.ModShift}, app.TerminalInputModes{}, "\x1b[1;2P"},
		{"f5", tea.Key{Code: tea.KeyF5}, app.TerminalInputModes{}, "\x1b[15~"},
		{"f12", tea.Key{Code: tea.KeyF12}, app.TerminalInputModes{}, "\x1b[24~"},
		{"caps lock ignored", tea.Key{Code: tea.KeyUp, Mod: tea.ModCapsLock}, app.TerminalInputModes{}, "\x1b[A"},
		{"kitty esc", tea.Key{Code: tea.KeyEscape}, kitty, "\x1b[27u"},
		{"kitty ctrl+c", tea.Key{Code: 'c', Mod: tea.ModCtrl}, kitty, "\x1b[99;5u"},
		{"kitty shift+enter", tea.Key{Code: tea.KeyEnter, Mod: tea.ModShift}, kitty, "\x1b[13;2u"},
		{"kitty enter", tea.Key{Code: tea.KeyEnter}, kitty, "\r"},
		{"kitty letter", tea.Key{Code: 'a', Text: "a"}, kitty, "a"},
		{"kitty up", tea.Key{Code: tea.KeyUp}, kitty, "\x1b[A"},
	} {
		if got := string(encodeKey(c.key, c.modes)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := encodeKey(tea.Key{Code: tea.KeyF20}, app.TerminalInputModes{}); got != nil {
		t.Errorf("unsupported key encoded as %q", got)
	}
}

func TestEncodePaste(t *testing.T) {
	if got := string(encodePaste("a\nb\r\nc", app.TerminalInputModes{})); got != "a\rb\rc" {
		t.Errorf("plain paste = %q", got)
	}
	got := string(encodePaste("x\x1b[201~y", app.TerminalInputModes{BracketedPaste: true}))
	if got != "\x1b[200~xy\x1b[201~" {
		t.Errorf("bracketed paste = %q", got)
	}
}

func TestEncodeWheel(t *testing.T) {
	sgr := app.TerminalInputModes{Mouse: true, MouseSGR: true}
	legacy := app.TerminalInputModes{Mouse: true}
	for _, c := range []struct {
		name  string
		up    bool
		x, y  int
		modes app.TerminalInputModes
		want  string
	}{
		{"sgr up", true, 0, 0, sgr, "\x1b[<64;1;1M"},
		{"sgr down", false, 9, 4, sgr, "\x1b[<65;10;5M"},
		{"sgr far", true, 300, 2, sgr, "\x1b[<64;301;3M"},
		{"legacy up", true, 0, 0, legacy, "\x1b[M\x60!!"},
		{"legacy down", false, 9, 4, legacy, "\x1b[Ma*%"},
		{"legacy too far", true, 223, 0, legacy, ""},
		{"no mouse", true, 0, 0, app.TerminalInputModes{MouseSGR: true}, ""},
		{"outside", true, -1, 0, sgr, ""},
	} {
		if got := string(encodeWheel(c.up, c.x, c.y, c.modes)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestEncodeMouse(t *testing.T) {
	sgr := app.TerminalInputModes{Mouse: true, MouseSGR: true}
	drag := app.TerminalInputModes{Mouse: true, MouseSGR: true, MouseDrag: true}
	legacy := app.TerminalInputModes{Mouse: true, MouseDrag: true}
	for _, c := range []struct {
		name  string
		ev    mouseEvent
		modes app.TerminalInputModes
		want  string
	}{
		{"sgr press", mouseEvent{button: mouseLeft}, sgr, "\x1b[<0;1;1M"},
		{"sgr release keeps the button", mouseEvent{button: mouseRight, release: true, x: 2, y: 1}, sgr, "\x1b[<2;3;2m"},
		{"motion not asked for", mouseEvent{button: mouseLeft, motion: true}, sgr, ""},
		{"sgr drag", mouseEvent{button: mouseLeft, motion: true, x: 9, y: 4}, drag, "\x1b[<32;10;5M"},
		{"modifiers", mouseEvent{button: mouseMiddle, mod: tea.ModCtrl | tea.ModShift}, sgr, "\x1b[<21;1;1M"},
		{"legacy press", mouseEvent{button: mouseLeft, x: 1, y: 1}, legacy, "\x1b[M \"\""},
		{"legacy release is button 3", mouseEvent{button: mouseLeft, release: true}, legacy, "\x1b[M#!!"},
		{"legacy drag", mouseEvent{button: mouseLeft, motion: true}, legacy, "\x1b[M@!!"},
		{"legacy too far", mouseEvent{button: mouseLeft, x: 223}, legacy, ""},
		{"no mouse", mouseEvent{button: mouseLeft}, app.TerminalInputModes{MouseSGR: true}, ""},
	} {
		if got := string(encodeMouse(c.ev, c.modes)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
