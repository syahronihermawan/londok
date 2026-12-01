package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Orchestrator is the part of the orchestrator the TUI uses.
type Orchestrator interface {
	Plan(ctx context.Context) (app.RunPlan, error)
	Step(ctx context.Context, size domain.TerminalSize) ([]domain.TaskID, error)
	ClearErrors()
}

// RunGuard, if an Orchestrator implements it, lets one multi-agent run go at
// a time among the TUIs sharing a daemon: two runs could start an agent on
// the same ready task. BeginRun fails while another run goes on; EndRun
// lets another start.
type RunGuard interface {
	BeginRun() error
	EndRun()
}

const viewRun = 2

type (
	planMsg struct {
		plan app.RunPlan
		err  error
	}
	stepMsg struct {
		started []domain.TaskID
		err     error
	}
	// runConfirmMsg carries a fresh plan to confirm before a run starts.
	runConfirmMsg struct {
		plan app.RunPlan
		err  error
	}
)

func (m *model) loadPlan() tea.Cmd {
	if m.orch == nil {
		return nil
	}
	ctx, orch := m.ctx, m.orch
	return func() tea.Msg {
		plan, err := orch.Plan(ctx)
		return planMsg{plan: plan, err: err}
	}
}

// step runs one orchestration step unless one is already running.
func (m *model) step() tea.Cmd {
	if m.orch == nil || m.stepping {
		return nil
	}
	m.stepping = true
	ctx, orch, size := m.ctx, m.orch, m.screenSize()
	return func() tea.Msg {
		started, err := orch.Step(ctx, size)
		return stepMsg{started: started, err: err}
	}
}

// runTick is called on every agent poll.
func (m *model) runTick() tea.Cmd {
	var cmds []tea.Cmd
	if m.view == viewRun {
		cmds = append(cmds, m.loadPlan())
	}
	if m.runActive {
		cmds = append(cmds, m.step())
	}
	return tea.Batch(cmds...)
}

func (m *model) handleRunMsg(msg tea.Msg) (tea.Cmd, bool) {
	switch msg := msg.(type) {
	case planMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
		} else {
			m.runPlan = msg.plan
			m.runCursor = clamp(m.runCursor, 0, len(m.runPlan.Items)-1)
		}
		return nil, true
	case stepMsg:
		m.stepping = false
		switch {
		case msg.err != nil:
			m.setMessage(msg.err.Error(), true)
		case len(msg.started) > 0:
			ids := make([]string, len(msg.started))
			for i, id := range msg.started {
				ids[i] = id.String()
			}
			m.setMessage("run started agents on "+strings.Join(ids, ", "), false)
		}
		return m.loadPlan(), true
	case runConfirmMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
			return nil, true
		}
		m.runPlan = msg.plan
		m.confirm = m.runConfirmation(msg.plan)
		return nil, true
	}
	return nil, false
}

// runConfirmation asks before a run starts agents, naming what will start
// first and with which permissions.
func (m *model) runConfirmation(plan app.RunPlan) *confirm {
	var ready []app.RunItem
	for _, it := range plan.Items {
		if it.Readiness == domain.ReadyToStart {
			ready = append(ready, it)
		}
	}
	free := max(plan.Max-plan.Running, 0)
	var b strings.Builder
	fmt.Fprintf(&b, "Up to %d agents run at a time (%d running now). Each task gets its own\nworktree and branch; nothing is merged, and tasks are completed only by you.\n", plan.Max, plan.Running)
	if len(ready) == 0 {
		b.WriteString("\nNo task is ready now; the run starts tasks as they become ready.\n")
	} else {
		fmt.Fprintf(&b, "\nReady now (%d):\n", len(ready))
		for i, it := range ready {
			when := "starts now"
			if i >= free {
				when = "waits for a free slot"
			}
			fmt.Fprintf(&b, "  %s %s — %s, %s, %s\n", it.Task.ID, it.Task.Title, it.Task.Assignee, m.agentTerms(it.Task), when)
			for _, w := range it.Warnings {
				fmt.Fprintf(&b, "     warning: %s\n", w)
			}
		}
	}
	return &confirm{
		title: "Start a multi-agent run?",
		body:  strings.TrimRight(b.String(), "\n"),
		cmd:   func() tea.Msg { return runStartMsg{} },
	}
}

type runStartMsg struct{}

// agentTerms describes how a task's agent runs: headless or interactive,
// its permission mode, and its budget.
func (m *model) agentTerms(t domain.Task) string {
	ws, agent, _ := strings.Cut(t.Assignee, "/")
	for _, p := range m.projects {
		if p.Name != t.Project {
			continue
		}
		w, ok := p.Workspace(ws)
		if !ok {
			continue
		}
		def, ok := w.Agent(agent)
		if !ok {
			continue
		}
		mode := def.PermissionMode
		if mode == "" {
			mode = "provider default"
		}
		if def.Mode != domain.ModeHeadless {
			return "permission mode " + mode
		}
		budget := "no budget limit"
		if def.MaxBudgetUSD > 0 {
			budget = fmt.Sprintf("budget $%g", def.MaxBudgetUSD)
		}
		return fmt.Sprintf("headless, permission mode %s, %s", mode, budget)
	}
	return "permission mode provider default"
}

func (m *model) handleRunKey(key string) (tea.Model, tea.Cmd) {
	if m.orch == nil {
		if key == "o" || key == "esc" {
			m.view = viewWorkspaces
		}
		return m, nil
	}
	switch key {
	case "o", "esc":
		m.view = viewWorkspaces
	case "t":
		m.view = viewTasks
		return m, m.loadTasks()
	case "up", "k":
		m.runCursor = clamp(m.runCursor-1, 0, len(m.runPlan.Items)-1)
	case "down", "j":
		m.runCursor = clamp(m.runCursor+1, 0, len(m.runPlan.Items)-1)
	case "R":
		if m.runActive {
			m.runActive = false
			if g, ok := m.orch.(RunGuard); ok {
				g.EndRun()
			}
			m.setMessage("run paused; agents already running keep running", false)
			return m, nil
		}
		ctx, orch := m.ctx, m.orch
		return m, func() tea.Msg {
			plan, err := orch.Plan(ctx)
			return runConfirmMsg{plan: plan, err: err}
		}
	case "enter", "a":
		if m.runCursor < len(m.runPlan.Items) {
			it := m.runPlan.Items[m.runCursor]
			if it.Agent != nil && !it.Agent.State.Terminal() {
				return m, m.attachTo(it.Agent.ProcessID, it.Task.ID.String()+" "+it.Agent.Agent)
			}
			m.setMessage(it.Task.ID.String()+" has no running agent", true)
		}
	case "i":
		if inbox := m.inbox(); len(inbox) > 0 {
			a := inbox[0]
			return m, m.attachTo(a.ProcessID, a.Agent)
		}
		m.setMessage("no agent is waiting for input", false)
	default:
		m.unhandledKey = key
	}
	return m, nil
}

// attachTo attaches to a running agent by process ID.
func (m *model) attachTo(id domain.ProcessID, name string) tea.Cmd {
	ctx, svc, size := m.ctx, m.svc, m.terminalSize()
	return func() tea.Msg {
		sess, err := svc.Attach(ctx, id, size)
		if err != nil {
			return opDoneMsg{err: err}
		}
		return attachReadyMsg{name: name, sess: sess}
	}
}

// inbox lists running agents waiting for the user, longest-waiting first.
func (m *model) inbox() []domain.AgentStatus {
	var list []domain.AgentStatus
	for _, a := range m.allAgents {
		if a.State == domain.AgentWaitingForInput {
			list = append(list, a)
		}
	}
	slices.SortFunc(list, func(a, b domain.AgentStatus) int { return a.LastEventAt.Compare(b.LastEventAt) })
	return list
}

func readinessLook(r domain.Readiness) (string, lipgloss.Style) {
	switch r {
	case domain.ReadyToStart:
		return "ready", lipgloss.NewStyle().Foreground(colorCyan)
	case domain.ReadyRunning:
		return "running", lipgloss.NewStyle().Foreground(colorGreen)
	case domain.ReadyWaiting:
		return "waiting", faint
	case domain.ReadyBlocked:
		return "blocked", lipgloss.NewStyle().Foreground(colorMagenta)
	case domain.ReadyNeedsReview:
		return "needs review", lipgloss.NewStyle().Foreground(colorYellow).Bold(true)
	case domain.ReadyNeedsAttention:
		return "needs attention", lipgloss.NewStyle().Foreground(colorRed).Bold(true)
	case domain.ReadyUnassigned:
		return "unassigned", faint
	case domain.ReadyInProgress:
		return "in progress", faint
	}
	return string(r), faint
}

func (m *model) renderRun(w, h int) string {
	footer := m.runFooter(w)
	bodyH := h - lipgloss.Height(footer)
	if m.orch == nil {
		msg := "Multi-agent runs need the task database"
		if m.taskErr != "" {
			msg += ": " + m.taskErr
		}
		return lipgloss.JoinVertical(lipgloss.Left, pane("Run", []string{faint.Render(msg)}, w, bodyH, true), footer)
	}
	inbox := m.inbox()
	inboxLines := []string{}
	for _, a := range inbox {
		line := fmt.Sprintf("⚑ %s", a.ID)
		if a.TaskID != 0 {
			line = fmt.Sprintf("⚑ %s %s", a.TaskID, a.Agent)
		}
		if a.Detail != "" {
			line += " · " + a.Detail
		}
		if !a.LastEventAt.IsZero() {
			line += " · " + formatAge(m.now().Sub(a.LastEventAt))
		}
		inboxLines = append(inboxLines, lipgloss.NewStyle().Foreground(colorMagenta).Render(line))
	}
	if len(inboxLines) == 0 {
		inboxLines = []string{faint.Render("No agent is waiting for you.")}
	}
	inboxH := clamp(len(inboxLines)+3, 4, bodyH/3)
	inboxPane := pane(fmt.Sprintf("Inbox (%d)  i attach to the first", len(inbox)), inboxLines, w, inboxH, len(inbox) > 0)

	p := m.runPlan
	state := faint.Render("paused")
	if m.runActive {
		state = lipgloss.NewStyle().Foreground(colorGreen).Bold(true).Render("active")
	}
	title := fmt.Sprintf("Run %s · agents %d/%d · %d ready · %d waiting · %d needs review · %d blocked · %d needs attention",
		ansi.Strip(state), p.Running, p.Max, p.Count(domain.ReadyToStart), p.Count(domain.ReadyWaiting),
		p.Count(domain.ReadyNeedsReview), p.Count(domain.ReadyBlocked), p.Count(domain.ReadyNeedsAttention))
	var lines []string
	for i, it := range p.Items {
		label, style := readinessLook(it.Readiness)
		agent := ""
		if it.Agent != nil {
			a, _ := agentLook(it.Agent.State)
			agent = "agent " + a
		}
		detail := it.Reason
		for _, w := range it.Warnings {
			detail = strings.TrimPrefix(detail+" · warning: "+w, " · ")
		}
		plain := fmt.Sprintf("%-4s %-15s %-30s %-24s %s", it.Task.ID, label, ansi.Truncate(it.Task.Title, 30, "…"), agent, detail)
		if i == m.runCursor {
			lines = append(lines, selected.Render(plain))
		} else {
			lines = append(lines, fmt.Sprintf("%-4s ", it.Task.ID)+style.Render(fmt.Sprintf("%-15s", label))+
				fmt.Sprintf(" %-30s %-24s ", ansi.Truncate(it.Task.Title, 30, "…"), agent)+faint.Render(detail))
		}
	}
	if len(lines) == 0 {
		lines = []string{faint.Render("No open tasks.")}
	}
	tasksPane := pane(title, window(lines, m.runCursor, bodyH-inboxH-2), w, bodyH-inboxH, true)
	return lipgloss.JoinVertical(lipgloss.Left, inboxPane, tasksPane, footer)
}

func (m *model) runFooter(w int) string {
	msg, style := m.message, lipgloss.NewStyle().Foreground(colorGreen)
	switch {
	case msg == "":
		msg, style = "Add dependencies with: londok task depend <task> --on <task>", faint
	case m.messageIsErr:
		style = lipgloss.NewStyle().Foreground(colorRed)
	}
	return statusLine(msg, style, w) + "\n" + faint.Render(ansi.Truncate(runHints(m.runActive), w, "…"))
}
