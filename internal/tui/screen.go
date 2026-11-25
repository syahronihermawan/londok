package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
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

func screenTick() tea.Cmd {
	return tea.Tick(screenPoll, func(time.Time) tea.Msg { return screenTickMsg{} })
}

// screenProcess returns the process whose screen the main pane shows, if
// it shows one.
func (m *model) screenProcess() (domain.ProcessStatus, bool) {
	if m.showInfo || m.logScroll > 0 || m.out.filter != "" || m.attachedNow {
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
	if !ok {
		m.screen, m.screenID = nil, ""
		return
	}
	if st.State == domain.StateRunning {
		_ = m.svc.ResizeTerminal(st.ID, m.screenSize())
	}
	rows, err := m.svc.Screen(st.ID)
	if err != nil {
		m.screen, m.screenID = nil, ""
		return
	}
	m.screen, m.screenID = rows, st.ID
}

// screenLines renders the screen of the shown process for the main pane,
// or reports that there is none.
func (m *model) screenLines(id domain.ProcessID, width, height int) ([]string, bool) {
	if m.screen == nil || m.screenID != id {
		return nil, false
	}
	rows := m.screen[:min(len(m.screen), height)]
	lines := make([]string, len(rows))
	for i, r := range rows {
		lines[i] = ansi.Truncate(sanitize(r), width, "")
	}
	return lines, true
}
