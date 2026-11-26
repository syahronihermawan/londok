package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/helloEmsah/devdock/internal/domain"
)

// The main pane shows a running interactive process (a shell, an agent) as
// its terminal screen, kept by the supervisor's emulator, instead of its
// line log: full-screen programs redraw in place and rarely end a line.
// Scrolling up or filtering switches to the line log; end returns. After
// the process ends, its last screen stays, while the supervisor keeps the run.

// screenPoll is how often the shown screen is refreshed. The emulator
// publishes no events, and Bubble Tea only redraws what changed.
const screenPoll = 100 * time.Millisecond

type screenTickMsg struct{}

// cursorStyle draws the program's cursor while typing into it.
var cursorStyle = lipgloss.NewStyle().Reverse(true)

func screenTick() tea.Cmd {
	return tea.Tick(screenPoll, func(time.Time) tea.Msg { return screenTickMsg{} })
}

// screenProcess returns the process whose screen the main pane shows, if
// it shows one.
func (m *model) screenProcess() (domain.ProcessStatus, bool) {
	if m.typing == "" && (m.showInfo || m.logScroll > 0 || m.out.filter != "") || m.attachedNow {
		return domain.ProcessStatus{}, false
	}
	_, def, st, started := m.selectedProcess()
	// A run that never launched has no screen; one that ended keeps its
	// last screen, which says more than its line log.
	if !started || def.Mode != domain.ModeInteractive || st.PID == 0 || st.Attached {
		return domain.ProcessStatus{}, false
	}
	return st, true
}

// screenSize is the size of the main pane's inside: the terminal size of a
// process shown there. Processes started from the TUI start with it.
func (m *model) screenSize() domain.TerminalSize {
	g := m.geometry()
	size := domain.TerminalSize{Cols: g.mainW - 2, Rows: g.bodyH - 2}
	if !size.Valid() {
		return domain.DefaultTerminalSize
	}
	return size
}

// refreshScreen fits the shown process's terminal to the main pane and
// reads its screen. Resizing to the current size does nothing, so this can
// run on every tick; a program redraws after a resize, and the next tick
// shows it.
func (m *model) refreshScreen() {
	st, ok := m.screenProcess()
	if m.typing != "" && (!ok || st.ID != m.typing || st.State != domain.StateRunning) {
		m.stopTyping() // the process ended or is no longer shown
	}
	if !ok {
		m.screen, m.screenID = nil, ""
		return
	}
	if st.State == domain.StateRunning {
		_ = m.svc.ResizeTerminal(st.ID, m.screenSize())
	}
	scr, err := m.svc.Screen(st.ID, m.screenScroll)
	if err != nil {
		m.screen, m.screenID = nil, ""
		return
	}
	m.screen, m.screenID, m.screenScroll = &scr, st.ID, scr.Scroll
}

// scrollbackTop scrolls as far back as the scrollback goes.
const scrollbackTop = 1 << 30

// scrollScreen scrolls the shown screen n lines back into its scrollback
// (forward if n is negative), as a terminal scrolls a shell. It reports
// false when the shown process has no scrollback: none is shown, or the
// program uses the alternate screen (full-screen programs scroll their own
// view, by the wheel when they ask for it).
func (m *model) scrollScreen(n int) bool {
	if _, ok := m.screenProcess(); !ok || m.screen == nil || m.screen.AltScreen {
		return false
	}
	m.screenScroll = clamp(m.screenScroll+n, 0, m.screen.ScrollbackLen)
	m.refreshScreen()
	return true
}

// screenLines renders the screen of the shown process for the main pane,
// or reports that there is none. While typing, the program's cursor is
// drawn.
func (m *model) screenLines(id domain.ProcessID, width, height int) ([]string, bool) {
	if m.screen == nil || m.screenID != id {
		return nil, false
	}
	scr := m.screen
	rows := scr.Rows[:min(len(scr.Rows), height)]
	lines := make([]string, len(rows))
	for i, r := range rows {
		line := ansi.Truncate(sanitize(r), width, "")
		if m.typing == id && scr.CursorVisible && i == scr.CursorY && scr.CursorX < width {
			line = withCursor(line, scr.CursorX)
		}
		lines[i] = line
	}
	return lines, true
}

// withCursor shows a cursor at cell x of a rendered line.
func withCursor(line string, x int) string {
	cell := ansi.Strip(ansi.Cut(line, x, x+1))
	if cell == "" {
		cell = " "
	}
	left := ansi.Truncate(line, x, "")
	if w := ansi.StringWidth(left); w < x {
		left += strings.Repeat(" ", x-w)
	}
	return left + "\x1b[0m" + cursorStyle.Render(cell) + ansi.TruncateLeft(line, x+ansi.StringWidth(cell), "")
}
