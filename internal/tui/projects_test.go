package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/agent"
	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// fakeProjects adds and removes projects in memory.
type fakeProjects struct {
	list   []domain.Project
	added  []app.NewProject
	err    error
	closed int

	calls       []string
	tools       []string // installed workspace tools
	restart     bool
	spec        app.ProcessSpec
	comments    bool
	suggestions []app.ProcessSuggestion
	agent       app.AgentSpec
	// conversations are what Conversations returns, with convErr.
	conversations []app.Conversation
	convErr       error
}

func (f *fakeProjects) Conversations(_ context.Context, project, ws, agent string) ([]app.Conversation, error) {
	f.record("conversations " + project + "/" + ws + "/" + agent)
	return f.conversations, f.convErr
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

func (f *fakeProjects) record(call string) { f.calls = append(f.calls, call) }

// changeWorkspace applies change to one workspace.
func (f *fakeProjects) changeWorkspace(project, ws string, change func(w *domain.Workspace)) {
	f.list = slices.Clone(f.list)
	for i, p := range f.list {
		if p.Name != project {
			continue
		}
		p.Workspaces = slices.Clone(p.Workspaces)
		for j := range p.Workspaces {
			if p.Workspaces[j].Name == ws {
				change(&p.Workspaces[j])
			}
		}
		f.list[i] = p
	}
}

func (f *fakeProjects) AddWorkspace(_ context.Context, project string, w app.NewWorkspace) error {
	if f.err != nil {
		return f.err
	}
	call := fmt.Sprintf("add workspace %s/%s agent=%v shell=%s", project, w.Name, !w.NoAgent, w.Shell)
	if len(w.Tools) > 0 {
		call += " tools=" + strings.Join(w.Tools, ",")
	}
	f.record(call)
	f.list = slices.Clone(f.list)
	for i, p := range f.list {
		if p.Name == project {
			p.Workspaces = append(slices.Clone(p.Workspaces), domain.Workspace{Name: w.Name,
				Processes: []domain.ProcessDefinition{{Name: "shell", Mode: domain.ModeInteractive}}})
			f.list[i] = p
		}
	}
	return nil
}

func (f *fakeProjects) RemoveWorkspace(_ context.Context, project, ws string) error {
	if f.err != nil {
		return f.err
	}
	f.record("remove workspace " + project + "/" + ws)
	f.list = slices.Clone(f.list)
	for i, p := range f.list {
		if p.Name == project {
			p.Workspaces = slices.DeleteFunc(slices.Clone(p.Workspaces), func(w domain.Workspace) bool { return w.Name == ws })
			f.list[i] = p
		}
	}
	return nil
}

func (f *fakeProjects) SaveProcess(_ context.Context, project, ws, original string, p app.ProcessSpec) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	f.record(fmt.Sprintf("save %s/%s %q: %s mode=%s cmd=%q dir=%q env=%v auto=%v", project, ws, original, p.Name, p.Mode,
		append([]string{p.Executable}, p.Args...), p.WorkingDir, p.Env, p.AutoStart))
	if p.NoColor {
		f.calls[len(f.calls)-1] += " nocolor"
	}
	def := domain.ProcessDefinition{Name: p.Name, Mode: p.Mode, Executable: p.Executable, Args: p.Args, AutoStart: p.AutoStart}
	f.changeWorkspace(project, ws, func(w *domain.Workspace) {
		w.Processes = slices.Clone(w.Processes)
		if i := slices.IndexFunc(w.Processes, func(d domain.ProcessDefinition) bool { return d.Name == original }); original != "" && i >= 0 {
			w.Processes[i] = def
		} else {
			w.Processes = append(w.Processes, def)
		}
	})
	return f.restart, nil
}

func (f *fakeProjects) RemoveProcess(_ context.Context, project, ws, process string) error {
	if f.err != nil {
		return f.err
	}
	f.record("remove process " + project + "/" + ws + "/" + process)
	f.changeWorkspace(project, ws, func(w *domain.Workspace) {
		w.Processes = slices.DeleteFunc(slices.Clone(w.Processes), func(d domain.ProcessDefinition) bool { return d.Name == process })
	})
	return nil
}

func (f *fakeProjects) Process(project, ws, process string) (app.ProcessSpec, bool, error) {
	return f.spec, f.comments, nil
}

func (f *fakeProjects) Suggestions(project, ws string) []app.ProcessSuggestion { return f.suggestions }

func (f *fakeProjects) SaveAgent(_ context.Context, project, ws, original string, a app.AgentSpec) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	call := fmt.Sprintf("save agent %s/%s %q: %s %s %s tools=%q budget=%g model=%q auto=%v", project, ws, original, a.Name, a.Mode,
		a.PermissionMode, a.AllowedTools, a.MaxBudgetUSD, a.Model, a.AutoStart)
	if a.ProviderAgent != "" {
		call += fmt.Sprintf(" agent=%q", a.ProviderAgent)
	}
	for _, k := range slices.Sorted(maps.Keys(a.Env)) {
		call += fmt.Sprintf(" env:%s=%q", k, a.Env[k])
	}
	f.record(call)
	def := a.Definition()
	f.changeWorkspace(project, ws, func(w *domain.Workspace) {
		w.Agents = slices.Clone(w.Agents)
		if i := slices.IndexFunc(w.Agents, func(d domain.AgentDefinition) bool { return d.Name == original }); original != "" && i >= 0 {
			w.Agents[i] = def
		} else {
			w.Agents = append(w.Agents, def)
		}
	})
	return f.restart, nil
}

func (f *fakeProjects) RemoveAgent(_ context.Context, project, ws, agent string) error {
	if f.err != nil {
		return f.err
	}
	f.record("remove agent " + project + "/" + ws + "/" + agent)
	f.changeWorkspace(project, ws, func(w *domain.Workspace) {
		w.Agents = slices.DeleteFunc(slices.Clone(w.Agents), func(d domain.AgentDefinition) bool { return d.Name == agent })
	})
	return nil
}

func (f *fakeProjects) Agent(project, ws, agent string) (app.AgentSpec, bool, error) {
	return f.agent, f.comments, nil
}

// AgentRisks mimics a provider: acceptEdits and plain Bash need confirming.
func (f *fakeProjects) AgentRisks(a app.AgentSpec) []domain.AgentRisk {
	var risks []domain.AgentRisk
	if a.PermissionMode == "acceptEdits" {
		risks = append(risks, domain.AgentRisk{Message: "acceptEdits: edits without asking", Confirm: true})
	}
	if slices.Contains(a.AllowedTools, "Bash") {
		risks = append(risks, domain.AgentRisk{Message: "Bash without limits", High: true, Confirm: true})
	}
	if a.Mode == domain.ModeHeadless && a.MaxBudgetUSD == 0 {
		risks = append(risks, domain.AgentRisk{Message: "no budget"})
	}
	return risks
}

func (f *fakeProjects) AgentProviders() []string { return []string{"claude"} }

func (f *fakeProjects) InstalledTools() []string { return f.tools }

func (f *fakeProjects) AgentProviderInfo(provider string) app.ProviderInfo {
	if p, ok := agent.Providers()[provider]; ok {
		return p.Info()
	}
	return app.ProviderInfo{}
}

func projectModel(t *testing.T) (*model, *fakeProjects) {
	t.Helper()
	m := newTestModel(t, &fakeService{})
	pm := &fakeProjects{list: testProjects}
	m.projectMgr, m.workDir, m.shell, m.configPath = pm, "/home/me/code/shop", "zsh", "/home/me/.config/londok/config.yaml"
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
	if view := ansi.Strip(m.render()); !strings.Contains(view, "p  project") || !strings.Contains(view, "w  workspace in app") || !strings.Contains(view, "r  process in app/dev") {
		t.Fatalf("add menu:\n%s", view)
	}
	press(m, char('p'))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Add project", "Name", "shop", "Path", "/home/me/code/shop", "Workspace", "dev", "enter next/save"} {
		if !strings.Contains(view, want) {
			t.Errorf("form missing %q:\n%s", want, view)
		}
	}
	// The name and path are prefilled from where Londok was opened.
	clearField(m)
	typeInto(m, "store")
	press(m, keyEnter, keyEnter) // to workspace
	cmd := press(m, keyEnter)    // saves on the last field
	m.Update(cmd())
	if m.cform != nil {
		t.Fatalf("form still open: %q", m.cform.(*projectForm).err)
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
	press(m, char('n'), char('p'))
	pm.err = errors.New(`project "shop" already exists`)
	m.Update(press(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})())
	if m.cform == nil || !strings.Contains(ansi.Strip(m.render()), `project "shop" already exists`) {
		t.Fatal("error not shown in the form")
	}
	pm.err = nil
	press(m, keyTab, keyTab)
	clearField(m) // no workspace
	m.Update(press(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})())
	if m.cform != nil {
		t.Fatalf("form error: %s", m.cform.(*projectForm).err)
	}
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "(no workspaces)") || !strings.Contains(view, "No workspaces yet; press n, then w.") {
		t.Errorf("project without workspaces:\n%s", view)
	}
	press(m, char('s'))
	if !m.messageIsErr || !strings.Contains(m.message, "project shop has no workspaces yet") {
		t.Errorf("start on an empty project: %q", m.message)
	}
	press(m, char('n'), char('p'))
	press(m, keyFor("esc"))
	if m.cform != nil || len(pm.added) != 1 {
		t.Error("esc should cancel")
	}
}

func TestRemoveProject(t *testing.T) {
	m, pm := projectModel(t)
	pm.closed = 2
	press(m, keyDown, keyDown) // lib/dev
	press(m, char('D'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "w  workspace lib/dev") || !strings.Contains(view, "p  project lib") || strings.Contains(view, "r  process") {
		t.Fatalf("remove menu:\n%s", view)
	}
	press(m, char('p'))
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
	press(m, char('D'), char('p'))
	run(t, m, press(m, char('y')))
	if !m.messageIsErr || !strings.Contains(m.message, "running processes") || len(m.rows) != 2 {
		t.Errorf("refused: %q %d rows", m.message, len(m.rows))
	}
	press(m, char('D'), char('p'), char('n'))
	if m.confirm != nil {
		t.Error("n should cancel")
	}
}

func TestNoProjects(t *testing.T) {
	svc := &fakeService{sub: fakeSub{ch: make(chan domain.ProcessEvent, 1)}}
	m := newModel(context.Background(), svc, nil, svc.sub)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	view := ansi.Strip(m.render())
	for _, want := range []string{"No projects yet.", "Press n to add one.", "Press n to add your first project"} {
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
