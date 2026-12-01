package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

func TestAddAgentForm(t *testing.T) {
	m, pm := projectModel(t)
	press(m, char('n'))
	if !strings.Contains(ansi.Strip(m.render()), "a  agent in app/dev") {
		t.Fatalf("menu:\n%s", ansi.Strip(m.render()))
	}
	openForm(t, m, press(m, char('a')))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Add agent to app/dev", "interactive", "manual", "asks before every action", "Tools are allowed without asking", "Auto start"} {
		if !strings.Contains(view, want) {
			t.Errorf("form missing %q:\n%s", want, view)
		}
	}
	typeInto(m, "fixer")
	press(m, keyTab, keyTab, keyFor("right")) // mode: headless
	view = ansi.Strip(m.render())
	if !strings.Contains(view, "headless") || !strings.Contains(view, "Budget (USD)") || strings.Contains(view, "Auto start") {
		t.Errorf("headless fields:\n%s", view)
	}
	f := m.cform.(*agentForm)
	if f.budget.Value() != defaultBudget {
		t.Errorf("default budget = %q", f.budget.Value())
	}
	f.tools.SetValue("Read, Grep ,Edit")
	saveForm(t, m)
	if m.cform != nil {
		t.Fatalf("form open: %q %v", f.err, f.confirming)
	}
	want := `save agent app/dev "": fixer headless manual tools=["Read" "Grep" "Edit"] budget=1 model="" auto=false`
	if got := strings.Join(pm.calls, ";"); got != want {
		t.Errorf("calls = %q\nwant    %q", got, want)
	}
	if m.subject != paneAgents && m.message != "added agent fixer" {
		t.Errorf("message = %q", m.message)
	}
}

// The agent form edits the agent's env, one KEY=VALUE per line.
func TestAgentFormEnv(t *testing.T) {
	proc := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	m := newTestModel(t, &fakeService{statuses: []domain.ProcessStatus{proc}})
	pm := &fakeProjects{list: testProjects, agent: app.AgentSpec{Name: "claude", Provider: "claude", Mode: domain.ModeInteractive,
		PermissionMode: "manual", Env: map[string]string{"CLAUDE_CONFIG_DIR": "/home/me/.claude-personal"}}}
	m.projectMgr = pm
	press(m, keyDown, keyDown, char('3'))
	openForm(t, m, press(m, char('e')))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "CLAUDE_CONFIG_DIR=/home/me/.claude-personal") {
		t.Fatalf("env not shown:\n%s", view)
	}
	f := m.cform.(*agentForm)
	for f.focus != afEnv {
		press(m, keyTab)
	}
	f.env.CursorEnd()
	press(m, keyFor("enter")) // a new line, not the next field
	typeInto(m, "B=1")
	if f.focus != afEnv || f.env.Value() != "CLAUDE_CONFIG_DIR=/home/me/.claude-personal\nB=1" {
		t.Fatalf("focus %d, env %q", f.focus, f.env.Value())
	}
	f.env.SetValue("NOVALUE")
	saveForm(t, m)
	if len(pm.calls) != 0 || !strings.Contains(f.err, "env line 1: expected KEY=VALUE") {
		t.Fatalf("calls %v, err %q", pm.calls, f.err)
	}
	f.env.SetValue("CLAUDE_CONFIG_DIR=/home/me/.claude-personal\nB=1")
	saveForm(t, m)
	if len(pm.calls) != 1 || !strings.HasSuffix(pm.calls[0], ` env:B="1" env:CLAUDE_CONFIG_DIR="/home/me/.claude-personal"`) {
		t.Errorf("calls = %q", pm.calls)
	}
}

func TestAgentFormConfirmsRisks(t *testing.T) {
	m, pm := projectModel(t)
	press(m, char('n'))
	openForm(t, m, press(m, char('a')))
	typeInto(m, "bot")
	f := m.cform.(*agentForm)
	f.focus = afPermission
	for range 3 { // manual → plan → dontAsk → acceptEdits
		press(m, keyFor("right"))
	}
	f.tools.SetValue("Bash")
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "! acceptEdits: edits without asking") || !strings.Contains(view, "! Bash without limits") {
		t.Errorf("live warnings:\n%s", view)
	}
	saveForm(t, m)
	view = ansi.Strip(m.render())
	if len(pm.calls) != 0 || !strings.Contains(view, "lets the agent do more without asking you") || !strings.Contains(view, "y save anyway") {
		t.Fatalf("no confirmation (%v):\n%s", pm.calls, view)
	}
	press(m, keyFor("esc")) // back to the form, not out of it
	if m.cform == nil || f.confirming != nil {
		t.Fatal("esc should return to the form")
	}
	saveForm(t, m)
	m.Update(press(m, char('y'))())
	if len(pm.calls) != 1 || !strings.Contains(pm.calls[0], "acceptEdits") {
		t.Errorf("calls = %v", pm.calls)
	}
}

func TestEditAgentForm(t *testing.T) {
	proc := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	svc := &fakeService{statuses: []domain.ProcessStatus{proc}, agents: []domain.AgentStatus{{ID: "lib/dev/claude#1", ProcessID: proc.ID,
		Project: "lib", Workspace: "dev", Agent: "claude", Run: 1, State: domain.AgentIdle}}}
	m := newTestModel(t, svc)
	m.Update(agentTickMsg{})
	pm := &fakeProjects{list: testProjects, restart: true, comments: true,
		agent: app.AgentSpec{Name: "claude", Provider: "claude", Mode: domain.ModeInteractive, PermissionMode: "acceptEdits", AllowedTools: []string{"Read"}}}
	m.projectMgr = pm
	press(m, keyDown, keyDown, char('3'))
	openForm(t, m, press(m, char('e')))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Edit agent claude in lib/dev", "acceptEdits", "Read", "comments inside it are dropped"} {
		if !strings.Contains(view, want) {
			t.Errorf("edit form missing %q:\n%s", want, view)
		}
	}
	// acceptEdits was already there: no confirmation for it.
	saveForm(t, m)
	if m.cform != nil {
		t.Fatalf("asked to confirm a risk that was already there: %v", m.cform.(*agentForm).confirming)
	}
	if !strings.Contains(m.message, "its session runs as before") || !strings.Contains(ansi.Strip(m.render()), "changed: restart to apply") {
		t.Errorf("restart marker (%q):\n%s", m.message, ansi.Strip(m.render()))
	}
	press(m, char('D'))
	if !strings.Contains(ansi.Strip(m.render()), "a  agent claude") {
		t.Fatalf("remove menu:\n%s", ansi.Strip(m.render()))
	}
	press(m, char('a'))
	run(t, m, press(m, char('y')))
	if got := pm.calls[len(pm.calls)-1]; got != "remove agent lib/dev/claude" {
		t.Errorf("calls = %v", pm.calls)
	}
}

type fakeNotifier struct {
	got []string
	err error
}

func (f *fakeNotifier) Notify(_ context.Context, title, body string) error {
	f.got = append(f.got, title+": "+body)
	return f.err
}

// collect runs a command and, for a batch, the commands in it, returning their messages.
func collect(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if b, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range b {
			out = append(out, collect(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func TestNotifications(t *testing.T) {
	svc := &fakeService{}
	m := newTestModel(t, svc)
	n := &fakeNotifier{}
	m.notifier, m.notify = n, "both"
	waiting := domain.AgentStatus{ID: "lib/dev/claude#1", Project: "lib", Workspace: "dev", Agent: "claude", State: domain.AgentWaitingForInput, Detail: "Bash needs permission"}

	// In front: the bell rings, no desktop notification.
	svc.agents = []domain.AgentStatus{waiting}
	msgs := collect(m.refreshAgents())
	if !hasBell(msgs) || len(n.got) != 0 {
		t.Errorf("focused: bell=%v desktop=%v", hasBell(msgs), n.got)
	}
	// The same state again: nothing.
	if msgs := collect(m.refreshAgents()); len(msgs) != 0 {
		t.Errorf("repeated: %v", msgs)
	}
	// Away: a desktop notification too.
	m.Update(tea.BlurMsg{})
	svc.agents = []domain.AgentStatus{{ID: waiting.ID, Project: "lib", Workspace: "dev", Agent: "claude", State: domain.AgentWorking}}
	collect(m.refreshAgents())
	svc.agents = []domain.AgentStatus{waiting}
	collect(m.refreshAgents())
	if len(n.got) != 1 || n.got[0] != "Londok: claude is waiting for input: lib/dev: Bash needs permission" {
		t.Errorf("desktop = %v", n.got)
	}
	// A headless session ends.
	headless := domain.AgentStatus{ID: "lib/dev/bot#1", Project: "lib", Workspace: "dev", Agent: "bot", Mode: domain.ModeHeadless, TaskID: 3, State: domain.AgentWorking}
	svc.agents = []domain.AgentStatus{headless}
	collect(m.refreshAgents())
	headless.State = domain.AgentCompleted
	svc.agents = []domain.AgentStatus{headless}
	collect(m.refreshAgents())
	if len(n.got) != 2 || !strings.Contains(n.got[1], "bot completed: lib/dev · T3: review the work") {
		t.Errorf("headless = %v", n.got)
	}
	// A crash, but not a requested stop. (handleEvent returns the notice;
	// Update would also wait for the next event.)
	web := running("app", "dev", "web", 1, domain.ModeManaged)
	m.handleEvent(domain.ProcessEvent{Type: domain.EventState, ID: web.ID, Status: web})
	crashed := web
	crashed.State, crashed.ExitCode = domain.StateFailed, new(int)
	*crashed.ExitCode = 2
	collect(m.handleEvent(domain.ProcessEvent{Type: domain.EventState, ID: web.ID, Status: crashed}))
	if len(n.got) != 3 || n.got[2] != "Londok: web crashed: app/dev: exit 2" {
		t.Errorf("crash = %v", n.got)
	}
	stopped := running("app", "dev", "web", 2, domain.ModeManaged)
	m.handleEvent(domain.ProcessEvent{Type: domain.EventState, ID: stopped.ID, Status: stopped})
	stopped.State, stopped.StopRequested = domain.StateFailed, true
	collect(m.handleEvent(domain.ProcessEvent{Type: domain.EventState, ID: stopped.ID, Status: stopped}))
	if len(n.got) != 3 {
		t.Errorf("a requested stop notified: %v", n.got)
	}
	// A failing notifier is turned off, with a message.
	n.err = errors.New("notify-send is not installed")
	m.Update(m.alert("x", "y")())
	for _, msg := range collect(m.alert("x", "y")) {
		m.Update(msg)
	}
	if !m.notifyBroken || !strings.Contains(m.message, "desktop notifications are off: notify-send is not installed") {
		t.Errorf("broken notifier: %v %q", m.notifyBroken, m.message)
	}
	m.notify = "off"
	if cmd := m.alert("x", "y"); collect(cmd) != nil {
		t.Error("off should be silent")
	}
}

func hasBell(msgs []tea.Msg) bool {
	for _, msg := range msgs {
		if r, ok := msg.(tea.RawMsg); ok && r.Msg == "\a" {
			return true
		}
	}
	return false
}

func click(x, y int) tea.MouseClickMsg {
	return tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}
}

func TestMouse(t *testing.T) {
	web := running("app", "dev", "web", 1, domain.ModeManaged)
	var lines []domain.LogLine
	for i := range 200 {
		lines = append(lines, domain.LogLine{Text: "line " + strings.Repeat("x", i%3)})
	}
	svc := &fakeService{statuses: []domain.ProcessStatus{web}, logs: map[domain.ProcessID][]domain.LogLine{web.ID: lines}}
	m := newTestModel(t, svc) // 120x40
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	g := m.geometry()

	// Projects pane: row 2 of its content is app/ci (line 0 heading app).
	m.Update(click(4, 1+1+2))
	if m.wsCursor != 1 || m.focus != paneWorkspaces {
		t.Errorf("click on app/ci: cursor %d focus %d", m.wsCursor, m.focus)
	}
	// The heading folds the project.
	m.Update(click(4, 2))
	if !m.rows[0].collapsed {
		t.Errorf("click on the heading did not fold: %+v", m.rows[0])
	}
	m.Update(click(4, 2))
	m.Update(click(4, 2)) // a double click unfolds
	if m.rows[0].collapsed {
		t.Error("double click did not unfold")
	}
	m.wsCursor = 0
	m.loadLogs()

	// Processes pane: second row is shell; a double click starts it.
	procTop := 1 + g.heights[paneWorkspaces]
	m.Update(click(4, procTop+1+1))
	if m.focus != paneProcesses || m.procCursor != 1 {
		t.Errorf("click on shell: focus %d cursor %d", m.focus, m.procCursor)
	}
	// The panes stay put when the focus moves: the same spot is shell.
	if g2 := m.geometry(); g2.heights != g.heights {
		t.Errorf("pane heights moved with the focus: %v, were %v", g2.heights, g)
	}
	_, cmd := m.Update(click(4, procTop+1+1))
	if cmd == nil {
		t.Fatal("double click did nothing")
	}
	m.Update(cmd())
	if got := svc.called(); got != "start app/dev/shell 80x36" {
		t.Errorf("calls = %q", got)
	}
	m.procCursor = 0
	m.loadLogs()

	// The wheel over the main pane scrolls the output.
	m.Update(tea.MouseWheelMsg{X: g.leftW + 10, Y: 10, Button: tea.MouseWheelUp})
	if m.cell().logScroll != 3 {
		t.Errorf("wheel up: scroll %d", m.cell().logScroll)
	}
	m.Update(tea.MouseWheelMsg{X: g.leftW + 10, Y: 10, Button: tea.MouseWheelDown})
	if m.cell().logScroll != 0 {
		t.Errorf("wheel down: scroll %d", m.cell().logScroll)
	}
	// The Info tab, at the right of the main pane's border.
	m.Update(click(g.leftW+g.mainW-4, 1))
	if !m.cell().showInfo {
		t.Error("click on Info did not switch")
	}
	m.Update(click(g.leftW+g.mainW-10, 1))
	if m.cell().showInfo {
		t.Error("click on Output did not switch")
	}
	// Header tabs switch views.
	tasksX := len(" ◆ londok ") + 1 + len(" Workspaces ") + 1
	m.Update(click(tasksX, 0))
	if m.view != viewTasks {
		t.Errorf("click on Tasks: view %d", m.view)
	}
	// A popup takes the wheel; a form ignores the mouse.
	m.view = viewWorkspaces
	press(m, char('?'))
	m.Update(tea.MouseWheelMsg{X: 50, Y: 10, Button: tea.MouseWheelDown})
	if m.popup == nil || m.popup.scroll != 1 {
		t.Errorf("popup wheel: %+v", m.popup)
	}
}

func TestMouseInTaskView(t *testing.T) {
	m := taskModel(t, &fakeTasks{list: sampleTasks()})
	m.now = func() time.Time { return time.Unix(0, 0) }
	m.Update(click(3, 2+1))
	if m.taskCursor != 1 {
		t.Errorf("cursor = %d", m.taskCursor)
	}
	m.Update(tea.MouseWheelMsg{X: 3, Y: 5, Button: tea.MouseWheelUp})
	if m.taskCursor != 0 {
		t.Errorf("wheel: cursor = %d", m.taskCursor)
	}
}

func TestMouseMode(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	if v := m.View(); v.MouseMode != tea.MouseModeNone || !v.ReportFocus {
		t.Errorf("mouse off: %v %v", v.MouseMode, v.ReportFocus)
	}
	m.mouse = true
	if v := m.View(); v.MouseMode != tea.MouseModeCellMotion {
		t.Errorf("mouse on: %v", v.MouseMode)
	}
}

func TestThemeSetting(t *testing.T) {
	t.Cleanup(func() { applyTheme(true) })
	m := newTestModel(t, &fakeService{})
	m.theme = "dark"
	m.Update(tea.BackgroundColorMsg{Color: colorBase}) // whatever the terminal says
	applyTheme(true)
	m.Update(tea.BackgroundColorMsg{Color: lightPalette.base})
	if colorAccent != darkPalette.accent {
		t.Error("a fixed dark theme followed the terminal")
	}
	if darkPalette.accent != lightPalette.accent && !strings.HasPrefix(ansi.Strip(logo()), " ◆ londok") {
		t.Errorf("logo = %q", ansi.Strip(logo()))
	}
}

// Before the terminal's size is known nothing is drawn, so no frame shows a
// layout for a guessed size.
func TestNoFrameBeforeSize(t *testing.T) {
	svc := &fakeService{}
	svc.sub = fakeSub{ch: make(chan domain.ProcessEvent, 1)}
	m := newModel(context.Background(), svc, testProjects, svc.sub)
	if v := m.View(); v.Content != "" || !v.AltScreen {
		t.Errorf("drew %q before the first WindowSizeMsg", v.Content)
	}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	if v := m.View(); !strings.Contains(v.Content, "Workspaces") {
		t.Error("nothing drawn once the size is known")
	}
}

func TestAgentFormProviderOptions(t *testing.T) {
	m, pm := projectModel(t)
	press(m, char('n'))
	openForm(t, m, press(m, char('a')))
	typeInto(m, "oc")
	f := m.cform.(*agentForm)
	f.providers = []string{"claude", "opencode"}
	f.focus = afPermission
	press(m, keyFor("right")) // plan, a Claude mode
	f.focus = afProvider
	press(m, keyFor("right"))
	view := ansi.Strip(m.render())
	for _, want := range []string{"opencode", "Agent", "build (the default)", "ask", "asks before edits", "required: provider/model", "none: edit, bash(git status*)"} {
		if !strings.Contains(view, want) {
			t.Errorf("opencode form missing %q:\n%s", want, view)
		}
	}
	f.focus = afMode
	press(m, keyFor("right")) // headless: opencode has no budget
	if view := ansi.Strip(m.render()); strings.Contains(view, "Budget (USD)") || f.budget.Value() != "" {
		t.Errorf("budget offered for opencode:\n%s", view)
	}
	f.agent.SetValue("plan")
	f.model.SetValue("opencode/free")
	saveForm(t, m)
	if len(pm.calls) != 1 || !strings.Contains(pm.calls[0], "oc headless ask") || !strings.Contains(pm.calls[0], `agent="plan"`) {
		t.Errorf("calls = %q (form error %q)", pm.calls, f.err)
	}
	// Back to Claude: its own modes, and no agent field.
	m, _ = projectModel(t)
	press(m, char('n'))
	openForm(t, m, press(m, char('a')))
	f = m.cform.(*agentForm)
	f.providers = []string{"claude", "opencode"}
	f.focus = afProvider
	press(m, keyFor("right"), keyFor("right"))
	if view := ansi.Strip(m.render()); strings.Contains(view, "Agent ") || !strings.Contains(view, "manual") {
		t.Errorf("claude form:\n%s", view)
	}
}
