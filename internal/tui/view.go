package tui

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
)

const (
	minWidth  = 40
	minHeight = 12
)

func (m *model) View() tea.View {
	// Nothing is drawn before the terminal's size is known: a first frame
	// at a guessed size would flash a different layout (and put things
	// where a click on that frame no longer lands).
	content := ""
	if m.width > 0 && m.height > 0 {
		content = m.render()
	}
	v := tea.NewView(content)
	v.AltScreen = true
	v.ReportFocus = true
	if m.mouse {
		v.MouseMode = tea.MouseModeCellMotion
	}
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
	base := m.renderView(w, h)
	if m.prompting && m.view == viewWorkspaces && m.quit == quitNone && m.popup == nil && m.menu == nil {
		base = m.renderComposer(base, w, h)
	}
	if m.popup != nil && m.quit == quitNone {
		return overlay(base, m.renderPopup(), w, h)
	}
	if m.resume != nil && m.quit == quitNone {
		return overlay(base, m.renderResume(), w, h)
	}
	if m.menu != nil && m.quit == quitNone {
		return overlay(base, m.renderMenu(), w, h)
	}
	return base
}

func (m *model) renderView(w, h int) string {
	if m.quit != quitNone {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, m.quitDialog())
	}
	if m.form != nil {
		return m.renderForm(w, h)
	}
	if m.cform != nil {
		return m.cform.render(m, w, h)
	}
	if m.confirm != nil {
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, m.confirmDialog())
	}
	if m.view == viewTasks {
		return lipgloss.JoinVertical(lipgloss.Left, m.header(w), m.renderTasks(w, h-1))
	}
	if m.view == viewRun {
		return lipgloss.JoinVertical(lipgloss.Left, m.header(w), m.renderRun(w, h-1))
	}
	return m.renderWorkspaces(w, h)
}

// window returns at most height lines that include line sel.
func window(lines []string, sel, height int) []string {
	if height <= 0 {
		return nil
	}
	start := windowStart(sel, height)
	end := min(start+height, len(lines))
	return lines[min(start, end):end]
}

// windowStart is the first line window shows.
func windowStart(sel, height int) int {
	if height > 0 && sel >= height {
		return sel - height + 1
	}
	return 0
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
		b.WriteString("Left running, the DevDock daemon keeps them going;\nopen DevDock again to see them. Stopped, they get\nSIGTERM (SIGHUP if interactive), SIGKILL after 10s.\n")
		if m.runActive {
			b.WriteString("The multi-agent run pauses until you open DevDock\nand start it again; it resumes where it left off.\n")
		}
		b.WriteString("\n")
		b.WriteString("[enter] Leave running and quit   [s] Stop all and quit   [esc] Cancel")
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorYellow).
		Padding(1, 2).
		Render(bold.Render("Quit DevDock?") + "\n\n" + b.String())
}
