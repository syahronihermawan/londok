package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// r in the Agents pane lists the selected agent's earlier conversations,
// whoever started them, and resumes one in Londok, so its state is
// followed (ADR-030). f resumes a copy and leaves the original alone, for
// a conversation that still runs elsewhere, such as in a Claude Code
// background session.

// resumePicker is the list of conversations r shows.
type resumePicker struct {
	row     wsRow
	agent   entry
	list    []app.Conversation
	cursor  int
	loading bool
}

// conversationsMsg carries an agent's conversations.
type conversationsMsg struct {
	project, workspace, agent string
	list                      []app.Conversation
	err                       error
}

// openResume lists the selected agent's conversations, off the UI
// goroutine since it reads the provider's files.
func (m *model) openResume() tea.Cmd {
	row, def, st, started := m.selectedProcess()
	switch {
	case def.Name == "" || !def.Agent:
		m.setMessage("r resumes an earlier conversation of the agent selected in the Agents pane (3)", true)
		return nil
	case def.Mode != domain.ModeInteractive:
		m.setMessage(def.Name+" is headless: only interactive agents resume conversations", true)
		return nil
	case started && !st.State.Terminal():
		m.setMessage(def.Name+" is running: stop it (d) to resume another conversation", true)
		return nil
	}
	m.resume = &resumePicker{row: row, agent: def, loading: true}
	ctx, mgr := m.ctx, m.projectMgr
	project, ws, name := row.project.Name, row.workspace.Name, def.Name
	return func() tea.Msg {
		list, err := mgr.Conversations(ctx, project, ws, name)
		return conversationsMsg{project: project, workspace: ws, agent: name, list: list, err: err}
	}
}

// conversationsLoaded shows the conversations, unless the picker was
// closed or opened for another agent meanwhile.
func (m *model) conversationsLoaded(msg conversationsMsg) {
	p := m.resume
	if p == nil || p.row.project.Name != msg.project || p.row.workspace.Name != msg.workspace || p.agent.Name != msg.agent {
		return
	}
	switch {
	case msg.err != nil:
		m.resume = nil
		m.setMessage("conversations of "+msg.agent+": "+msg.err.Error(), true)
	case len(msg.list) == 0:
		m.resume = nil
		m.setMessage("no earlier conversations of "+msg.agent+" in its working directory", false)
	default:
		p.list, p.loading = msg.list, false
	}
}

func (m *model) handleResumeKey(key string) tea.Cmd {
	p := m.resume
	switch key {
	case "esc", "q":
		m.resume = nil
		return nil
	}
	if p.loading {
		return nil
	}
	page := m.resumeHeight()
	switch key {
	case "up", "k":
		p.cursor--
	case "down", "j":
		p.cursor++
	case "pgup":
		p.cursor -= page
	case "pgdown", "space":
		p.cursor += page
	case "home", "g":
		p.cursor = 0
	case "end", "G":
		p.cursor = len(p.list) - 1
	case "enter", "f":
		m.resume = nil
		return m.startResumed(p.row, p.agent, p.list[p.cursor], key == "f")
	}
	p.cursor = clamp(p.cursor, 0, len(p.list)-1)
	return nil
}

// startResumed starts the agent on an earlier conversation, or on a copy of
// it.
func (m *model) startResumed(row wsRow, def entry, c app.Conversation, fork bool) tea.Cmd {
	ctx, svc := m.ctx, m.svc
	opts := app.StartOptions{TerminalSize: m.screenSize(), Resume: c.ID, Fork: fork}
	done := "resumed " + conversationName(c) + " in " + def.Name
	if fork {
		done = "resumed a copy of " + conversationName(c) + " in " + def.Name
	}
	m.setMessage("resuming "+conversationName(c)+"…", false)
	return func() tea.Msg {
		if _, err := svc.StartAgent(ctx, row.project.Name, row.workspace.Name, def.Name, opts); err != nil {
			return opDoneMsg{err: err}
		}
		return opDoneMsg{text: done}
	}
}

// conversationName is a conversation's title, or its ID's first part.
func conversationName(c app.Conversation) string {
	if c.Title != "" {
		return fmt.Sprintf("%q", c.Title)
	}
	id, _, _ := strings.Cut(c.ID, "-")
	return id
}

// resumeHeight is how many conversations the picker shows at once.
func (m *model) resumeHeight() int { return max(m.screenHeight()-8, 3) }

func (m *model) renderResume() string {
	p := m.resume
	w := clamp(m.screenWidth()-4, 30, 100)
	title := "Resume a conversation of " + p.agent.Name
	var lines []string
	if p.loading {
		lines = []string{faint.Render("Reading its conversations…")}
	} else {
		page := m.resumeHeight()
		start := windowStart(p.cursor, page)
		for i := start; i < min(start+page, len(p.list)); i++ {
			c := p.list[i]
			name := c.Title
			if name == "" {
				name = faint.Render(c.ID)
			}
			when := c.UpdatedAt.Local().Format("02 Jan 15:04")
			size := formatBytes(float64(c.Size))
			text := " " + when + "  " + name
			room := w - 4 - lipgloss.Width(size) - 2
			text = ansi.Truncate(text, room, "…")
			text += strings.Repeat(" ", max(room-lipgloss.Width(text), 0)) + "  " + faint.Render(size)
			if i == p.cursor {
				text = selectLine("›"+strings.TrimPrefix(ansi.Strip(text), " "), w-4, true)
			}
			lines = append(lines, text)
		}
		title += fmt.Sprintf(" (%d)", len(p.list))
	}
	hint := "enter resume · f resume a copy · esc cancel"
	body := bold.Render(title) + "\n\n" + strings.Join(lines, "\n") + "\n\n" +
		faint.Render("A conversation still running elsewhere cannot be resumed: resume a copy.") + "\n" + faint.Render(hint)
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorCyan).Padding(0, 1).Width(w).Render(body)
}
