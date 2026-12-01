package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// TaskEditor creates and edits tasks from the TUI.
type TaskEditor interface {
	AddTask(ctx context.Context, n app.NewTask) (domain.Task, error)
	EditTask(ctx context.Context, id domain.TaskID, e app.TaskEdit) (domain.Task, error)
	Assign(ctx context.Context, id domain.TaskID, assignee string) (domain.Task, error)
	Depend(ctx context.Context, task, on domain.TaskID) error
	Undepend(ctx context.Context, task, on domain.TaskID) error
	Dependencies(ctx context.Context) (domain.Dependencies, error)
}

// Form fields, in tab order.
const (
	fieldProject = iota
	fieldWorkspace
	fieldTitle
	fieldDescription
	fieldCriteria
	fieldAssignee
	fieldDeps
	fieldCount
)

var fieldLabels = [fieldCount]string{"Project", "Workspace", "Title", "Description", "Criteria", "Assign to", "Depends on"}

// criterionRunPrefix marks a criterion line verified by running a process.
const criterionRunPrefix = "run:"

// taskForm creates a task, or edits one when editing is set.
type taskForm struct {
	editing domain.Task // zero ID for a new task
	focus   int

	projects   []domain.Project
	project    int
	workspaces []string // "" is no workspace
	workspace  int
	assignees  []string // "" is unassigned
	assignee   int

	title       textinput.Model
	description textarea.Model
	criteria    textarea.Model
	deps        textinput.Model

	origDeps []domain.TaskID
	err      string
	saving   bool
}

type formSavedMsg struct {
	text string
	err  error
}

func newTaskForm(projects []domain.Project, width int) *taskForm {
	f := &taskForm{projects: projects}
	inner := clamp(width-24, 20, 70)
	f.title = textinput.New()
	f.title.Placeholder = "What needs to be done"
	f.title.CharLimit = 200
	f.title.SetWidth(inner)
	f.description = textarea.New()
	f.description.Placeholder = "Details for you and the agent (optional)"
	f.description.ShowLineNumbers = false
	f.description.SetWidth(inner)
	f.description.SetHeight(4)
	f.criteria = textarea.New()
	f.criteria.Placeholder = "One per line; " + criterionRunPrefix + "<process> <text> runs a process to verify"
	f.criteria.ShowLineNumbers = false
	f.criteria.SetWidth(inner)
	f.criteria.SetHeight(3)
	f.deps = textinput.New()
	f.deps.Placeholder = "T1, T2"
	f.deps.SetWidth(inner)
	f.refreshChoices()
	f.preselectWorkspace()
	f.focus = fieldTitle
	f.applyFocus()
	return f
}

// preselectWorkspace picks a project's only workspace, which a task
// usually belongs to.
func (f *taskForm) preselectWorkspace() {
	if len(f.workspaces) == 2 {
		f.workspace = 1
	}
}

// editTaskForm prefills a form from an existing task. Its project and
// workspace are fixed, and its criteria can only be added to.
func editTaskForm(projects []domain.Project, width int, t domain.Task, deps []domain.TaskID) *taskForm {
	f := newTaskForm(projects, width)
	f.editing = t
	for i, p := range projects {
		if p.Name == t.Project {
			f.project = i
		}
	}
	f.refreshChoices()
	f.workspace = max(slices.Index(f.workspaces, t.Workspace), 0)
	f.refreshChoices()
	if i := slices.Index(f.assignees, t.Assignee); i >= 0 {
		f.assignee = i
	} else if t.Assignee != "" {
		f.assignees = append(f.assignees, t.Assignee)
		f.assignee = len(f.assignees) - 1
	}
	f.title.SetValue(t.Title)
	f.description.SetValue(t.Description)
	f.criteria.Placeholder = "New criteria, one per line (existing ones are kept)"
	f.origDeps = deps
	names := make([]string, len(deps))
	for i, d := range deps {
		names[i] = d.String()
	}
	f.deps.SetValue(strings.Join(names, ", "))
	return f
}

// refreshChoices recomputes the workspace and assignee options.
func (f *taskForm) refreshChoices() {
	f.workspaces = []string{""}
	f.assignees = []string{""}
	if len(f.projects) == 0 {
		return
	}
	p := f.projects[f.project]
	for _, w := range p.Workspaces {
		f.workspaces = append(f.workspaces, w.Name)
		for _, a := range w.Agents {
			f.assignees = append(f.assignees, w.Name+"/"+a.Name)
		}
	}
	f.workspace = clamp(f.workspace, 0, len(f.workspaces)-1)
	f.assignee = clamp(f.assignee, 0, len(f.assignees)-1)
}

func (f *taskForm) isEdit() bool { return f.editing.ID != 0 }

// fixed reports whether a field cannot be changed.
func (f *taskForm) fixed(field int) bool {
	return f.isEdit() && (field == fieldProject || field == fieldWorkspace)
}

func (f *taskForm) applyFocus() {
	f.title.Blur()
	f.description.Blur()
	f.criteria.Blur()
	f.deps.Blur()
	switch f.focus {
	case fieldTitle:
		f.title.Focus()
	case fieldDescription:
		f.description.Focus()
	case fieldCriteria:
		f.criteria.Focus()
	case fieldDeps:
		f.deps.Focus()
	}
}

func (f *taskForm) move(delta int) {
	for {
		f.focus = (f.focus + delta + fieldCount) % fieldCount
		if !f.fixed(f.focus) {
			break
		}
	}
	f.applyFocus()
}

// choose cycles a selector field.
func (f *taskForm) choose(delta int) {
	cycle := func(i, n int) int { return (i + delta + n) % n }
	switch f.focus {
	case fieldProject:
		if len(f.projects) > 0 {
			f.project = cycle(f.project, len(f.projects))
			f.workspace, f.assignee = 0, 0
			f.refreshChoices()
			f.preselectWorkspace()
		}
	case fieldWorkspace:
		f.workspace = cycle(f.workspace, len(f.workspaces))
	case fieldAssignee:
		f.assignee = cycle(f.assignee, len(f.assignees))
	}
}

// update handles a message while the form is open. It returns whether the
// form should close and a command to run.
func (m *model) updateForm(msg tea.Msg) tea.Cmd {
	f := m.form
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc":
			m.form = nil
			return nil
		case "ctrl+s":
			return m.saveForm()
		case "tab":
			f.move(1)
			return nil
		case "shift+tab":
			f.move(-1)
			return nil
		case "enter":
			// Enter inserts a line in multi-line fields and moves on
			// elsewhere; ctrl+s saves.
			if f.focus != fieldDescription && f.focus != fieldCriteria {
				f.move(1)
				return nil
			}
		case "left", "right":
			if f.focus == fieldProject || f.focus == fieldWorkspace || f.focus == fieldAssignee {
				f.choose(map[string]int{"left": -1, "right": 1}[key.String()])
				return nil
			}
		}
	}
	var cmd tea.Cmd
	switch f.focus {
	case fieldTitle:
		f.title, cmd = f.title.Update(msg)
	case fieldDescription:
		f.description, cmd = f.description.Update(msg)
	case fieldCriteria:
		f.criteria, cmd = f.criteria.Update(msg)
	case fieldDeps:
		f.deps, cmd = f.deps.Update(msg)
	}
	return cmd
}

// parseCriteria turns criterion lines into criteria; "run:<process> text"
// is verified by running the process.
func parseCriteria(text string) ([]domain.Criterion, error) {
	var list []domain.Criterion
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, criterionRunPrefix); ok {
			process, desc, _ := strings.Cut(strings.TrimSpace(rest), " ")
			if process == "" || strings.TrimSpace(desc) == "" {
				return nil, fmt.Errorf("criterion line %d: expected %s<process> <text>", i+1, criterionRunPrefix)
			}
			list = append(list, domain.Criterion{Text: strings.TrimSpace(desc), Process: process})
			continue
		}
		list = append(list, domain.Criterion{Text: line})
	}
	return list, nil
}

func parseDeps(text string) ([]domain.TaskID, error) {
	var ids []domain.TaskID
	for _, f := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' }) {
		id, err := domain.ParseTaskID(f)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (m *model) saveForm() tea.Cmd {
	f := m.form
	if f.saving {
		return nil
	}
	criteria, err := parseCriteria(f.criteria.Value())
	if err != nil {
		f.err = err.Error()
		return nil
	}
	deps, err := parseDeps(f.deps.Value())
	if err != nil {
		f.err = err.Error()
		return nil
	}
	if len(f.projects) == 0 {
		f.err = "no projects are configured"
		return nil
	}
	f.err, f.saving = "", true
	editor, ctx := m.editor, m.ctx
	project := f.projects[f.project].Name
	workspace := f.workspaces[f.workspace]
	assignee := f.assignees[f.assignee]
	title, description := f.title.Value(), f.description.Value()
	editing, origDeps := f.editing, f.origDeps
	return func() tea.Msg {
		var id domain.TaskID
		var verb string
		if editing.ID == 0 {
			t, err := editor.AddTask(ctx, app.NewTask{Project: project, Workspace: workspace, Title: title, Description: description, Criteria: criteria})
			if err != nil {
				return formSavedMsg{err: err}
			}
			id, verb = t.ID, "created"
		} else {
			id, verb = editing.ID, "updated"
			e := app.TaskEdit{AddCriteria: criteria}
			if title != editing.Title {
				e.Title = &title
			}
			if description != editing.Description {
				e.Description = &description
			}
			if e.Title != nil || e.Description != nil || len(e.AddCriteria) > 0 {
				if _, err := editor.EditTask(ctx, id, e); err != nil {
					return formSavedMsg{err: err}
				}
			}
		}
		// The task exists now; report later failures with its ID.
		fail := func(err error) tea.Msg {
			return formSavedMsg{err: fmt.Errorf("%s %s, but: %w", id, verb, err)}
		}
		if assignee != editing.Assignee {
			if _, err := editor.Assign(ctx, id, assignee); err != nil {
				return fail(err)
			}
		}
		var errs []error
		for _, d := range deps {
			if !slices.Contains(origDeps, d) {
				errs = append(errs, editor.Depend(ctx, id, d))
			}
		}
		for _, d := range origDeps {
			if !slices.Contains(deps, d) {
				errs = append(errs, editor.Undepend(ctx, id, d))
			}
		}
		if err := errors.Join(errs...); err != nil {
			return fail(err)
		}
		return formSavedMsg{text: fmt.Sprintf("%s %s: %s", verb, id, title)}
	}
}

func (m *model) renderForm(w, h int) string {
	f := m.form
	label := func(field int) string {
		style := faint
		if f.focus == field {
			style = lipgloss.NewStyle().Foreground(colorCyan).Bold(true)
		}
		return style.Render(fmt.Sprintf("%-12s", fieldLabels[field]))
	}
	choice := func(field int, value string) string {
		if value == "" {
			value = "(none)"
		}
		switch {
		case f.fixed(field):
			return value
		case f.focus == field:
			return "‹ " + value + " ›"
		}
		return value
	}
	project := ""
	if len(f.projects) > 0 {
		project = f.projects[f.project].Name
	}
	lines := []string{
		label(fieldProject) + choice(fieldProject, project),
		label(fieldWorkspace) + choice(fieldWorkspace, f.workspaces[f.workspace]),
		label(fieldTitle) + f.title.View(),
		label(fieldDescription),
		f.description.View(),
		label(fieldCriteria),
	}
	if f.isEdit() {
		for i, c := range f.editing.Criteria {
			lines = append(lines, faint.Render(fmt.Sprintf("  %d. %s", i+1, criterionText(c))))
		}
	}
	lines = append(lines,
		f.criteria.View(),
		label(fieldAssignee)+choice(fieldAssignee, f.assignees[f.assignee]),
		label(fieldDeps)+f.deps.View(),
	)
	if hint := taskFieldHints[f.focus]; hint != "" {
		lines = append(lines, "", faint.Width(min(max(w-8, 20), 76)).Render(hint))
	}
	if f.err != "" {
		lines = append(lines, "", lipgloss.NewStyle().Foreground(colorRed).Render(f.err))
	}
	lines = append(lines, "", faint.Render("tab/shift+tab move · ←/→ choose · ctrl+s save · esc cancel"))
	title := "New task"
	if f.isEdit() {
		title = "Edit " + f.editing.ID.String()
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorCyan).
		Padding(0, 1).
		MaxWidth(w).
		MaxHeight(h).
		Render(bold.Render(title) + "\n\n" + strings.Join(lines, "\n"))
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}

// taskFieldHints explain the field in focus: what an agent receives, and
// what a criterion is.
var taskFieldHints = map[int]string{
	fieldTitle:       "The agent receives the title and the description as its prompt.",
	fieldDescription: "Say the goal, the limits (what not to change or run), and what you expect back.",
	fieldCriteria: "Criteria are conditions for done that you check after reviewing the work (1-9 in the Tasks view), " +
		"not questions for the agent. " + criterionRunPrefix + "<process> <text> has Londok run a workspace process instead, " +
		"passed when it exits 0, for example: " + criterionRunPrefix + "test Tests pass",
	fieldAssignee: "A headless agent runs without a terminal: give it the tools it needs in advance.",
	fieldDeps:     "Tasks that must be completed before this one can start, as T1, T2.",
}

func criterionText(c domain.Criterion) string {
	if c.Process == "" {
		return c.Text
	}
	return c.Text + " (" + criterionRunPrefix + c.Process + ")"
}
