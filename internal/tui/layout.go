package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
	"github.com/helloEmsah/devdock/internal/terminal"
)

// The Workspaces view: a header, four panes on the left (projects,
// processes, agents, tasks), the main pane on the right (the selected
// process's output or details), and a status bar.

// geometry is the Workspaces view's layout for a w×h screen.
type geometry struct {
	leftW, mainW, bodyH int
	// heights of the left panes; 0 hides a pane.
	heights [paneCount]int
}

func (m *model) geometry() geometry {
	w, h := m.width, m.height
	if w == 0 || h == 0 {
		w, h = 100, 30
	}
	g := geometry{bodyH: max(h-3, 4)} // header, and two status lines
	if m.zoom || m.sidebarHidden {
		g.mainW = w
		return g
	}
	g.leftW = clamp(w*32/100, 24, 46)
	g.mainW = w - g.leftW
	g.heights = m.paneHeights(g.bodyH)
	return g
}

// paneHeights shares the body's height among the left panes: each gets
// room for its lines if it can, and the rest is shared evenly. On a short
// screen the tasks pane, then the agents pane, is hidden.
func (m *model) paneHeights(bodyH int) [paneCount]int {
	want := [paneCount]int{len(m.projectLines()), len(m.processRows()), len(m.agentRows()), len(m.projectTasks())}
	visible := []int{paneWorkspaces, paneProcesses}
	if bodyH >= 10 {
		visible = append(visible, paneAgents)
	}
	if bodyH >= 16 {
		visible = append(visible, paneTasks)
	}
	var hs [paneCount]int
	left := bodyH
	for _, p := range visible {
		hs[p] = 3 // a border and one line
		left -= 3
	}
	for _, p := range []int{paneProcesses, paneWorkspaces, paneAgents, paneTasks} {
		if hs[p] == 0 || left <= 0 {
			continue
		}
		extra := min(max(want[p]+2-hs[p], 0), left)
		hs[p] += extra
		left -= extra
	}
	// Share what is left evenly; the focused pane gets the remainder.
	if left > 0 {
		for _, p := range visible {
			hs[p] += left / len(visible)
		}
		target := m.focus
		if hs[target] == 0 {
			target = paneProcesses
		}
		hs[target] += left % len(visible)
	}
	return hs
}

// paneVisible reports whether a left pane can have focus. While the left
// panes are hidden (zoom, b), they still can: the selection moves, and the
// focused cell shows it.
func (m *model) paneVisible(p int) bool {
	return m.zoom || m.sidebarHidden || m.geometry().heights[p] > 0
}

// focusedRect is the focused cell's rectangle.
func (m *model) focusedRect() rect {
	if r, ok := m.cellRects()[m.bench().focus]; ok {
		return r
	}
	return m.mainArea()
}

// logHeight is how many output lines the focused cell shows.
func (m *model) logHeight() int { return max(m.focusedRect().h-2, 1) }

// outputCount is how many lines the focused cell's output has as shown.
func (m *model) outputCount() int {
	return len(m.cell().out.lines(m.cell().logs, max(m.focusedRect().w-2, 1)))
}

func (m *model) renderWorkspaces(w, h int) string {
	g := m.geometry()
	main := m.renderCells()
	body := main
	if !m.zoom && !m.sidebarHidden {
		var left []string
		for p, render := range []func(int, int) string{m.projectsPane, m.processesPane, m.agentsPane, m.tasksPane} {
			if g.heights[p] > 0 {
				left = append(left, render(g.leftW, g.heights[p]))
			}
		}
		body = lipgloss.JoinHorizontal(lipgloss.Top, lipgloss.JoinVertical(lipgloss.Left, left...), main)
	}
	return lipgloss.JoinVertical(lipgloss.Left, m.header(w), body, m.footer(w))
}

// header shows the views as tabs, the selection, and what needs attention.
func (m *model) header(w int) string {
	left := logo() + " " + tabs([]string{"Workspaces", "Tasks", "Run"}, m.view)
	if row, ok := m.selectedRow(); ok && m.view == viewWorkspaces {
		where := row.project.Name
		if row.workspace.Name != "" {
			where += " / " + row.workspace.Name
		}
		left += faint.Render("  " + where)
	}
	running, failed := 0, 0
	for _, st := range m.statuses {
		switch {
		case !st.State.Terminal():
			running++
		case st.State == domain.StateFailed:
			failed++
		}
	}
	waiting := len(m.inbox())
	var counts []string
	counts = append(counts, lipgloss.NewStyle().Foreground(colorGreen).Render(fmt.Sprintf("● %d running", running)))
	if failed > 0 {
		counts = append(counts, lipgloss.NewStyle().Foreground(colorRed).Render(fmt.Sprintf("✗ %d failed", failed)))
	}
	if waiting > 0 {
		counts = append(counts, lipgloss.NewStyle().Foreground(colorMagenta).Bold(true).Render(fmt.Sprintf("⚑ %d waiting", waiting)))
	}
	right := strings.Join(counts, "  ") + " "
	gap := w - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		return ansi.Truncate(left, w, "…")
	}
	return left + strings.Repeat(" ", gap) + right
}

// paneTitle numbers a pane's title so it can be focused with its number.
func paneTitle(p int, name string) string { return fmt.Sprintf("[%d] %s", p+1, name) }

// projectLines lists the Projects pane's lines and the line of the
// selection.
func (m *model) projectLines() []string {
	lines, _, _ := m.projectLinesSel(0)
	return lines
}

// projectLinesSel also returns, for each line, its row in m.rows; a
// project's heading maps to -1 minus the row of its first workspace.
func (m *model) projectLinesSel(width int) ([]string, int, []int) {
	var lines []string
	var rows []int
	sel := 0
	for row, wr := range m.rows {
		p, ws := wr.project, wr.workspace
		focused := m.focus == paneWorkspaces
		if wr.collapsed {
			text := "▸ " + p.Name + m.gitLabel(p.Name) + faint.Render(fmt.Sprintf("  %d workspaces", len(p.Workspaces)))
			if row == m.wsCursor {
				sel, text = len(lines), selectLine(text, width, focused)
			}
			lines, rows = append(lines, text), append(rows, row)
			continue
		}
		if row == 0 || m.rows[row-1].project.Name != p.Name {
			lines, rows = append(lines, bold.Render("▾ "+p.Name)+m.gitLabel(p.Name)), append(rows, -1-row)
		}
		text := faint.Render("    (no workspaces)")
		if ws.Name != "" {
			entries := wr.entries()
			running, waiting := 0, 0
			for _, e := range entries {
				if st, ok := m.entryStatus(wr, e); ok && !st.State.Terminal() {
					running++
				}
				if st, ok := m.agents[defKey(p.Name, ws.Name, e.Name)]; ok && st.State == domain.AgentWaitingForInput {
					waiting++
				}
			}
			counts := faint.Render(fmt.Sprintf("%d/%d", running, len(entries)))
			if running > 0 {
				counts = lipgloss.NewStyle().Foreground(colorGreen).Render(fmt.Sprintf("%d/%d", running, len(entries)))
			}
			text = "    " + ws.Name + "  " + counts
			if waiting > 0 {
				text += " " + lipgloss.NewStyle().Foreground(colorMagenta).Bold(true).Render(fmt.Sprintf("⚑%d", waiting))
			}
		}
		if row == m.wsCursor {
			sel = len(lines)
			text = selectLine("  › "+strings.TrimPrefix(ansi.Strip(text), "    "), width, focused)
		}
		lines, rows = append(lines, text), append(rows, row)
	}
	if len(m.rows) == 0 {
		lines, rows = []string{faint.Render(" No projects yet."), faint.Render(" Press n to add one.")}, []int{-1, -1}
	}
	return lines, sel, rows
}

// gitLabel shows a project's branch and whether it has changes.
func (m *model) gitLabel(project string) string {
	g, ok := m.git[project]
	if !ok || g.branch == "" {
		return ""
	}
	if g.changes == 0 {
		return faint.Render("  "+g.branch) + lipgloss.NewStyle().Foreground(colorGreen).Render(" ✓")
	}
	return faint.Render("  "+g.branch) + lipgloss.NewStyle().Foreground(colorYellow).Render(fmt.Sprintf(" ✱%d", g.changes))
}

func (m *model) projectsPane(w, h int) string {
	lines, sel, _ := m.projectLinesSel(w - 2)
	return pane(paneTitle(paneWorkspaces, "Projects"), window(lines, sel, h-2), w, h, m.focus == paneWorkspaces)
}

// processRows lists the selected workspace's processes.
func (m *model) processRows() []string {
	row, ok := m.selectedRow()
	switch {
	case !ok || row.collapsed:
		return []string{faint.Render(" Select a workspace.")}
	case row.workspace.Name == "":
		return []string{faint.Render(" No workspaces yet; press n, then w.")}
	}
	entries := row.processEntries()
	if len(entries) == 0 {
		return []string{faint.Render(" No processes; add one with n.")}
	}
	nameW := 0
	for _, e := range entries {
		nameW = max(nameW, len(e.Name))
	}
	var lines []string
	for _, e := range entries {
		st, started := m.entryStatus(row, e)
		symbol, state, c := stateLook(st, started)
		detail := m.processDetail(st, started)
		def, _ := processDef(row.workspace, e.Name)
		rt := m.runtime[defKey(row.project.Name, row.workspace.Name, e.Name)]
		live := started && !st.State.Terminal()
		var readyMark string
		switch {
		case !rt.RestartAt.IsZero():
			symbol, state, c = "↻", "restarting", colorYellow
			detail = fmt.Sprintf("in %s (%d/%d)", formatAge(max(rt.RestartAt.Sub(m.now()), 0)), rt.Restarts+1, app.RestartLimit)
		case rt.GaveUp && !live:
			state, detail = "gave up", fmt.Sprintf("after %d restarts", rt.Restarts)
		case rt.Readiness == domain.RunWaiting && !live:
			symbol, state, c = "◐", "waiting", colorYellow
			detail = "for " + strings.Join(rt.WaitingFor, ", ")
		case live && !def.Ready.IsZero() && rt.Readiness == domain.RunChecking:
			readyMark = lipgloss.NewStyle().Foreground(colorYellow).Render(" not ready yet")
		case live && !def.Ready.IsZero() && rt.Readiness == domain.RunReady:
			readyMark = lipgloss.NewStyle().Foreground(colorGreen).Render(" ready")
		case live && rt.Readiness == domain.RunTimedOut:
			readyMark = lipgloss.NewStyle().Foreground(colorRed).Render(" not ready")
		}
		// Short marks; the main pane's title spells them out.
		var marks []string
		if started && !st.State.Terminal() && m.stale[st.ID] {
			marks = append(marks, "↻")
		}
		if started && st.Attached {
			marks = append(marks, "attached")
		}
		if e.Mode == domain.ModeInteractive {
			marks = append(marks, "tty")
		}
		line := lipgloss.NewStyle().Foreground(c).Render(" "+symbol) + " " + fmt.Sprintf("%-*s", nameW, e.Name) + "  " +
			lipgloss.NewStyle().Foreground(c).Render(state) + faint.Render(" "+detail) + readyMark
		if len(marks) > 0 {
			line += lipgloss.NewStyle().Foreground(colorYellow).Render(" " + strings.Join(marks, " "))
		}
		lines = append(lines, line)
	}
	return lines
}

// processDetail is a short note on a run: its uptime or how it ended.
func (m *model) processDetail(st domain.ProcessStatus, started bool) string {
	switch {
	case !started:
		return ""
	case st.State.Terminal():
		return shortExit(st)
	case !st.StartedAt.IsZero():
		return formatAge(m.now().Sub(st.StartedAt))
	}
	return ""
}

func (m *model) processesPane(w, h int) string {
	return m.listPane(paneProcesses, "Processes", m.processRows(), m.procCursor, w, h)
}

// listPane draws a pane whose rows can be selected.
func (m *model) listPane(p int, name string, rows []string, cursor, w, h int) string {
	focused := m.focus == p
	lines := slices.Clone(rows)
	if cursor >= 0 && cursor < len(lines) && (focused || m.subject == p) {
		lines[cursor] = selectLine(ansi.Strip(lines[cursor]), w-2, focused)
	}
	return pane(paneTitle(p, name), window(lines, cursor, h-2), w, h, focused)
}

// agentRows lists the selected workspace's agents and their sessions.
func (m *model) agentRows() []string {
	row, ok := m.selectedRow()
	if !ok || row.workspace.Name == "" {
		return []string{faint.Render(" Select a workspace.")}
	}
	entries := row.agentEntries()
	if len(entries) == 0 {
		return []string{faint.Render(" No agents.")}
	}
	nameW := 0
	for _, e := range entries {
		nameW = max(nameW, len(e.Name))
	}
	var lines []string
	for _, e := range entries {
		key := defKey(row.project.Name, row.workspace.Name, e.Name)
		symbol, c, label := "·", colorGray, "not started"
		st, ok := m.agents[key]
		if ok {
			label, c = agentLook(st.State)
			symbol = agentSymbol(st.State)
		}
		line := lipgloss.NewStyle().Foreground(c).Render(" "+symbol) + " " + fmt.Sprintf("%-*s", nameW, e.Name) + "  " +
			lipgloss.NewStyle().Foreground(c).Bold(ok && st.State == domain.AgentWaitingForInput).Render(label)
		if ok {
			var more []string
			if st.TaskID != 0 {
				more = append(more, st.TaskID.String())
			}
			if st.Detail != "" {
				more = append(more, st.Detail)
			}
			if !st.LastEventAt.IsZero() && !st.State.Terminal() {
				more = append(more, formatAge(m.now().Sub(st.LastEventAt))+" ago")
			}
			if len(more) > 0 {
				line += faint.Render(" · " + strings.Join(more, " · "))
			}
		} else if e.Mode == domain.ModeHeadless {
			line += faint.Render(" · headless")
		}
		lines = append(lines, line)
	}
	return lines
}

func agentSymbol(s domain.AgentState) string {
	switch s {
	case domain.AgentWaitingForInput:
		return "⚑"
	case domain.AgentWorking:
		return "●"
	case domain.AgentIdle:
		return "○"
	case domain.AgentStarting:
		return "◐"
	case domain.AgentFailed:
		return "✗"
	}
	return "·"
}

func (m *model) agentsPane(w, h int) string {
	return m.listPane(paneAgents, "Agents", m.agentRows(), m.agentCursor, w, h)
}

// projectTasks lists the open tasks of the selected project.
func (m *model) projectTasks() []domain.Task {
	row, ok := m.selectedRow()
	if !ok {
		return nil
	}
	var list []domain.Task
	for _, t := range m.taskList {
		if t.Project == row.project.Name && !t.State.Closed() {
			list = append(list, t)
		}
	}
	return list
}

func (m *model) tasksPane(w, h int) string {
	var rows []string
	for _, t := range m.projectTasks() {
		rows = append(rows, fmt.Sprintf(" %-4s ", t.ID)+taskStateColor(t.State).Render(fmt.Sprintf("%-11s", t.State))+" "+t.Title)
	}
	switch {
	case m.tasks == nil:
		rows = []string{faint.Render(" Tasks are unavailable.")}
	case len(rows) == 0:
		rows = []string{faint.Render(" No open tasks; press t, then n.")}
	}
	cursor := m.taskPaneCursor
	if len(m.projectTasks()) == 0 {
		cursor = -1
	}
	return m.listPane(paneTasks, "Tasks", rows, cursor, w, h)
}

// openSelectedTask shows the selected task in the Tasks view.
func (m *model) openSelectedTask() tea.Cmd {
	list := m.projectTasks()
	if m.taskPaneCursor >= len(list) {
		return nil
	}
	id := list[m.taskPaneCursor].ID
	m.view = viewTasks
	if i := slices.IndexFunc(m.taskList, func(t domain.Task) bool { return t.ID == id }); i >= 0 {
		m.taskCursor = i
	}
	return tea.Batch(m.loadTasks(), m.loadReview())
}

// renderCells draws the shown cells of the workbench into the main area.
func (m *model) renderCells() string {
	area := m.mainArea()
	rects := m.cellRects()
	if len(rects) == 1 {
		for i, r := range rects {
			return m.cellPane(i, r.w, r.h)
		}
	}
	// Each cell is drawn at its offset in a canvas the size of the main area.
	layers := make([]*lipgloss.Layer, 0, len(rects))
	for i, r := range rects {
		layers = append(layers, lipgloss.NewLayer(m.cellPane(i, r.w, r.h)).X(r.x-area.x).Y(r.y-area.y))
	}
	c := lipgloss.NewCanvas(area.w, area.h)
	c.Compose(lipgloss.NewCompositor(layers...))
	return c.Render()
}

// cellPane draws cell i: the output or details of what it shows. The
// focused cell's border is highlighted when there are several.
func (m *model) cellPane(i, w, h int) string {
	b := m.bench()
	c := &b.cells[i]
	focused := i == b.focus
	accent := focused && len(m.cellRects()) > 1
	_, def, st, started := m.target(i)
	showInfo := focused && c.showInfo
	tab := 0
	if showInfo {
		tab = 1
	}
	right := tabs([]string{"Output", "Info"}, tab)
	if def.Name == "" {
		hint := " Select a process or an agent."
		if !focused {
			hint = " Empty: focus it (] or a click), then select a process or an agent."
		}
		return box("Output", right, []string{faint.Render(hint)}, w, h, accent)
	}
	row, _ := m.selectedRow()
	title := def.Name
	if def.Agent {
		if text, style := m.agentSummary(defKey(row.project.Name, row.workspace.Name, def.Name)); text != "" {
			title += " · " + style.Render(text)
		}
	}
	if started {
		title += fmt.Sprintf(" · run %d", st.Run)
		if !st.State.Terminal() && st.PID > 0 {
			title += fmt.Sprintf(" · pid %d", st.PID)
			if !st.StartedAt.IsZero() {
				title += " · up " + formatAge(m.now().Sub(st.StartedAt))
			}
		}
		if !st.State.Terminal() && m.stale[st.ID] {
			title += " · " + lipgloss.NewStyle().Foreground(colorYellow).Render("changed: restart to apply")
		}
	}
	if showInfo {
		return box(title, right, m.infoLines(w-2), w, h, accent)
	}
	innerH := h - 2
	if !started {
		return box(title, right, []string{faint.Render(" Not started; press enter to start it.")}, w, h, accent)
	}
	if shown, ok := m.screenProcessOf(i); ok {
		if lines, ok := m.screenLines(i, shown.ID, w-2, innerH); ok {
			if c.screenScroll > 0 {
				title += fmt.Sprintf(" · scrolled %d lines · end: follow", c.screenScroll)
			}
			if focused && m.typing == shown.ID {
				return box("TYPING · "+title+" · "+terminal.DetachKeyName+": leave", right, lines, w, h, true)
			}
			if focused {
				hint := " · pgup: log"
				if c.screen != nil && !c.screen.AltScreen {
					hint = " · pgup: scroll back"
				}
				if shown.State == domain.StateRunning {
					hint = " · enter: type · a: attach" + hint
				}
				title += hint
			}
			return box(title, right, lines, w, h, accent)
		}
	}
	lines := c.out.lines(c.logs, w-2)
	end := len(lines) - clamp(c.logScroll, 0, max(len(lines)-innerH, 0))
	shown := lines[max(end-innerH, 0):end]
	var notes []string
	if c.out.filter != "" {
		notes = append(notes, fmt.Sprintf("filter %q: %d lines (esc clears)", c.out.filter, len(lines)))
	}
	if end < len(lines) {
		notes = append(notes, fmt.Sprintf("%d newer lines (end: follow)", len(lines)-end))
	}
	if c.out.wrap {
		notes = append(notes, "wrapped")
	}
	if len(notes) > 0 {
		title += " · " + strings.Join(notes, " · ")
	}
	if len(lines) == 0 && c.out.filter == "" {
		shown = []string{faint.Render(" No output yet.")}
	}
	return box(title, right, shown, w, h, accent)
}

// footer renders the status line and the keys for the focused pane.
func (m *model) footer(w int) string {
	if m.typing != "" {
		msg := "typing into " + m.typingName() + "; every key goes to it"
		if m.typeArmed {
			msg = "leaving typing; press " + terminal.DetachKeyName + " again to send it to " + m.typingName()
		}
		hints := terminal.DetachKeyName + " leave · " + terminal.DetachKeyName + " twice: send it · " + terminal.DetachKeyName + " then a key: leave and use the key"
		return statusLine(msg, lipgloss.NewStyle().Foreground(colorAccent), w) + "\n" + faint.Render(ansi.Truncate(hints, w, "…"))
	}
	if m.searching {
		return m.search.View() + "\n" + faint.Render(ansi.Truncate("enter filter · esc cancel", w, "…"))
	}
	if m.prompting {
		return m.prompt.View() + "\n" + faint.Render(ansi.Truncate("enter send · esc cancel", w, "…"))
	}
	msg := m.message
	style := lipgloss.NewStyle().Foreground(colorGreen)
	switch {
	case msg == "" && len(m.projects) == 0:
		msg, style = "Press n to add your first project.", faint
	case msg == "" && len(m.cellRects()) > 1 && !m.sidebarHidden && m.geometry().mainW < 100:
		msg, style = "The cells are narrow: press b to hide the left panes, = to widen the main cell, or z to zoom one.", faint
	case msg == "":
		msg, style = "Select a workspace and press s to start it, or ? for all keys.", faint
	case m.messageIsErr:
		style = lipgloss.NewStyle().Foreground(colorRed)
	}
	return statusLine(msg, style, w) + "\n" + faint.Render(ansi.Truncate(m.workspaceHints(), w, "…"))
}

// workspaceHints are the most useful keys for the focused pane.
func (m *model) workspaceHints() string {
	switch m.focus {
	case paneWorkspaces:
		return "s start · x stop · enter open · ←/→ fold · n add · D remove · 1-4 pane · z zoom · ? help · q quit"
	case paneTasks:
		return "enter open task · t tasks view · 1-4 pane · ? help · q quit"
	}
	return "enter start/type · a attach · p prompt · d stop · e edit · i info · / filter · w wrap · z zoom · L layout · ] cell · b panes · 1-4 pane · ? help · q quit"
}

func (m *model) startSearch() {
	m.searching = true
	m.search.SetValue(m.cell().out.filter)
	m.search.CursorEnd()
	m.search.Focus()
}

func (m *model) handleSearchKey(msg tea.KeyPressMsg) tea.Cmd {
	switch msg.String() {
	case "enter":
		m.cell().out.filter = strings.TrimSpace(m.search.Value())
		m.searching, m.cell().logScroll = false, 0
		m.search.Blur()
		return nil
	case "esc":
		m.searching = false
		m.search.Blur()
		return nil
	}
	var cmd tea.Cmd
	m.search, cmd = m.search.Update(msg)
	return cmd
}

// shortExit is a compact form of how a run ended, for narrow columns.
func shortExit(st domain.ProcessStatus) string {
	switch {
	case st.ExitCode != nil:
		return fmt.Sprintf("exit %d", *st.ExitCode)
	case st.Signal != "":
		return st.Signal
	case st.Err != "":
		return "error"
	}
	return ""
}
