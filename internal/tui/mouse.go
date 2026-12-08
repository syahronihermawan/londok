package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/syahronihermawan/londok/internal/domain"
)

// Mouse support: clicks select rows, panes, and tabs; a second click on the
// same row soon after acts like enter; the wheel scrolls. Positions are
// worked out from the same geometry the view is drawn with.

// doubleClick is how soon a second click on a row counts as a double click.
const doubleClick = 400 * time.Millisecond

type lastClick struct {
	pane, index int
	at          time.Time
}

func (m *model) handleMouse(msg tea.Msg) tea.Cmd {
	if m.quit != quitNone || m.cform != nil || m.form != nil || m.confirm != nil || m.menu != nil || m.resume != nil || m.searching || m.prompting {
		return nil
	}
	if m.popup != nil {
		if w, ok := msg.(tea.MouseWheelMsg); ok {
			return m.handlePopupKey(map[bool]string{true: "down", false: "up"}[w.Button == tea.MouseWheelDown])
		}
		return nil
	}
	if cmd, ok := m.mouseToScreen(msg); ok {
		return cmd
	}
	if wheel, ok := msg.(tea.MouseWheelMsg); ok && m.view == viewWorkspaces {
		// The wheel acts on the cell under the pointer.
		if i, _, inCell := m.cellAt(wheel.X, wheel.Y); inCell && i != m.bench().focus {
			// The wheel moves the focus only to a cell that shows
			// something, and not while typing.
			if m.typing != "" || m.bench().cells[i].entry.Name == "" {
				return nil
			}
			m.focusCell(i)
		}
		if cmd, ok := m.wheelToScreen(wheel); ok {
			return cmd
		}
	}
	if m.typing != "" {
		// A click outside the cell typed into leaves typing and acts as
		// usual; inside it, nothing. A wheel the program did not ask for
		// scrolls its scrollback, if it has one.
		if wheel, ok := msg.(tea.MouseWheelMsg); ok {
			if m.inFocusedCell(wheel.X, wheel.Y) {
				m.scrollScreen(map[bool]int{true: 3, false: -3}[wheel.Button == tea.MouseWheelUp])
			}
			return nil
		}
		click, ok := msg.(tea.MouseClickMsg)
		if !ok || m.inFocusedCell(click.X, click.Y) {
			return nil
		}
		m.stopTyping()
	}
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		if msg.Button != tea.MouseLeft {
			return nil
		}
		if msg.Y == 0 && !(m.view == viewWorkspaces && m.zoom) {
			return m.clickHeader(msg.X)
		}
		switch m.view {
		case viewTasks:
			return m.clickList(msg.Y, 2, m.taskCursor, len(m.taskList), m.tasksListHeight(), func(i int) tea.Cmd {
				m.taskCursor = i
				return m.loadReview()
			}, func() tea.Cmd { return nil }, msg.X < m.tasksListWidth())
		case viewRun:
			top := 1 + m.inboxHeight() + 1
			return m.clickList(msg.Y, top, m.runCursor, len(m.runPlan.Items), m.runListHeight(), func(i int) tea.Cmd {
				m.runCursor = i
				return nil
			}, func() tea.Cmd { _, cmd := m.handleRunKey("enter"); return cmd }, true)
		}
		return m.clickWorkspaces(msg.X, msg.Y)
	case tea.MouseWheelMsg:
		delta := 1
		if msg.Button == tea.MouseWheelUp {
			delta = -1
		} else if msg.Button != tea.MouseWheelDown {
			return nil
		}
		key := map[int]string{1: "down", -1: "up"}[delta]
		switch m.view {
		case viewTasks:
			_, cmd := m.handleTaskKey(key)
			return cmd
		case viewRun:
			_, cmd := m.handleRunKey(key)
			return cmd
		}
		return m.wheelWorkspaces(msg.X, msg.Y, delta)
	}
	return nil
}

// clickHeader switches views by their tabs.
func (m *model) clickHeader(x int) tea.Cmd {
	pos := lipgloss.Width(logo()) + 1
	for i, name := range []string{"Workspaces", "Tasks", "Run"} {
		w := lipgloss.Width(" " + name + " ")
		if x >= pos && x < pos+w {
			if i == m.view {
				return nil
			}
			m.view = i
			switch i {
			case viewTasks:
				return m.loadTasks()
			case viewRun:
				return m.loadPlan()
			}
			return nil
		}
		pos += w
	}
	return nil
}

// clickList selects the clicked row of a list whose first row is at screen
// row top, and runs activate on a double click.
func (m *model) clickList(y, top, cursor, n, height int, sel func(int) tea.Cmd, activate func() tea.Cmd, inside bool) tea.Cmd {
	line := y - top
	if !inside || line < 0 || line >= height {
		return nil
	}
	i := windowStart(cursor, height) + line
	if i >= n {
		return nil
	}
	if m.isDoubleClick(-1-m.view, i) {
		return activate()
	}
	return sel(i)
}

func (m *model) isDoubleClick(pane, index int) bool {
	now := m.now()
	double := m.click.pane == pane && m.click.index == index && now.Sub(m.click.at) < doubleClick
	m.click = lastClick{pane: pane, index: index, at: now}
	if double {
		m.click = lastClick{} // a third click starts over
	}
	return double
}

// leftPaneAt returns the left pane at screen row y, and the line within
// its content (negative on its top border).
func (m *model) leftPaneAt(y int, g geometry) (int, int, bool) {
	top := 1
	for p, h := range g.heights {
		if h == 0 {
			continue
		}
		if y < top+h {
			return p, y - top - 1, true
		}
		top += h
	}
	return 0, 0, false
}

func (m *model) clickWorkspaces(x, y int) tea.Cmd {
	g := m.geometry()
	if area := m.mainArea(); y < area.y || y >= area.y+area.h {
		return nil
	}
	if i, r, ok := m.cellAt(x, y); ok {
		m.focusCell(i)
		if y == r.y && !m.zoom {
			m.clickMainTabs(x-r.x, r.w)
			return nil
		}
		// A click on a running interactive process's screen types into it.
		m.startTyping()
		return nil
	}
	p, line, ok := m.leftPaneAt(y, g)
	if !ok {
		return nil
	}
	m.setFocus(p)
	height := g.heights[p] - 2
	if line < 0 || line >= height {
		return nil
	}
	row, rowOK := m.selectedRow()
	switch p {
	case paneWorkspaces:
		_, sel, rows := m.projectLinesSel(g.leftW - 2)
		i := windowStart(sel, height) + line
		if i >= len(rows) || len(m.rows) == 0 {
			return nil
		}
		if r := rows[i]; r < 0 {
			// A project's heading folds the project.
			m.wsCursor = -1 - r
			m.collapse(true)
			return nil
		} else if m.isDoubleClick(p, r) && m.rows[r].collapsed {
			m.wsCursor = r
			m.collapse(false)
			return nil
		} else if r != m.wsCursor {
			m.wsCursor = r
			m.workspaceChanged()
		}
	case paneProcesses, paneAgents:
		if !rowOK {
			return nil
		}
		entries, cursor := row.processEntries(), &m.procCursor
		if p == paneAgents {
			entries, cursor = row.agentEntries(), &m.agentCursor
		}
		i := windowStart(*cursor, height) + line
		if i >= len(entries) {
			return nil
		}
		*cursor = i
		m.loadLogs()
		if m.isDoubleClick(p, i) {
			return m.activate()
		}
	case paneTasks:
		list := m.projectTasks()
		i := windowStart(m.taskPaneCursor, height) + line
		if i >= len(list) {
			return nil
		}
		m.taskPaneCursor = i
		if m.isDoubleClick(p, i) {
			return m.openSelectedTask()
		}
	}
	return nil
}

// mouseDown is a button pressed on a program's screen.
type mouseDown struct {
	id     domain.ProcessID
	button int
}

// mouseToScreen passes a click in the focused cell on to the program shown
// there, if it asked for mouse events, and types into it: Neovim moves its
// cursor, Claude Code jumps to the bottom. The release, and motion while
// the button is held (if the program asked for it), follow the press there,
// held inside the cell. A click on another cell only focuses it, and one on
// the cell's border, or while it shows something other than the live screen
// (scrollback, the log, a filter, Info), is the TUI's as before.
func (m *model) mouseToScreen(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case tea.MouseClickMsg:
		return m.pressOnScreen(msg.Mouse())
	case tea.MouseReleaseMsg:
		return m.followOnScreen(msg.Mouse(), true)
	case tea.MouseMotionMsg:
		return m.followOnScreen(msg.Mouse(), false)
	}
	return nil, false
}

func (m *model) pressOnScreen(ms tea.Mouse) (tea.Cmd, bool) {
	m.mouseDown = nil
	button, ok := mouseButton(ms.Button)
	if !ok || m.view != viewWorkspaces {
		return nil, false
	}
	i, r, inCell := m.cellAt(ms.X, ms.Y)
	b := m.bench()
	c := &b.cells[i]
	if !inCell || i != b.focus || (!m.zoom && ms.Y == r.y) ||
		c.showInfo || c.out.filter != "" || c.logScroll > 0 || c.screenScroll > 0 {
		return nil, false
	}
	st, ok := m.screenProcessOf(i)
	if !ok || st.State != domain.StateRunning || c.screen == nil || c.screenID != st.ID || !c.screen.Input.Mouse {
		return nil, false
	}
	x, y, ok := m.screenCell(ms.X, ms.Y)
	if !ok {
		return nil, false
	}
	if m.typing != st.ID && !m.startTyping() {
		return nil, false
	}
	data := encodeMouse(mouseEvent{button: button, mod: ms.Mod, x: x, y: y}, c.screen.Input)
	if data == nil || m.svc.WriteTerminal(st.ID, data) != nil {
		return nil, true
	}
	m.mouseDown = &mouseDown{id: st.ID, button: button}
	return tea.Tick(typedRefresh, func(time.Time) tea.Msg { return typeRefreshMsg{} }), true
}

// followOnScreen passes a release or a motion on to the program the press
// went to, at the nearest cell of its screen.
func (m *model) followOnScreen(ms tea.Mouse, release bool) (tea.Cmd, bool) {
	down := m.mouseDown
	if down == nil {
		return nil, true // nothing of the TUI's acts on these
	}
	if release {
		m.mouseDown = nil
	}
	c := m.cell()
	if c.screen == nil || c.screenID != down.id {
		m.mouseDown = nil
		return nil, true
	}
	r := m.inside(m.focusedRect())
	x, y := clamp(ms.X-r.x, 0, r.w-1), clamp(ms.Y-r.y, 0, r.h-1)
	data := encodeMouse(mouseEvent{button: down.button, release: release, motion: !release, mod: ms.Mod, x: x, y: y}, c.screen.Input)
	if data == nil || m.svc.WriteTerminal(down.id, data) != nil {
		return nil, true
	}
	return tea.Tick(typedRefresh, func(time.Time) tea.Msg { return typeRefreshMsg{} }), true
}

// wheelToScreen sends the wheel to the process whose screen is under the
// pointer, if it asked for mouse events, whether or not keys are typed
// into it: as in a terminal, the program scrolls its own view (Claude Code
// its conversation). A program that did not ask gets nothing, and the
// wheel scrolls Londok's output instead.
func (m *model) wheelToScreen(msg tea.MouseWheelMsg) (tea.Cmd, bool) {
	if m.view != viewWorkspaces || (msg.Button != tea.MouseWheelUp && msg.Button != tea.MouseWheelDown) {
		return nil, false
	}
	st, ok := m.screenProcess()
	if !ok || st.State != domain.StateRunning || m.cell().screen == nil || m.cell().screenID != st.ID {
		return nil, false
	}
	x, y, ok := m.screenCell(msg.X, msg.Y)
	if !ok {
		return nil, false
	}
	b := encodeWheel(msg.Button == tea.MouseWheelUp, x, y, m.cell().screen.Input)
	if b == nil || m.svc.WriteTerminal(st.ID, b) != nil {
		return nil, false
	}
	return tea.Tick(typedRefresh, func(time.Time) tea.Msg { return typeRefreshMsg{} }), true
}

// screenCell returns the terminal cell of the focused cell's screen at a
// screen position.
func (m *model) screenCell(x, y int) (int, int, bool) {
	r := m.inside(m.focusedRect())
	cx, cy := x-r.x, y-r.y
	if cx < 0 || cy < 0 || cx >= r.w || cy >= r.h {
		return 0, 0, false
	}
	return cx, cy, true
}

// inFocusedCell reports whether a screen position is inside the focused
// cell of the Workspaces view, below its top border if it has one.
func (m *model) inFocusedCell(x, y int) bool {
	r := m.focusedRect()
	return m.view == viewWorkspaces && r.contains(x, y) && (m.zoom || y > r.y)
}

// clickMainTabs switches between Output and Info when their tab, at the
// right of the main pane's top border, is clicked. x is relative to the
// main pane.
func (m *model) clickMainTabs(x, w int) {
	// The box draws " " + tabs + " ╮" at the end of its top border.
	info := lipgloss.Width(" Info ")
	output := lipgloss.Width(" Output ")
	end := w - 2
	switch {
	case x >= end-info && x < end:
		m.cell().showInfo = true
	case x >= end-info-output && x < end-info:
		m.cell().showInfo = false
	}
}

func (m *model) wheelWorkspaces(x, y int, delta int) tea.Cmd {
	g := m.geometry()
	if m.zoom || x >= g.leftW {
		if !m.scrollScreen(-3 * delta) {
			m.scrollLogs(-3 * delta)
		}
		return nil
	}
	p, _, ok := m.leftPaneAt(y, g)
	if !ok {
		return nil
	}
	m.setFocus(p)
	m.move(delta)
	return nil
}

// Sizes of the Tasks and Run views' lists, as renderTasks and renderRun
// draw them below the header.
func (m *model) tasksListWidth() int { return clamp(m.screenWidth()*2/5, 30, 60) }

func (m *model) tasksListHeight() int { return m.screenHeight() - 1 - 2 - 2 }

func (m *model) inboxHeight() int {
	bodyH := m.screenHeight() - 1 - 2
	n := max(len(m.inbox()), 1)
	return clamp(n+3, 4, bodyH/3)
}

func (m *model) runListHeight() int { return m.screenHeight() - 1 - 2 - m.inboxHeight() - 2 }

func (m *model) screenWidth() int {
	if m.width == 0 {
		return 100
	}
	return m.width
}

func (m *model) screenHeight() int {
	if m.height == 0 {
		return 30
	}
	return m.height
}
