package tui

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
	"github.com/helloEmsah/devdock/internal/terminal"
)

const (
	minWidth  = 40
	minHeight = 12
)

var (
	colorGreen   = lipgloss.Color("2")
	colorYellow  = lipgloss.Color("3")
	colorRed     = lipgloss.Color("1")
	colorMagenta = lipgloss.Color("5")
	colorCyan    = lipgloss.Color("6")
	colorGray    = lipgloss.Color("8")

	bold     = lipgloss.NewStyle().Bold(true)
	faint    = lipgloss.NewStyle().Foreground(colorGray)
	selected = lipgloss.NewStyle().Reverse(true)
)

func (m *model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	return v
}

func (m *model) render() string {
	w, h := m.width, m.height
	if w == 0 || h == 0 {
		w, h = 100, 30 // before the first WindowSizeMsg
	}
	if w < minWidth || h < minHeight {
		return fmt.Sprintf("Terminal too small: need at least %dx%d.", minWidth, minHeight)
	}
	if m.quit != quitNone {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, m.quitDialog())
	}
	if m.form != nil {
		return m.renderForm(w, h)
	}
	if m.confirm != nil {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, m.confirmDialog())
	}
	if m.view == viewTasks {
		return m.renderTasks(w, h)
	}
	if m.view == viewRun {
		return m.renderRun(w, h)
	}
	footer := m.footer(w, true)
	if h-lipgloss.Height(footer) < 10 {
		// Too short for the full help; keep the panes usable.
		footer = m.footer(w, false)
	}
	bodyH := h - lipgloss.Height(footer)
	topH := clamp(bodyH/2, 5, bodyH-4)
	leftW := clamp(w/4, 20, 36)
	top := lipgloss.JoinHorizontal(lipgloss.Top,
		m.workspacePane(leftW, topH),
		m.processPane(w-leftW, topH),
	)
	return lipgloss.JoinVertical(lipgloss.Left, top, m.logPane(w, bodyH-topH), footer)
}

// pane renders a bordered box of exactly w×h cells. The first line is the
// title; content lines are truncated to fit.
func pane(title string, lines []string, w, h int, focused bool) string {
	border := colorGray
	if focused {
		border = colorCyan
	}
	innerW, innerH := w-2, h-2
	out := []string{bold.Render(ansi.Truncate(title, innerW, "…"))}
	for _, l := range lines {
		if len(out) == innerH {
			break
		}
		out = append(out, ansi.Truncate(l, innerW, "…"))
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(border).
		Width(w).
		Height(h).
		Render(strings.Join(out, "\n"))
}

// window returns at most height lines that include line sel.
func window(lines []string, sel, height int) []string {
	if height <= 0 {
		return nil
	}
	start := 0
	if sel >= height {
		start = sel - height + 1
	}
	end := min(start+height, len(lines))
	return lines[start:end]
}

func (m *model) workspacePane(w, h int) string {
	var lines []string
	sel := 0
	row := 0
	for _, p := range m.projects {
		lines = append(lines, bold.Render(p.Name))
		for _, ws := range p.Workspaces {
			wr := wsRow{project: p, workspace: ws}
			entries := wr.entries()
			running, waiting := 0, 0
			for _, e := range entries {
				key := defKey(p.Name, ws.Name, e.Name)
				if st, ok := m.entryStatus(wr, e); ok && !st.State.Terminal() {
					running++
				}
				if st, ok := m.agents[key]; ok && st.State == domain.AgentWaitingForInput {
					waiting++
				}
			}
			flag := ""
			if waiting > 0 {
				flag = " " + lipgloss.NewStyle().Foreground(colorMagenta).Bold(true).Render(fmt.Sprintf("⚑%d", waiting))
			}
			text := fmt.Sprintf("  %s %s%s", ws.Name, faint.Render(fmt.Sprintf("%d/%d", running, len(entries))), flag)
			if row == m.wsCursor {
				sel = len(lines)
				text = m.highlight(fmt.Sprintf("› %s %d/%d", ws.Name, running, len(entries)), m.focus == paneWorkspaces) + flag
			}
			lines = append(lines, text)
			row++
		}
	}
	if len(m.rows) == 0 {
		lines = []string{faint.Render("No workspaces configured.")}
	}
	return pane("Workspaces", window(lines, sel, h-3), w, h, m.focus == paneWorkspaces)
}

func (m *model) highlight(s string, focused bool) string {
	if focused {
		return selected.Render(s)
	}
	return bold.Render(s)
}

func (m *model) processPane(w, h int) string {
	row, ok := m.selectedRow()
	if !ok {
		return pane("Processes", nil, w, h, m.focus == paneProcesses)
	}
	entries := row.entries()
	nameW := 0
	for _, def := range entries {
		nameW = max(nameW, len(def.Name))
	}
	var lines []string
	for i, def := range entries {
		key := defKey(row.project.Name, row.workspace.Name, def.Name)
		st, started := m.entryStatus(row, def)
		symbol, state, c := stateLook(st, started)
		detail := processDetail(st, started)
		mode := string(def.Mode)
		if def.Agent {
			mode = def.Provider
			if def.Mode == domain.ModeHeadless {
				mode += " headless"
			}
		}
		if !def.AutoStart {
			mode += ", manual"
		}
		if started && st.Attached {
			mode += ", attached"
		}
		// For a running agent, its own state is more useful than the PID, so
		// it takes the detail column.
		detailStyle := lipgloss.NewStyle()
		if def.Agent {
			if text, style := m.agentSummary(key); text != "" && started && !st.State.Terminal() {
				detail, detailStyle = text, style
			}
		}
		plain := fmt.Sprintf("%-*s  %-11s %-22s  %s", nameW, def.Name, state, detail, mode)
		var line string
		if i == m.procCursor {
			line = lipgloss.NewStyle().Foreground(c).Render(symbol) + " " + m.highlight(plain, m.focus == paneProcesses)
		} else {
			line = lipgloss.NewStyle().Foreground(c).Render(symbol+" ") +
				fmt.Sprintf("%-*s  ", nameW, def.Name) +
				lipgloss.NewStyle().Foreground(c).Render(fmt.Sprintf("%-11s", state)) + " " +
				detailStyle.Render(fmt.Sprintf("%-22s", detail)) + "  " + faint.Render(mode)
		}
		lines = append(lines, line)
	}
	title := row.project.Name + " / " + row.workspace.Name
	return pane(title, window(lines, m.procCursor, h-3), w, h, m.focus == paneProcesses)
}

// agentSummary describes an agent session's state, which is tracked
// separately from its process state, with the age of the last event so a
// stale state is recognizable.
func (m *model) agentSummary(key string) (string, lipgloss.Style) {
	st, ok := m.agents[key]
	if !ok {
		return "", faint
	}
	label, c := agentLook(st.State)
	text := label
	if st.Detail != "" {
		text += " · " + st.Detail
	}
	if !st.LastEventAt.IsZero() && !st.State.Terminal() {
		text += " · " + formatAge(m.now().Sub(st.LastEventAt)) + " ago"
	}
	style := lipgloss.NewStyle().Foreground(c)
	if st.State == domain.AgentWaitingForInput {
		style = style.Bold(true)
	}
	return text, style
}

func agentLook(s domain.AgentState) (string, color.Color) {
	switch s {
	case domain.AgentWaitingForInput:
		return "waiting for input", colorMagenta
	case domain.AgentWorking:
		return "working", colorGreen
	case domain.AgentIdle:
		return "idle", colorCyan
	case domain.AgentStarting:
		return "starting", colorYellow
	case domain.AgentFailed:
		return "failed", colorRed
	case domain.AgentStopped, domain.AgentCompleted:
		return string(s), colorGray
	default:
		return "unknown", colorGray
	}
}

func formatAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
}

// stateLook returns the symbol, label, and color for a process state, so
// running, stopped, starting, stopping, failed, and unknown are distinct.
func stateLook(st domain.ProcessStatus, started bool) (string, string, color.Color) {
	if !started {
		return "·", "not started", colorGray
	}
	switch st.State {
	case domain.StateRunning:
		return "●", "running", colorGreen
	case domain.StateStarting:
		return "◐", "starting", colorYellow
	case domain.StateStopping:
		return "◐", "stopping", colorYellow
	case domain.StateExited:
		return "○", "exited", colorGray
	case domain.StateFailed:
		return "✗", "failed", colorRed
	default:
		return "?", string(st.State), colorMagenta
	}
}

func processDetail(st domain.ProcessStatus, started bool) string {
	switch {
	case !started:
		return ""
	case st.State.Terminal():
		return app.DescribeExit(st)
	case st.PID > 0:
		return fmt.Sprintf("pid %d", st.PID)
	}
	return ""
}

func (m *model) logPane(w, h int) string {
	_, def, st, started := m.selectedProcess()
	title := "Output"
	switch {
	case def.Name == "":
	case !started:
		title = "Output: " + def.Name + " (not started)"
	default:
		title = fmt.Sprintf("Output: %s (run %d)", def.Name, st.Run)
	}
	innerH := max(h-3, 0)
	lines := m.logs
	if len(lines) > innerH {
		lines = lines[len(lines)-innerH:]
	}
	return pane(title, lines, w, h, false)
}

// footer renders the status line and help; the full help only if allowed.
func (m *model) footer(w int, allowFullHelp bool) string {
	msg := m.message
	style := lipgloss.NewStyle().Foreground(colorGreen)
	switch {
	case msg == "":
		msg = "Select a workspace and press s to start it."
		style = faint
	case m.messageIsErr:
		style = lipgloss.NewStyle().Foreground(colorRed)
	}
	// Errors can span lines; show the first line in the footer.
	first, _, _ := strings.Cut(msg, "\n")
	lines := []string{style.Render(ansi.Truncate(first, w, "…"))}
	if m.showHelp && allowFullHelp {
		for _, l := range []string{
			"↑/↓ j/k  move            tab  switch pane       s  start workspace   x  stop workspace",
			"enter    start / attach  a    attach            d  stop process      ?  toggle help",
			"t        tasks view      o    multi-agent run   q  quit",
			terminal.DetachKeyName + " (while attached) detach; press twice to send it to the program",
		} {
			lines = append(lines, faint.Render(ansi.Truncate(l, w, "…")))
		}
	} else {
		lines = append(lines, faint.Render(ansi.Truncate(
			"s start · x stop · enter start/attach · a attach · d stop process · tab pane · t tasks · o run · ? help · q quit", w, "…")))
	}
	return strings.Join(lines, "\n")
}

func (m *model) quitDialog() string {
	var b strings.Builder
	if m.quit == quitStopping {
		running := m.running()
		fmt.Fprintf(&b, "Stopping processes… %d still running.\n\n", len(running))
		for _, st := range running {
			fmt.Fprintf(&b, "  %s (%s)\n", st.ID, st.State)
		}
		b.WriteString("\nPress q again to kill them immediately.")
	} else {
		running := m.running()
		names := make([]string, len(running))
		for i, st := range running {
			names[i] = st.Process
		}
		fmt.Fprintf(&b, "%d processes are still running:\n  %s\n\n", len(running), strings.Join(names, ", "))
		b.WriteString("They will be stopped (SIGTERM, or SIGHUP for\ninteractive processes; SIGKILL after 10s).\n")
		if m.runActive {
			b.WriteString("The multi-agent run stops too; it resumes where it\nleft off when you start it again.\n")
		}
		b.WriteString("\n")
		b.WriteString("[y] Stop all and quit   [n] Cancel")
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorYellow).
		Padding(1, 2).
		Render(bold.Render("Quit DevDock?") + "\n\n" + b.String())
}
