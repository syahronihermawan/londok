package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
)

// fakeProjects adds and removes projects in memory.
type fakeProjects struct {
	list   []domain.Project
	added  []app.NewProject
	err    error
	closed int
}

func (f *fakeProjects) Add(_ context.Context, p app.NewProject) (app.NewProject, []string, error) {
	if f.err != nil {
		return p, nil, f.err
	}
	f.added = append(f.added, p)
	proj := domain.Project{Name: p.Name, RootPath: "/abs/" + p.Path}
	if p.Workspace != "" {
		proj.Workspaces = []domain.Workspace{{Name: p.Workspace, Processes: []domain.ProcessDefinition{{Name: "shell", Mode: domain.ModeInteractive}}}}
	}
	f.list = append(slices.Clone(f.list), proj)
	p.Path = proj.RootPath
	return p, []string{"project app is registered at the same path"}, nil
}

func (f *fakeProjects) Remove(_ context.Context, name string) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.list = slices.DeleteFunc(slices.Clone(f.list), func(p domain.Project) bool { return p.Name == name })
	return f.closed, nil
}

func (f *fakeProjects) Projects() []domain.Project { return f.list }

func projectModel(t *testing.T) (*model, *fakeProjects) {
	t.Helper()
	m := newTestModel(t, &fakeService{})
	pm := &fakeProjects{list: testProjects}
	m.projectMgr, m.workDir, m.shell, m.configPath = pm, "/home/me/code/shop", "zsh", "/home/me/.config/devdock/config.yaml"
	return m, pm
}

func typeInto(m *model, s string) {
	for _, r := range s {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func clearField(m *model) {
	for range 40 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
}

func TestAddProjectForm(t *testing.T) {
	m, pm := projectModel(t)
	press(m, char('n'))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Add project", "Name", "shop", "Path", "/home/me/code/shop", "Workspace", "dev", "enter next/save"} {
		if !strings.Contains(view, want) {
			t.Errorf("form missing %q:\n%s", want, view)
		}
	}
	// The name and path are prefilled from where DevDock was opened.
	clearField(m)
	typeInto(m, "store")
	press(m, keyEnter, keyEnter) // to workspace
	cmd := press(m, keyEnter)    // saves on the last field
	m.Update(cmd())
	if m.projForm != nil {
		t.Fatalf("form still open: %q", m.projForm.err)
	}
	if len(pm.added) != 1 || pm.added[0] != (app.NewProject{Name: "store", Path: "/home/me/code/shop", Workspace: "dev", Shell: "zsh"}) {
		t.Errorf("added = %+v", pm.added)
	}
	row, _ := m.selectedRow()
	if row.project.Name != "store" || row.workspace.Name != "dev" {
		t.Errorf("selected %s/%s, want the new project", row.project.Name, row.workspace.Name)
	}
	view = ansi.Strip(m.render())
	if !strings.Contains(view, "store") || !strings.Contains(view, "added project store (/abs//home/me/code/shop)  (m: more)") {
		t.Errorf("after add:\n%s", view)
	}
	if !strings.Contains(m.message, "warning: project app is registered at the same path") {
		t.Errorf("message = %q", m.message)
	}
}

func TestAddProjectFormErrorsAndEmptyWorkspace(t *testing.T) {
	m, pm := projectModel(t)
	press(m, char('n'))
	pm.err = errors.New(`project "shop" already exists`)
	m.Update(press(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})())
	if m.projForm == nil || !strings.Contains(ansi.Strip(m.render()), `project "shop" already exists`) {
		t.Fatal("error not shown in the form")
	}
	pm.err = nil
	press(m, keyTab, keyTab)
	clearField(m) // no workspace
	m.Update(press(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})())
	if m.projForm != nil {
		t.Fatalf("form error: %s", m.projForm.err)
	}
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "(no workspaces)") || !strings.Contains(view, "This project has no workspaces yet") || !strings.Contains(view, "/home/me/.config/devdock/config.yaml") {
		t.Errorf("project without workspaces:\n%s", view)
	}
	press(m, char('s'))
	if !m.messageIsErr || !strings.Contains(m.message, "project shop has no workspaces yet") {
		t.Errorf("start on an empty project: %q", m.message)
	}
	press(m, char('n'))
	press(m, keyFor("esc"))
	if m.projForm != nil || len(pm.added) != 1 {
		t.Error("esc should cancel")
	}
}

func TestRemoveProject(t *testing.T) {
	m, pm := projectModel(t)
	pm.closed = 2
	press(m, keyDown, keyDown) // lib/dev
	press(m, char('D'))
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "Remove project lib?") || !strings.Contains(view, "are not touched") {
		t.Fatalf("confirm:\n%s", view)
	}
	run(t, m, press(m, char('y')))
	if len(m.rows) != 2 {
		t.Errorf("rows = %+v", m.rows)
	}
	for _, r := range m.rows {
		if r.project.Name == "lib" {
			t.Error("lib still listed")
		}
	}
	if !strings.Contains(m.message, "removed project lib; its files were not touched, and its 2 closed task(s) stay in the history") {
		t.Errorf("message = %q", m.message)
	}

	// A refused removal keeps the project.
	pm.err = errors.New("project app has running processes (dev/web); stop them first")
	press(m, char('D'))
	run(t, m, press(m, char('y')))
	if !m.messageIsErr || !strings.Contains(m.message, "running processes") || len(m.rows) != 2 {
		t.Errorf("refused: %q %d rows", m.message, len(m.rows))
	}
	press(m, char('D'), char('n'))
	if m.confirm != nil {
		t.Error("n should cancel")
	}
}

func TestNoProjects(t *testing.T) {
	svc := &fakeService{sub: fakeSub{ch: make(chan domain.ProcessEvent, 1)}}
	m := newModel(context.Background(), svc, nil, svc.sub)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	view := ansi.Strip(m.render())
	for _, want := range []string{"No projects yet.", "Press n to add one.", "Press n to add your first project."} {
		if !strings.Contains(view, want) {
			t.Errorf("missing %q:\n%s", want, view)
		}
	}
	press(m, char('s'), char('x'), char('D'), keyEnter, keyDown, keyFor("pgup"))
	press(m, char('n'))
	if !strings.Contains(m.message, "adding projects is not available") {
		t.Errorf("without a manager: %q", m.message)
	}
}
