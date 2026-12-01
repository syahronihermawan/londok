package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Tasks is the part of the task service the TUI uses. Tasks are created and
// edited with the CLI; the TUI shows them and changes their state.
type Tasks interface {
	Tasks(ctx context.Context, f app.TaskFilter) ([]domain.Task, error)
	SetState(ctx context.Context, id domain.TaskID, to domain.TaskState, note string) (domain.Task, error)
	Complete(ctx context.Context, id domain.TaskID, note string, force bool) (domain.Task, error)
	SetCriterion(ctx context.Context, id domain.TaskID, n int, checked bool) (domain.Task, error)
	VerifyCriterion(ctx context.Context, id domain.TaskID, n int) (domain.CriterionRun, error)
	Work(ctx context.Context, id domain.TaskID, size domain.TerminalSize) (domain.AgentID, error)
	PlanWorktree(ctx context.Context, id domain.TaskID, base string) (app.WorktreePlan, error)
	CreateWorktree(ctx context.Context, id domain.TaskID, base string) (domain.Worktree, error)
	Review(ctx context.Context, id domain.TaskID) (app.WorktreeReview, error)
	RemoveWorktree(ctx context.Context, id domain.TaskID, force, deleteBranch bool) (domain.Worktree, error)
	Delete(ctx context.Context, id domain.TaskID) error
	Diff(ctx context.Context, id domain.TaskID) (app.WorktreeDiff, error)
}

const (
	viewWorkspaces = 0
	viewTasks      = 1
	// promptPreviewLines bounds the prompt shown before starting an agent.
	promptPreviewLines = 14
)

type (
	tasksLoadedMsg struct {
		tasks []domain.Task
		err   error
	}
	// taskChangedMsg reports a task operation; the list is reloaded after.
	taskChangedMsg struct {
		text string
		err  error
	}
	// unmetMsg asks whether to complete a task despite unmet criteria.
	unmetMsg struct {
		task  domain.Task
		unmet []int
	}
	editFormMsg struct {
		task domain.Task
		deps []domain.TaskID
		err  error
	}
	reviewMsg struct {
		id     domain.TaskID
		review *app.WorktreeReview // nil when the task has no worktree
		err    error
	}
	diffMsg struct {
		task domain.Task
		diff app.WorktreeDiff
		err  error
	}
	worktreePlanMsg struct {
		task domain.Task
		plan app.WorktreePlan
		err  error
	}
)

// loadReview refreshes the worktree summary of the selected task.
func (m *model) loadReview() tea.Cmd {
	t, ok := m.selectedTask()
	if !ok || m.tasks == nil {
		return nil
	}
	ctx, tasks, id := m.ctx, m.tasks, t.ID
	return func() tea.Msg {
		r, err := tasks.Review(ctx, id)
		if errors.Is(err, app.ErrNotFound) {
			return reviewMsg{id: id}
		}
		if err != nil {
			return reviewMsg{id: id, err: err}
		}
		return reviewMsg{id: id, review: &r}
	}
}

// confirm is a yes/no popup; yes runs cmd.
type confirm struct {
	title string
	body  string
	cmd   tea.Cmd
}

func (m *model) loadTasks() tea.Cmd {
	if m.tasks == nil {
		return nil
	}
	ctx, tasks := m.ctx, m.tasks
	return func() tea.Msg {
		list, err := tasks.Tasks(ctx, app.TaskFilter{})
		return tasksLoadedMsg{tasks: list, err: err}
	}
}

// showDiff opens a task's changes in a wide popup, read only.
func (m *model) showDiff(msg diffMsg) {
	switch {
	case errors.Is(msg.err, app.ErrNotFound):
		m.setMessage(msg.task.ID.String()+" has no worktree, so there is no diff; create one with g", true)
		return
	case msg.err != nil:
		m.setMessage(msg.err.Error(), true)
		return
	}
	d := msg.diff
	var lines []string
	section := func(title, patch string) {
		lines = append(lines, bold.Render(title))
		if strings.TrimSpace(patch) == "" {
			lines = append(lines, faint.Render("  nothing"), "")
			return
		}
		for _, l := range strings.Split(strings.TrimRight(patch, "\n"), "\n") {
			lines = append(lines, diffLine(cleanLine(l)))
		}
		lines = append(lines, "")
	}
	section(fmt.Sprintf("Committed on %s since %s", d.Worktree.Branch, shortCommit(d.Worktree.BaseCommit)), d.Committed)
	switch {
	case d.Worktree.State != domain.WorktreeActive:
		lines = append(lines, faint.Render("The worktree was removed; only its branch is left."))
	case d.Missing:
		lines = append(lines, lipgloss.NewStyle().Foreground(colorRed).Render("The worktree's directory no longer exists: "+d.Worktree.Path))
	default:
		section("Not committed yet, in "+d.Worktree.Path, d.Uncommitted)
		if len(d.Untracked) > 0 {
			lines = append(lines, bold.Render("New files not added yet"))
			for _, f := range d.Untracked {
				lines = append(lines, lipgloss.NewStyle().Foreground(colorGreen).Render("  + "+cleanLine(f)))
			}
		}
	}
	if d.Truncated {
		lines = append(lines, "", lipgloss.NewStyle().Foreground(colorYellow).Render("The diff is longer than shown; see it whole with git in the worktree."))
	}
	m.popup = &popup{title: msg.task.ID.String() + " diff · " + msg.task.Title, lines: lines, wide: true}
}

// diffLine colors one line of a patch.
func diffLine(l string) string {
	switch {
	case strings.HasPrefix(l, "diff --git"), strings.HasPrefix(l, "+++ "), strings.HasPrefix(l, "--- "):
		return bold.Render(l)
	case strings.HasPrefix(l, "@@"):
		return lipgloss.NewStyle().Foreground(colorCyan).Render(l)
	case strings.HasPrefix(l, "+"):
		return lipgloss.NewStyle().Foreground(colorGreen).Render(l)
	case strings.HasPrefix(l, "-"):
		return lipgloss.NewStyle().Foreground(colorRed).Render(l)
	}
	return l
}

func shortCommit(c string) string {
	if len(c) > 10 {
		return c[:10]
	}
	return c
}

// filterTasks shows every loaded task, or only open ones unless closed
// tasks are shown, keeping the selection on the same task.
func (m *model) filterTasks() {
	var keep domain.TaskID
	if t, ok := m.selectedTask(); ok {
		keep = t.ID
	}
	m.taskList, m.closedHidden = nil, 0
	for _, t := range m.allTasks {
		if t.State.Closed() && !m.showClosed {
			m.closedHidden++
			continue
		}
		m.taskList = append(m.taskList, t)
	}
	if i := slices.IndexFunc(m.taskList, func(t domain.Task) bool { return t.ID == keep }); i >= 0 {
		m.taskCursor = i
	}
	m.taskCursor = clamp(m.taskCursor, 0, len(m.taskList)-1)
}

func (m *model) selectedTask() (domain.Task, bool) {
	if m.taskCursor < 0 || m.taskCursor >= len(m.taskList) {
		return domain.Task{}, false
	}
	return m.taskList[m.taskCursor], true
}

// taskOp runs f in the background and reloads the list afterwards.
func (m *model) taskOp(text string, f func(ctx context.Context) error) tea.Cmd {
	ctx := m.ctx
	return func() tea.Msg {
		if err := f(ctx); err != nil {
			return taskChangedMsg{err: err}
		}
		return taskChangedMsg{text: text}
	}
}

func (m *model) handleTaskKey(key string) (tea.Model, tea.Cmd) {
	if m.tasks == nil {
		if key == "t" || key == "esc" {
			m.view = viewWorkspaces
		}
		return m, nil
	}
	t, ok := m.selectedTask()
	setState := func(to domain.TaskState, verb string) tea.Cmd {
		if !ok {
			return nil
		}
		return m.taskOp(fmt.Sprintf("%s %s", t.ID, verb), func(ctx context.Context) error {
			_, err := m.tasks.SetState(ctx, t.ID, to, "")
			return err
		})
	}
	switch key {
	case "t", "esc":
		m.view = viewWorkspaces
	case "n":
		if m.editor == nil {
			m.setMessage("creating tasks is not available", true)
			return m, nil
		}
		m.form = newTaskForm(m.projects, m.width)
		if ok && t.Project != "" {
			// Start with the selected task's project, a likely next one.
			for i, p := range m.form.projects {
				if p.Name == t.Project {
					m.form.project = i
				}
			}
			m.form.workspace = 0
			m.form.refreshChoices()
			m.form.preselectWorkspace()
		}
	case "e":
		if ok && m.editor != nil {
			ctx, editor := m.ctx, m.editor
			return m, func() tea.Msg {
				deps, err := editor.Dependencies(ctx)
				return editFormMsg{task: t, deps: deps[t.ID], err: err}
			}
		}
	case "up", "k":
		m.taskCursor = clamp(m.taskCursor-1, 0, len(m.taskList)-1)
		return m, m.loadReview()
	case "down", "j":
		m.taskCursor = clamp(m.taskCursor+1, 0, len(m.taskList)-1)
		return m, m.loadReview()
	case "r":
		return m, m.loadReview()
	case "enter":
		if ok {
			ctx, tasks := m.ctx, m.tasks
			return m, func() tea.Msg {
				d, err := tasks.Diff(ctx, t.ID)
				return diffMsg{task: t, diff: d, err: err}
			}
		}
	case "a":
		m.showClosed = !m.showClosed
		m.filterTasks()
		if m.showClosed {
			m.setMessage("showing closed tasks", false)
		} else {
			m.setMessage("closed tasks hidden", false)
		}
		return m, m.loadReview()
	case "D":
		if ok {
			m.confirm = &confirm{
				title: "Delete " + t.ID.String() + "?",
				body: t.Title + "\n\nIts criteria and history are deleted too, and this cannot be undone. Only a task no agent worked on, " +
					"without a worktree, and that no task depends on can be deleted; cancel (c) keeps the history.",
				cmd: m.taskOp("deleted "+t.ID.String(), func(ctx context.Context) error { return m.tasks.Delete(ctx, t.ID) }),
			}
		}
	case "g":
		if ok {
			ctx, tasks := m.ctx, m.tasks
			return m, func() tea.Msg {
				plan, err := tasks.PlanWorktree(ctx, t.ID, "")
				return worktreePlanMsg{task: t, plan: plan, err: err}
			}
		}
	case "x":
		if ok {
			r := m.reviews[t.ID]
			switch {
			case r == nil || r.Worktree.State != domain.WorktreeActive:
				m.setMessage(t.ID.String()+" has no worktree", true)
			case len(r.Changes) > 0:
				m.setMessage(fmt.Sprintf("%s's worktree has %d uncommitted changes; commit them, or use londok task worktree remove %s --force", t.ID, len(r.Changes), t.ID), true)
			default:
				m.confirm = &confirm{
					title: "Remove the worktree of " + t.ID.String() + "?",
					body:  r.Worktree.Path + "\n\nIt has no uncommitted changes. Branch " + r.Worktree.Branch + " is kept.",
					cmd: m.taskOp("removed the worktree of "+t.ID.String(), func(ctx context.Context) error {
						_, err := m.tasks.RemoveWorktree(ctx, t.ID, false, false)
						return err
					}),
				}
			}
		}
	case "s":
		return m, setState(domain.TaskInProgress, "in progress")
	case "b":
		return m, setState(domain.TaskBlocked, "blocked")
	case "f":
		return m, setState(domain.TaskFailed, "failed")
	case "c":
		if ok {
			m.confirm = &confirm{
				title: "Cancel " + t.ID.String() + "?",
				body:  t.Title + "\n\nA cancelled task cannot be reopened.",
				cmd:   setState(domain.TaskCancelled, "cancelled"),
			}
		}
	case "d":
		if ok {
			id := t.ID
			ctx, tasks := m.ctx, m.tasks
			return m, func() tea.Msg {
				_, err := tasks.Complete(ctx, id, "", false)
				var unmet *app.UnmetCriteriaError
				if errors.As(err, &unmet) {
					return unmetMsg{task: t, unmet: unmet.Unmet}
				}
				if err != nil {
					return taskChangedMsg{err: err}
				}
				return taskChangedMsg{text: id.String() + " completed"}
			}
		}
	case "v":
		if ok {
			m.setMessage("verifying "+t.ID.String()+"…", false)
			return m, m.verifyTask(t)
		}
	case "w":
		if ok {
			return m, m.confirmWork(t)
		}
	default:
		if !(len(key) == 1 && key[0] >= '1' && key[0] <= '9') {
			m.unhandledKey = key
		}
		if len(key) == 1 && key[0] >= '1' && key[0] <= '9' && ok {
			n := int(key[0] - '0')
			if n > len(t.Criteria) {
				m.setMessage(fmt.Sprintf("%s has no criterion %d", t.ID, n), true)
				return m, nil
			}
			checked := !t.Criteria[n-1].Checked
			return m, m.taskOp(fmt.Sprintf("%s criterion %d updated", t.ID, n), func(ctx context.Context) error {
				_, err := m.tasks.SetCriterion(ctx, t.ID, n, checked)
				return err
			})
		}
	}
	return m, nil
}

// verifyTask runs every criterion that has a process.
func (m *model) verifyTask(t domain.Task) tea.Cmd {
	return m.taskOp(t.ID.String()+" verified", func(ctx context.Context) error {
		ran, failed := 0, 0
		for i, c := range t.Criteria {
			if c.Process == "" {
				continue
			}
			run, err := m.tasks.VerifyCriterion(ctx, t.ID, i+1)
			if err != nil {
				return err
			}
			ran++
			if !run.Passed() {
				failed++
			}
		}
		switch {
		case ran == 0:
			return fmt.Errorf("%s has no criteria with processes to run", t.ID)
		case failed > 0:
			return fmt.Errorf("%s: %d of %d criteria failed", t.ID, failed, ran)
		}
		return nil
	})
}

// confirmWork shows the prompt the assigned agent will receive and starts
// it only after the user confirms.
func (m *model) confirmWork(t domain.Task) tea.Cmd {
	if t.Assignee == "" {
		m.setMessage(t.ID.String()+" has no assigned agent; assign one with londok task assign", true)
		return nil
	}
	lines := strings.Split(app.WorkPrompt(t), "\n")
	if len(lines) > promptPreviewLines {
		lines = append(lines[:promptPreviewLines], "…")
	}
	size := m.screenSize()
	m.confirm = &confirm{
		title: fmt.Sprintf("Start %s on %s?", t.Assignee, t.ID),
		body:  "It will receive this prompt:\n\n" + strings.Join(lines, "\n"),
		cmd: m.taskOp(fmt.Sprintf("started %s for %s; attach from the workspace view (t)", t.Assignee, t.ID), func(ctx context.Context) error {
			_, err := m.tasks.Work(ctx, t.ID, size)
			return err
		}),
	}
	return nil
}

func (m *model) renderTasks(w, h int) string {
	footer := m.taskFooter(w)
	bodyH := h - lipgloss.Height(footer)
	if m.tasks == nil {
		msg := "The task database is unavailable"
		if m.taskErr != "" {
			msg += ": " + m.taskErr
		}
		return lipgloss.JoinVertical(lipgloss.Left, pane("Tasks", []string{faint.Render(msg)}, w, bodyH, true), footer)
	}
	listW := clamp(w*2/5, 30, 60)
	return lipgloss.JoinVertical(lipgloss.Left,
		lipgloss.JoinHorizontal(lipgloss.Top, m.taskListPane(listW, bodyH), m.taskDetailPane(w-listW, bodyH)),
		footer)
}

func taskStateColor(s domain.TaskState) lipgloss.Style {
	switch s {
	case domain.TaskInProgress:
		return lipgloss.NewStyle().Foreground(colorGreen)
	case domain.TaskBlocked:
		return lipgloss.NewStyle().Foreground(colorMagenta)
	case domain.TaskFailed:
		return lipgloss.NewStyle().Foreground(colorRed)
	case domain.TaskAssigned:
		return lipgloss.NewStyle().Foreground(colorCyan)
	case domain.TaskCompleted, domain.TaskCancelled:
		return faint
	}
	return lipgloss.NewStyle().Foreground(colorYellow)
}

func (m *model) taskListPane(w, h int) string {
	var lines []string
	for i, t := range m.taskList {
		text := fmt.Sprintf("%-4s %-11s %s", t.ID, t.State, t.Title)
		if i == m.taskCursor {
			lines = append(lines, selected.Render(text))
		} else {
			lines = append(lines, fmt.Sprintf("%-4s ", t.ID)+taskStateColor(t.State).Render(fmt.Sprintf("%-11s", t.State))+" "+t.Title)
		}
	}
	switch {
	case len(lines) == 0 && m.closedHidden > 0:
		lines = []string{faint.Render(fmt.Sprintf("No open tasks. Press n to create one, or a to show %d closed.", m.closedHidden))}
	case len(lines) == 0:
		lines = []string{faint.Render("No tasks yet. Press n to create one.")}
	}
	title := fmt.Sprintf("Tasks (%d)", len(m.taskList))
	if m.closedHidden > 0 {
		title = fmt.Sprintf("Tasks (%d · %d closed hidden, a shows)", len(m.taskList), m.closedHidden)
	}
	return pane(title, window(lines, m.taskCursor, h-2), w, h, true)
}

func (m *model) taskDetailPane(w, h int) string {
	t, ok := m.selectedTask()
	if !ok {
		return pane("Task", nil, w, h, false)
	}
	lines := []string{
		taskStateColor(t.State).Render(string(t.State)),
		"project " + t.Project + workspaceSuffix(t.Workspace),
	}
	if t.Assignee != "" {
		a := "assigned to " + t.Assignee
		if ws, agent, found := strings.Cut(t.Assignee, "/"); found {
			if st, ok := m.agents[defKey(t.Project, ws, agent)]; ok {
				label, c := agentLook(st.State)
				a += " · agent " + lipgloss.NewStyle().Foreground(c).Render(label)
			}
		}
		lines = append(lines, a)
	}
	if d := strings.TrimSpace(t.Description); d != "" {
		lines = append(lines, "")
		for _, l := range strings.Split(d, "\n") {
			lines = append(lines, cleanLine(l))
		}
	}
	lines = append(lines, m.worktreeLines(t)...)
	if len(t.Criteria) > 0 {
		lines = append(lines, "", bold.Render("Criteria")+faint.Render("  (1-9 toggle · v verify)"))
		for i, c := range t.Criteria {
			mark, style := "[ ]", lipgloss.NewStyle()
			switch {
			case c.Checked:
				mark, style = "[x]", lipgloss.NewStyle().Foreground(colorGreen)
			case c.LastRun.Passed():
				mark, style = "[✓]", lipgloss.NewStyle().Foreground(colorGreen)
			case c.LastRun != nil:
				mark, style = "[✗]", lipgloss.NewStyle().Foreground(colorRed)
			}
			text := c.Text
			if c.Process != "" {
				text += faint.Render(" · runs " + c.Process)
				if c.LastRun != nil {
					text += faint.Render(" · " + c.LastRun.Detail)
				}
			}
			lines = append(lines, fmt.Sprintf("%d. %s %s", i+1, style.Render(mark), text))
		}
	}
	return pane(t.ID.String()+"  "+t.Title, lines, w, h, false)
}

// worktreeLines describes the task's worktree from the latest review.
func (m *model) worktreeLines(t domain.Task) []string {
	if m.reviewErr[t.ID] != "" {
		return []string{"", lipgloss.NewStyle().Foreground(colorRed).Render("worktree: " + m.reviewErr[t.ID])}
	}
	r := m.reviews[t.ID]
	if r == nil {
		return []string{"", faint.Render("no worktree · g create one")}
	}
	w := r.Worktree
	lines := []string{"", bold.Render("Worktree") + faint.Render("  (r refresh · x remove)"), "branch " + w.Branch + faint.Render(" from "+w.BaseRef)}
	switch {
	case w.State == domain.WorktreeRemoved:
		lines = append(lines, faint.Render("removed; the branch remains · g create again"))
	case r.Missing:
		lines = append(lines, lipgloss.NewStyle().Foreground(colorRed).Render("directory missing: "+w.Path))
	default:
		lines = append(lines, w.Path)
	}
	changes := lipgloss.NewStyle().Foreground(colorGreen).Render("clean")
	if len(r.Changes) > 0 {
		changes = lipgloss.NewStyle().Foreground(colorYellow).Render(fmt.Sprintf("%d uncommitted changes", len(r.Changes)))
	}
	return append(lines, fmt.Sprintf("%d commits on the branch · %s", r.CommitsAhead, changes))
}

func workspaceSuffix(ws string) string {
	if ws == "" {
		return ""
	}
	return " / " + ws
}

func (m *model) taskFooter(w int) string {
	msg, style := m.message, lipgloss.NewStyle().Foreground(colorGreen)
	switch {
	case msg == "":
		msg, style = "Press n to create a task, e to edit the selected one.", faint
	case m.messageIsErr:
		style = lipgloss.NewStyle().Foreground(colorRed)
	}
	return statusLine(msg, style, w) + "\n" + faint.Render(ansi.Truncate(taskHints, w, "…"))
}

func (m *model) confirmDialog() string {
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorYellow).
		Padding(1, 2).
		MaxWidth(max(m.width-4, 20)).
		Render(bold.Render(m.confirm.title) + "\n\n" + m.confirm.body + "\n\n[y] Yes   [n] No")
}
