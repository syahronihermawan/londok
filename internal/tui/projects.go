package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
)

// ProjectManager registers and removes projects while the TUI runs; the
// services use the new projects at once.
type ProjectManager interface {
	Add(ctx context.Context, p app.NewProject) (app.NewProject, []string, error)
	Remove(ctx context.Context, name string) (int, error)
	Projects() []domain.Project
}

type projectsChangedMsg struct {
	text          string
	selectProject string // project to select after the change
	err           error
}

// buildRows lists each workspace, and projects without workspaces as a row
// of their own so they can be seen and removed.
func buildRows(projects []domain.Project) []wsRow {
	var rows []wsRow
	for _, p := range projects {
		if len(p.Workspaces) == 0 {
			rows = append(rows, wsRow{project: p})
		}
		for _, w := range p.Workspaces {
			rows = append(rows, wsRow{project: p, workspace: w})
		}
	}
	return rows
}

// setProjects shows a new list of projects, keeping the selection on the
// same workspace if it still exists, or selecting the named project.
func (m *model) setProjects(projects []domain.Project, selectProject string) {
	cur, hadRow := m.selectedRow()
	m.projects = projects
	m.rows = buildRows(projects)
	m.wsCursor = clamp(m.wsCursor, 0, len(m.rows)-1)
	for i, r := range m.rows {
		if (selectProject != "" && r.project.Name == selectProject) ||
			(selectProject == "" && hadRow && r.project.Name == cur.project.Name && r.workspace.Name == cur.workspace.Name) {
			m.wsCursor = i
			break
		}
	}
	m.procCursor = 0
	m.loadLogs()
}

// projectForm adds a project.
type projectForm struct {
	inputs [3]textinput.Model // name, path, workspace
	focus  int
	err    string
	saving bool
}

var projectFieldLabels = [3]string{"Name", "Path", "Workspace"}

// newProjectForm starts with the directory DevDock was opened in, a likely
// project.
func newProjectForm(workDir string, width int) *projectForm {
	f := &projectForm{}
	w := clamp(width-30, 20, 60)
	for i := range f.inputs {
		in := textinput.New()
		in.SetWidth(w)
		f.inputs[i] = in
	}
	f.inputs[0].Placeholder = "shop"
	f.inputs[0].CharLimit = 64
	f.inputs[1].Placeholder = "~/code/shop"
	f.inputs[2].Placeholder = "leave empty for none"
	if workDir != "" {
		f.inputs[0].SetValue(filepath.Base(workDir))
		f.inputs[1].SetValue(workDir)
	}
	f.inputs[2].SetValue("dev")
	f.inputs[0].Focus()
	return f
}

func (f *projectForm) move(delta int) {
	f.inputs[f.focus].Blur()
	f.focus = (f.focus + delta + len(f.inputs)) % len(f.inputs)
	f.inputs[f.focus].Focus()
}

func (m *model) updateProjectForm(msg tea.Msg) tea.Cmd {
	f := m.projForm
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc":
			m.projForm = nil
			return nil
		case "ctrl+s":
			return m.saveProject()
		case "tab", "down":
			f.move(1)
			return nil
		case "shift+tab", "up":
			f.move(-1)
			return nil
		case "enter":
			if f.focus == len(f.inputs)-1 {
				return m.saveProject()
			}
			f.move(1)
			return nil
		}
	}
	var cmd tea.Cmd
	f.inputs[f.focus], cmd = f.inputs[f.focus].Update(msg)
	return cmd
}

func (m *model) saveProject() tea.Cmd {
	f := m.projForm
	if f.saving {
		return nil
	}
	f.err, f.saving = "", true
	p := app.NewProject{
		Name:      strings.TrimSpace(f.inputs[0].Value()),
		Path:      strings.TrimSpace(f.inputs[1].Value()),
		Workspace: strings.TrimSpace(f.inputs[2].Value()),
		Shell:     m.shell,
	}
	ctx, mgr := m.ctx, m.projectMgr
	return func() tea.Msg {
		added, warnings, err := mgr.Add(ctx, p)
		if err != nil {
			return projectsChangedMsg{err: err}
		}
		text := fmt.Sprintf("added project %s (%s)", added.Name, added.Path)
		if added.Workspace == "" {
			text += "; it has no workspaces yet"
		}
		for _, w := range warnings {
			text += "\nwarning: " + w
		}
		return projectsChangedMsg{text: text, selectProject: added.Name}
	}
}

func (m *model) renderProjectForm(w, h int) string {
	f := m.projForm
	var lines []string
	for i, in := range f.inputs {
		style := faint
		if f.focus == i {
			style = lipgloss.NewStyle().Foreground(colorCyan).Bold(true)
		}
		lines = append(lines, style.Render(fmt.Sprintf("%-10s", projectFieldLabels[i]))+in.View())
	}
	lines = append(lines, "",
		faint.Render("The path must be an existing directory; ~/ and relative paths work."),
		faint.Render("A workspace starts with a shell and a Claude Code agent (manual"),
		faint.Render("permissions); add processes such as a dev server in the config file."))
	if f.err != "" {
		lines = append(lines, "", lipgloss.NewStyle().Foreground(colorRed).Render(f.err))
	}
	lines = append(lines, "", faint.Render("tab move · enter next/save · ctrl+s save · esc cancel"))
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorCyan).
		Padding(0, 1).
		MaxWidth(w).
		MaxHeight(h).
		Render(bold.Render("Add project") + "\n\n" + strings.Join(lines, "\n"))
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}

// confirmRemoveProject asks before removing the selected row's project.
func (m *model) confirmRemoveProject() {
	row, ok := m.selectedRow()
	if !ok {
		return
	}
	if m.projectMgr == nil {
		m.setMessage("removing projects is not available", true)
		return
	}
	p := row.project
	ctx, mgr := m.ctx, m.projectMgr
	m.confirm = &confirm{
		title: "Remove project " + p.Name + "?",
		body:  "It is removed from the config file.\nIts files at " + p.RootPath + " are not touched.",
		cmd: func() tea.Msg {
			closed, err := mgr.Remove(ctx, p.Name)
			if err != nil {
				return projectsChangedMsg{err: err}
			}
			text := "removed project " + p.Name + "; its files were not touched"
			if closed > 0 {
				text += fmt.Sprintf(", and its %d closed task(s) stay in the history", closed)
			}
			return projectsChangedMsg{text: text}
		},
	}
}
