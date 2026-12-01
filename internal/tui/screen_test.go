package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// A running interactive process is shown as its terminal screen, fitted to
// the main pane; for a full-screen program (no scrollback), scrolling up or
// filtering shows its line log instead.
func TestScreenInMainPane(t *testing.T) {
	shell := running("app", "dev", "shell", 2, domain.ModeInteractive)
	svc := &fakeService{
		screen:   app.TerminalScreen{AltScreen: true},
		statuses: []domain.ProcessStatus{shell},
		logs:     map[domain.ProcessID][]domain.LogLine{shell.ID: repeatLog("log line", 60)},
		screens:  map[domain.ProcessID][]string{shell.ID: {"\x1b[1mprompt>\x1b[m drawn in place\x1b]8;;http://x\x07link\x1b]8;;\x07", "second row"}},
	}
	m := newTestModel(t, svc)
	press(m, keyTab, keyDown) // the shell

	view := ansi.Strip(m.render())
	if !strings.Contains(view, "prompt> drawn in placelink") || !strings.Contains(view, "second row") || strings.Contains(view, "log line") {
		t.Fatalf("main pane should show the screen:\n%s", view)
	}
	if !strings.Contains(view, "enter: type · a: attach") {
		t.Errorf("title should say how to attach:\n%s", view)
	}
	if want := string(shell.ID) + " 80x36"; !slices.Contains(svc.resized, want) {
		t.Errorf("resized = %q, want %q", svc.resized, want)
	}

	// Scrolling up shows the line log; end shows the screen again.
	press(m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	if view := ansi.Strip(m.render()); !strings.Contains(view, "log line") || strings.Contains(view, "second row") {
		t.Errorf("pgup should show the log:\n%s", view)
	}
	press(m, char('G'))
	m.Update(screenTickMsg{})
	if view := ansi.Strip(m.render()); !strings.Contains(view, "second row") {
		t.Errorf("end should show the screen again:\n%s", view)
	}

	// Zooming gives the cell the whole screen but the status line, without a
	// border; the next refresh fits the terminal to it.
	press(m, char('z'))
	m.Update(screenTickMsg{})
	if want := string(shell.ID) + " 120x39"; svc.resized[len(svc.resized)-1] != want {
		t.Errorf("after zoom resized = %q, want %q last", svc.resized, want)
	}

	// While attached, the session owns the terminal: no screen, no resize.
	n := len(svc.resized)
	m.attachedNow = true
	m.Update(screenTickMsg{})
	if len(svc.resized) != n || m.cell().screen != nil {
		t.Errorf("refreshed while attached: resized = %q", svc.resized[n:])
	}
}

// An interactive process that ended keeps its last screen, without being
// resized; one that never launched, and managed processes, show their log.
func TestScreenAfterExit(t *testing.T) {
	shell := running("app", "dev", "shell", 2, domain.ModeInteractive)
	shell.State = domain.StateExited
	web := running("app", "dev", "web", 1, domain.ModeManaged)
	svc := &fakeService{
		statuses: []domain.ProcessStatus{shell, web},
		logs:     map[domain.ProcessID][]domain.LogLine{shell.ID: repeatLog("shell said", 1), web.ID: repeatLog("web said", 1)},
		screens:  map[domain.ProcessID][]string{shell.ID: {"last screen"}},
	}
	m := newTestModel(t, svc)
	press(m, keyTab)
	if view := ansi.Strip(m.render()); !strings.Contains(view, "web said") {
		t.Errorf("a managed process should show its log:\n%s", view)
	}
	press(m, keyDown)
	if view := ansi.Strip(m.render()); !strings.Contains(view, "last screen") || strings.Contains(view, "shell said") {
		t.Errorf("an ended process should show its last screen:\n%s", view)
	}
	if len(svc.resized) != 0 {
		t.Errorf("resized = %q, want none", svc.resized)
	}

	// A run that failed to launch has no screen.
	svc.statuses[0].PID = 0
	m.refreshStatuses()
	m.loadLogs()
	if view := ansi.Strip(m.render()); !strings.Contains(view, "shell said") || strings.Contains(view, "last screen") {
		t.Errorf("a run that never launched should show its log:\n%s", view)
	}
}

func repeatLog(text string, n int) []domain.LogLine {
	lines := make([]domain.LogLine, n)
	for i := range lines {
		lines[i] = domain.LogLine{Text: text, Stream: domain.StreamStdout}
	}
	return lines
}

// A program on the main screen (a shell) scrolls back through its
// scrollback with pgup, home, and the wheel; end and typing return.
func TestScreenScrollback(t *testing.T) {
	shell := running("app", "dev", "shell", 2, domain.ModeInteractive)
	svc := &fakeService{
		screen:   app.TerminalScreen{ScrollbackLen: 100},
		statuses: []domain.ProcessStatus{shell},
		logs:     map[domain.ProcessID][]domain.LogLine{shell.ID: repeatLog("log line", 60)},
		screens:  map[domain.ProcessID][]string{shell.ID: {"$ make test"}},
	}
	m := newTestModel(t, svc)
	press(m, keyTab, keyDown)

	press(m, tea.KeyPressMsg{Code: tea.KeyPgUp})
	view := ansi.Strip(m.render())
	if m.cell().screenScroll != m.logHeight()-1 || !strings.Contains(view, "scrolled 35 lines · end: follow") || strings.Contains(view, "log line") {
		t.Errorf("pgup: screenScroll=%d\n%s", m.cell().screenScroll, view)
	}
	press(m, tea.KeyPressMsg{Code: tea.KeyHome})
	if m.cell().screenScroll != 100 {
		t.Errorf("home: screenScroll=%d, want the top (100)", m.cell().screenScroll)
	}
	g := m.geometry()
	m.Update(tea.MouseWheelMsg{X: g.leftW + 5, Y: 5, Button: tea.MouseWheelDown})
	if m.cell().screenScroll != 97 {
		t.Errorf("wheel down: screenScroll=%d, want 97", m.cell().screenScroll)
	}
	press(m, char('G'))
	if m.cell().screenScroll != 0 || strings.Contains(ansi.Strip(m.render()), "scrolled") {
		t.Errorf("end: screenScroll=%d", m.cell().screenScroll)
	}

	// While typing, the wheel scrolls back too, and a key returns.
	press(m, keyEnter)
	m.Update(tea.MouseWheelMsg{X: g.leftW + 5, Y: 5, Button: tea.MouseWheelUp})
	if m.cell().screenScroll != 3 {
		t.Errorf("wheel while typing: screenScroll=%d, want 3", m.cell().screenScroll)
	}
	press(m, char('x'))
	if m.cell().screenScroll != 0 {
		t.Errorf("typing did not return to the bottom: screenScroll=%d", m.cell().screenScroll)
	}
	// The line log is still a filter away.
	m.stopTyping()
	press(m, char('/'))
	for _, r := range "log" {
		press(m, char(r))
	}
	press(m, keyEnter)
	if view := ansi.Strip(m.render()); !strings.Contains(view, "log line") {
		t.Errorf("the filter should show the line log:\n%s", view)
	}
}
