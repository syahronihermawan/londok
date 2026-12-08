package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

var keyCtrlBracket = tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl}

// typingModel shows a running shell and types into it.
func typingModel(t *testing.T) (*model, *fakeService, domain.ProcessID) {
	t.Helper()
	shell := running("app", "dev", "shell", 2, domain.ModeInteractive)
	svc := &fakeService{
		statuses: []domain.ProcessStatus{shell},
		screens:  map[domain.ProcessID][]string{shell.ID: {"$ ls", "$ "}},
		screen:   app.TerminalScreen{CursorX: 2, CursorY: 1, CursorVisible: true, Input: app.TerminalInputModes{BracketedPaste: true}},
	}
	m := newTestModel(t, svc)
	press(m, keyTab, keyDown)
	if press(m, keyEnter); m.typing != shell.ID {
		t.Fatalf("enter did not start typing: typing=%q message=%q", m.typing, m.message)
	}
	return m, svc, shell.ID
}

func (f *fakeService) writes() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.written, "; ")
}

func TestTypingSendsEveryKey(t *testing.T) {
	m, svc, id := typingModel(t)
	view := m.render()
	if !strings.Contains(ansi.Strip(view), "TYPING · shell") || !strings.Contains(ansi.Strip(view), "TYPING into shell") {
		t.Errorf("typing mode is not shown:\n%s", ansi.Strip(view))
	}
	if !strings.Contains(view, "\x1b[7m") {
		t.Error("the program's cursor is not drawn")
	}

	// Keys Londok would use go to the program instead.
	cmd := press(m, char('q'), char('1'), char(':'), tea.KeyPressMsg{Code: tea.KeyEscape}, keyCtrlC)
	if m.quit != quitNone || m.focus != paneProcesses || m.typing != id {
		t.Errorf("a key reached Londok: quit=%d focus=%d typing=%q", m.quit, m.focus, m.typing)
	}
	if cmd == nil {
		t.Error("typing should schedule a quick refresh")
	}
	m.Update(tea.PasteMsg{Content: "two\nlines"})
	want := `app/dev/shell#2 "q"; app/dev/shell#2 "1"; app/dev/shell#2 ":"; app/dev/shell#2 "\x1b"; app/dev/shell#2 "\x03"; app/dev/shell#2 "\x1b[200~two\rlines\x1b[201~"`
	if got := svc.writes(); got != want {
		t.Errorf("written = %s\nwant      %s", got, want)
	}
}

func TestTypingCtrlBracket(t *testing.T) {
	// A single press leaves once no second press follows.
	m, svc, _ := typingModel(t)
	cmd := press(m, keyCtrlBracket)
	if cmd == nil || m.typing == "" || !m.typeArmed {
		t.Fatal("Ctrl-] should wait for a second press")
	}
	m.Update(cmd())
	if m.typing != "" {
		t.Error("still typing after a single Ctrl-]")
	}
	if svc.writes() != "" {
		t.Errorf("written = %s", svc.writes())
	}

	// Pressed twice, the program gets it; a stale timer changes nothing.
	m, svc, _ = typingModel(t)
	first := press(m, keyCtrlBracket)
	press(m, keyCtrlBracket)
	m.Update(first())
	if m.typing == "" || svc.writes() != `app/dev/shell#2 "\x1d"` {
		t.Errorf("typing=%q written=%s; want still typing and Ctrl-] sent", m.typing, svc.writes())
	}

	// Ctrl-] then a key: leave, and the key does what it does in Londok.
	m, svc, _ = typingModel(t)
	press(m, keyCtrlBracket, char('3'))
	if m.typing != "" || m.focus != paneAgents || svc.writes() != "" {
		t.Errorf("typing=%q focus=%d written=%s; want the Agents pane", m.typing, m.focus, svc.writes())
	}
}

func TestTypingEnds(t *testing.T) {
	// The process ends.
	m, svc, _ := typingModel(t)
	svc.statuses[0].State = domain.StateExited
	m.refreshStatuses()
	m.Update(screenTickMsg{})
	if m.typing != "" {
		t.Error("still typing into an ended process")
	}

	// The program does not read its input.
	m, svc, _ = typingModel(t)
	svc.writeErr = errors.New("write app/dev/shell#2: the program is not reading its input")
	press(m, char('x'))
	if m.typing != "" || !m.messageIsErr || !strings.Contains(m.message, "not reading") {
		t.Errorf("typing=%q message=%q", m.typing, m.message)
	}

	// A click outside the main pane leaves and acts; one inside does not.
	m, _, id := typingModel(t)
	g := m.geometry()
	m.Update(tea.MouseClickMsg{X: g.leftW + 5, Y: 5, Button: tea.MouseLeft})
	if m.typing != id {
		t.Error("a click in the main pane left typing")
	}
	m.Update(tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	if m.typing != "" {
		t.Errorf("typing=%q after a click on the header", m.typing)
	}
	// Clicking the screen of a running interactive process types into it.
	m.Update(tea.MouseClickMsg{X: g.leftW + 5, Y: 5, Button: tea.MouseLeft})
	if m.typing != id {
		t.Errorf("typing=%q after a click on the shell's screen", m.typing)
	}
}

// Enter on a managed process still starts it, and on a running managed one
// does not type.
func TestTypingOnlyIntoInteractive(t *testing.T) {
	svc := &fakeService{statuses: []domain.ProcessStatus{running("app", "dev", "web", 1, domain.ModeManaged)}}
	m := newTestModel(t, svc)
	press(m, keyTab, keyEnter)
	if m.typing != "" {
		t.Errorf("typing into a managed process")
	}
	m.cell().out.filter = "x"
	m.Update(tea.MouseClickMsg{X: m.geometry().leftW + 5, Y: 5, Button: tea.MouseLeft})
	if m.typing != "" || m.cell().out.filter != "x" {
		t.Errorf("a click on a managed process's output: typing=%q filter=%q", m.typing, m.cell().out.filter)
	}
}

// The wheel goes to a program that asked for mouse events, typing or not,
// at the cell under the pointer; otherwise it scrolls Londok's output.
func TestWheelToScreen(t *testing.T) {
	m, svc, id := typingModel(t)
	svc.screen.Input.Mouse, svc.screen.Input.MouseSGR = true, true
	m.refreshScreen()
	g := m.geometry()
	wheel := func(x, y int, b tea.MouseButton) { m.Update(tea.MouseWheelMsg{X: x, Y: y, Button: b}) }

	wheel(g.leftW+1+4, 2+3, tea.MouseWheelUp) // cell 4,3, typing
	m.stopTyping()
	wheel(g.leftW+1, 2, tea.MouseWheelDown) // cell 0,0, viewing
	want := `app/dev/shell#2 "\x1b[<64;5;4M"; app/dev/shell#2 "\x1b[<65;1;1M"`
	if got := svc.writes(); got != want {
		t.Errorf("written = %s\nwant      %s", got, want)
	}
	if m.cell().logScroll != 0 || m.cell().screenID != id {
		t.Errorf("the wheel scrolled Londok's output: logScroll=%d", m.cell().logScroll)
	}

	// Over the left panes, the wheel moves through the list as before.
	wheel(3, 12, tea.MouseWheelDown)
	if got := svc.writes(); got != want {
		t.Errorf("a wheel outside the screen was sent: %s", got)
	}

	// A program that did not ask for mouse events gets nothing.
	svc.screen.Input.Mouse = false
	m.refreshScreen()
	n := len(svc.written)
	wheel(g.leftW+5, 5, tea.MouseWheelUp)
	if len(svc.written) != n {
		t.Errorf("sent a wheel the program did not ask for: %s", svc.writes())
	}
}

// A click on a program that asked for mouse events reaches it, and types
// into it; the release and drags follow it, held inside the cell.
func TestClickToScreen(t *testing.T) {
	m, svc, id := typingModel(t)
	m.stopTyping()
	svc.screen.Input.Mouse, svc.screen.Input.MouseSGR, svc.screen.Input.MouseDrag = true, true, true
	m.refreshScreen()
	g, r := m.geometry(), m.inside(m.focusedRect())
	click := func(x, y int) { m.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}) }
	release := func(x, y int) { m.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft}) }
	move := func(x, y int) { m.Update(tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft}) }

	click(r.x+4, r.y+3)
	move(r.x+6, r.y+3)
	move(r.x+r.w+5, r.y+3) // past the cell's right edge
	release(r.x+6, r.y+3)
	release(r.x+6, r.y+3) // no press to follow
	want := fmt.Sprintf(`%[1]s "\x1b[<0;5;4M"; %[1]s "\x1b[<32;7;4M"; %[1]s "\x1b[<32;%[2]d;4M"; %[1]s "\x1b[<0;7;4m"`, id, r.w)
	if got := svc.writes(); got != want || m.typing != id {
		t.Errorf("typing %q, written = %s\nwant      %s", m.typing, got, want)
	}

	// The cell's top border is the TUI's: its tabs.
	n := len(svc.written)
	click(g.leftW+10, r.y-1)
	// So is a screen scrolled back: its cells are not the program's.
	m.cell().screenScroll = 3
	click(r.x+4, r.y+3)
	m.cell().screenScroll = 0
	// And a program that did not ask for mouse events gets nothing, but is
	// typed into as before.
	svc.screen.Input.Mouse = false
	m.refreshScreen()
	m.stopTyping()
	click(r.x+4, r.y+3)
	if len(svc.written) != n || m.typing != id {
		t.Errorf("typing %q, sent %s", m.typing, svc.writes())
	}

	// Zoomed, the screen starts at the top left corner.
	svc.screen.Input.Mouse = true
	m.stopTyping()
	press(m, char('z'))
	m.refreshScreen()
	click(4, 3)
	release(4, 3)
	if got := strings.Join(svc.written[n:], "; "); got != fmt.Sprintf(`%[1]s "\x1b[<0;5;4M"; %[1]s "\x1b[<0;5;4m"`, id) {
		t.Errorf("zoomed: %s", got)
	}
}

// A click on another cell only focuses it.
func TestClickOtherCellOnlyFocuses(t *testing.T) {
	m, svc, _ := typingModel(t)
	m.stopTyping()
	svc.screen.Input.Mouse, svc.screen.Input.MouseSGR = true, true
	m.refreshScreen()
	m.cycleLayout() // side by side: the shell, and an empty cell
	rects := m.cellRects()
	other := rects[1-m.bench().focus]
	before := m.bench().focus
	m.Update(tea.MouseClickMsg{X: other.x + 3, Y: other.y + 3, Button: tea.MouseLeft})
	if m.bench().focus == before || len(svc.written) != 0 {
		t.Errorf("focus %d (was %d), written %s", m.bench().focus, before, svc.writes())
	}
}
