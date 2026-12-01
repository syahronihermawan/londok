package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

var ctrlS = tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}

// openForm runs the command that prepares a form and delivers it.
func openForm(t *testing.T, m *model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		if m.cform == nil {
			t.Fatalf("no form opened; message %q", m.message)
		}
		return
	}
	m.Update(cmd())
	if m.cform == nil {
		t.Fatalf("no form opened; message %q", m.message)
	}
}

func saveForm(t *testing.T, m *model) {
	t.Helper()
	cmd := press(m, ctrlS)
	if cmd == nil {
		return // refused in the form
	}
	m.Update(cmd())
}

func TestAddWorkspaceForm(t *testing.T) {
	m, pm := projectModel(t)
	press(m, char('n'), char('w'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "Add workspace to app") || !strings.Contains(view, "Claude agent") {
		t.Fatalf("form:\n%s", view)
	}
	typeInto(m, "ci")
	press(m, keyTab, keyFor("right")) // no agent
	saveForm(t, m)
	if m.cform != nil {
		t.Fatalf("form open: %s", m.cform.(*workspaceForm).err)
	}
	if got := strings.Join(pm.calls, ";"); got != "add workspace app/ci agent=false shell=zsh" {
		t.Errorf("calls = %q", got)
	}
	if row, _ := m.selectedRow(); row.project.Name != "app" || row.workspace.Name != "ci" {
		t.Errorf("selected %s/%s", row.project.Name, row.workspace.Name)
	}
}

// Installed tools are offered, checked; unchecking one leaves it out.
func TestAddWorkspaceFormTools(t *testing.T) {
	m, pm := projectModel(t)
	pm.tools = []string{"nvim", "lazygit"}
	press(m, char('n'), char('w'))
	view := ansi.Strip(m.render())
	for _, want := range []string{"nvim", "lazygit", "Installed tools are added as interactive processes"} {
		if !strings.Contains(view, want) {
			t.Errorf("form missing %q:\n%s", want, view)
		}
	}
	typeInto(m, "review")
	press(m, keyTab, keyTab, keyTab, keyFor("right")) // lazygit: no
	saveForm(t, m)
	if got := strings.Join(pm.calls, ";"); got != "add workspace app/review agent=true shell=zsh tools=nvim" {
		t.Errorf("calls = %q", got)
	}
}

func TestAddProcessFromSuggestion(t *testing.T) {
	m, pm := projectModel(t)
	pm.suggestions = []app.ProcessSuggestion{
		{Spec: app.ProcessSpec{Name: "dev", Mode: domain.ModeManaged, Executable: "pnpm", Args: []string{"run", "dev"}}, Source: "package.json", Detail: "vite --port 5007"},
		{Spec: app.ProcessSpec{Name: "test", Mode: domain.ModeManaged, Executable: "pnpm", Args: []string{"run", "test"}}, Source: "package.json", Detail: "vitest run"},
	}
	press(m, char('n'))
	openForm(t, m, press(m, char('r')))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Add process to app/dev", "(none: type your own)", "0/2", "Auto start", "no", "not through a shell"} {
		if !strings.Contains(view, want) {
			t.Errorf("form missing %q:\n%s", want, view)
		}
	}
	press(m, keyFor("right"))
	view = ansi.Strip(m.render())
	for _, want := range []string{"pnpm run dev", "package.json: vite --port 5007", "1/2"} {
		if !strings.Contains(view, want) {
			t.Errorf("suggestion missing %q:\n%s", want, view)
		}
	}
	// To the env field: name, command, mode, working dir, env.
	press(m, keyTab, keyTab, keyTab, keyTab, keyTab)
	typeInto(m, "PORT=5007")
	saveForm(t, m)
	if m.cform != nil {
		t.Fatalf("form open: %s", m.cform.(*processForm).err)
	}
	want := `save app/dev "": dev mode=managed cmd=["pnpm" "run" "dev"] dir="" env=map[PORT:5007] auto=false`
	if got := strings.Join(pm.calls, ";"); got != want {
		t.Errorf("calls = %q\nwant    %q", got, want)
	}
	if _, e, _, _ := m.selectedProcess(); e.Name != "dev" {
		t.Errorf("selected %q", e.Name)
	}
	if m.message != "added process dev; press enter to start it" {
		t.Errorf("message = %q", m.message)
	}
}

func TestProcessFormChecks(t *testing.T) {
	m, pm := projectModel(t)
	press(m, char('n'))
	openForm(t, m, press(m, char('r'))) // no suggestions: the name is focused
	typeInto(m, "build")
	press(m, keyTab)
	typeInto(m, "pnpm build && pnpm preview")
	if view := ansi.Strip(m.render()); !strings.Contains(view, "&& (run the next command) mean nothing without a shell") ||
		!strings.Contains(view, "bash -c 'pnpm build && pnpm preview'") {
		t.Errorf("no shell hint:\n%s", view)
	}
	press(m, keyFor("end"))
	typeInto(m, ` "x`)
	saveForm(t, m)
	f := m.cform.(*processForm)
	if !strings.Contains(f.err, "command: the command has an unclosed quote") || len(pm.calls) != 0 {
		t.Errorf("unclosed quote: %q %v", f.err, pm.calls)
	}
	f.command.SetValue("make build")
	f.env.SetValue("NOEQUALS")
	saveForm(t, m)
	if !strings.Contains(f.err, "env line 1: expected KEY=VALUE") {
		t.Errorf("env: %q", f.err)
	}
	f.env.SetValue("")
	// Mode and auto start are chosen with ←/→.
	f.focus = pfMode
	press(m, keyFor("right"))
	f.focus = pfAutoStart
	press(m, keyFor("right"))
	saveForm(t, m)
	if got := strings.Join(pm.calls, ";"); got != `save app/dev "": build mode=interactive cmd=["make" "build"] dir="" env=map[] auto=true` {
		t.Errorf("calls = %q", got)
	}
}

func TestEditProcess(t *testing.T) {
	svc := &fakeService{statuses: []domain.ProcessStatus{running("app", "dev", "web", 1, domain.ModeManaged)}}
	m := newTestModel(t, svc)
	pm := &fakeProjects{list: testProjects, comments: true, restart: true,
		spec: app.ProcessSpec{Name: "web", Mode: domain.ModeManaged, Executable: "pnpm", Args: []string{"run", "dev"},
			WorkingDir: "web", Env: map[string]string{"A": "1"}, AutoStart: true, NoColor: true}}
	m.projectMgr = pm
	press(m, keyTab) // web
	openForm(t, m, press(m, char('e')))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Edit process web in app/dev", "pnpm run dev", "web", "A=1", "yes", "comments inside it are dropped", "Color          no"} {
		if !strings.Contains(view, want) {
			t.Errorf("edit form missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Suggestion") {
		t.Error("suggestions offered when editing")
	}
	press(m, keyTab)
	typeInto(m, " --host")
	saveForm(t, m)
	if got := strings.Join(pm.calls, ";"); got != `save app/dev "web": web mode=managed cmd=["pnpm" "run" "dev" "--host"] dir="web" env=map[A:1] auto=true nocolor` {
		t.Errorf("calls = %q", got)
	}
	if view := ansi.Strip(m.render()); !strings.Contains(view, "changed: restart to apply") || !strings.Contains(m.message, "still running as before") {
		t.Errorf("no restart marker (%q):\n%s", m.message, view)
	}
	// The marker belongs to that run only.
	next := running("app", "dev", "web", 2, domain.ModeManaged)
	m.Update(eventMsg(domain.ProcessEvent{Type: domain.EventState, ID: next.ID, Status: next}))
	if strings.Contains(ansi.Strip(m.render()), "changed: restart to apply") {
		t.Error("the marker outlived the run")
	}
}

func TestRemoveProcessAndWorkspace(t *testing.T) {
	m, pm := projectModel(t)
	press(m, keyTab) // app/dev web
	press(m, char('D'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "r  process web") {
		t.Fatalf("menu:\n%s", view)
	}
	press(m, char('r'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "Remove process web from app/dev?") {
		t.Fatalf("confirm:\n%s", view)
	}
	run(t, m, press(m, char('y')))
	press(m, char('D'), char('w'))
	run(t, m, press(m, char('y')))
	if got := strings.Join(pm.calls, ";"); got != "remove process app/dev/web;remove workspace app/dev" {
		t.Errorf("calls = %q", got)
	}
	if row, _ := m.selectedRow(); row.project.Name != "app" || row.workspace.Name != "ci" {
		t.Errorf("selected %s/%s", row.project.Name, row.workspace.Name)
	}
	press(m, char('D'))
	press(m, keyFor("esc"))
	if m.menu != nil || m.confirm != nil {
		t.Error("esc should close the menu")
	}
}

func TestAddWithNoProjectsOpensProjectForm(t *testing.T) {
	svc := &fakeService{sub: fakeSub{ch: make(chan domain.ProcessEvent, 1)}}
	m := newModel(context.Background(), svc, nil, svc.sub)
	m.projectMgr = &fakeProjects{}
	press(m, char('n'))
	if _, ok := m.cform.(*projectForm); !ok || m.menu != nil {
		t.Errorf("form = %T, menu = %v", m.cform, m.menu)
	}
}
