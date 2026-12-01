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

func TestRuntimeInRows(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	web := running("app", "dev", "web", 1, domain.ModeManaged)
	svc := &fakeService{statuses: []domain.ProcessStatus{web}, runtime: map[string]domain.ProcessRuntime{
		"app/dev/web":   {Readiness: domain.RunReady},
		"app/dev/shell": {Readiness: domain.RunWaiting, WaitingFor: []string{"web"}},
		"app/ci/test":   {RestartAt: now.Add(4 * time.Second), Restarts: 1, Reason: "exited with code 1; restarting"},
	}}
	projects := []domain.Project{{Name: "app", Workspaces: []domain.Workspace{
		{Name: "dev", Processes: []domain.ProcessDefinition{
			{Name: "web", Mode: domain.ModeManaged, Ready: domain.ReadyCheck{Port: 3000}, Restart: domain.RestartOnFailure},
			{Name: "shell", Mode: domain.ModeManaged, DependsOn: []string{"web"}},
		}},
		{Name: "ci", Processes: []domain.ProcessDefinition{{Name: "test", Mode: domain.ModeManaged, Restart: domain.RestartAlways}}},
	}}}
	svc.sub = fakeSub{ch: make(chan domain.ProcessEvent, 4)}
	m := newModel(t.Context(), svc, projects, svc.sub)
	m.now = func() time.Time { return now }
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m.Update(agentTickMsg{})
	view := ansi.Strip(m.render())
	if strings.Contains(view, "up 2562047h") {
		t.Error("an unknown start time shows as a huge uptime")
	}
	for _, want := range []string{"● web    running  ready", "◐ shell  waiting for web"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	press(m, char('i'))
	view = ansi.Strip(m.render())
	for _, want := range []string{"Ready when  port 3000 (within 30s)", "Restart     on-failure"} {
		if !strings.Contains(view, want) {
			t.Errorf("info missing %q:\n%s", want, view)
		}
	}
	press(m, char('i'), keyDown) // app/ci
	if view := ansi.Strip(m.render()); !strings.Contains(view, "↻ test  restarting in 4s (2/5)") {
		t.Errorf("restarting row missing:\n%s", view)
	}
	// d cancels a pending restart.
	press(m, keyTab, char('d'))
	if !strings.Contains(svc.called(), "cancel restart app/ci/test") || m.message != "cancelled the restart of test" {
		t.Errorf("calls %q message %q", svc.called(), m.message)
	}
}

func TestStartAsksForDependencies(t *testing.T) {
	svc := &fakeService{needDeps: []string{"db", "cache"}}
	m := newTestModel(t, svc)
	press(m, keyTab) // web
	m.Update(press(m, keyEnter)())
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "Start db, cache too?") || !strings.Contains(view, "web depends on db, cache, which are not running") {
		t.Fatalf("no question:\n%s", view)
	}
	run(t, m, press(m, char('y')))
	if got := svc.called(); got != "start app/dev/web 80x36 with dependencies" {
		t.Errorf("calls = %q", got)
	}
}

func TestGaveUpNotifies(t *testing.T) {
	svc := &fakeService{runtime: map[string]domain.ProcessRuntime{"app/dev/web": {Restarts: 1}}}
	m := newTestModel(t, svc)
	n := &fakeNotifier{}
	m.notifier, m.notify, m.focused = n, "both", false
	collect(m.refreshRuntime())
	svc.runtime["app/dev/web"] = domain.ProcessRuntime{GaveUp: true, Restarts: 5, Reason: "exited with code 1; gave up after 5 restarts in 10m0s"}
	collect(m.refreshRuntime())
	collect(m.refreshRuntime()) // once only
	if len(n.got) != 1 || n.got[0] != "Londok: web keeps failing: app/dev/web: exited with code 1; gave up after 5 restarts in 10m0s" {
		t.Errorf("notified = %v", n.got)
	}
	// A crash of a process that restarts only rings the bell.
	m.projects[0].Workspaces[0].Processes[0].Restart = domain.RestartOnFailure
	web := running("app", "dev", "web", 1, domain.ModeManaged)
	m.handleEvent(domain.ProcessEvent{Type: domain.EventState, ID: web.ID, Status: web})
	web.State = domain.StateFailed
	msgs := collect(m.handleEvent(domain.ProcessEvent{Type: domain.EventState, ID: web.ID, Status: web}))
	if !hasBell(msgs) || len(n.got) != 1 {
		t.Errorf("restarting crash: bell %v desktop %v", hasBell(msgs), n.got)
	}
	m.projects[0].Workspaces[0].Processes[0].Restart = domain.RestartNever
}

func TestWorkspaceStartProblems(t *testing.T) {
	svc := &startProblemsService{fakeService: &fakeService{}}
	m := newTestModel(t, svc.fakeService)
	m.svc = svc
	m.Update(press(m, char('s'))())
	if !m.messageIsErr || !strings.Contains(m.message, "started app/dev (1 processes); 1 did not start or ended:\nweb: not started: db is not ready") {
		t.Errorf("message = %q", m.message)
	}
}

type startProblemsService struct{ *fakeService }

func (s *startProblemsService) StartWorkspace(context.Context, string, string, app.StartOptions) (app.StartResult, error) {
	return app.StartResult{Started: []domain.ProcessID{"app/dev/db#1"},
		Problems: []app.ProcessProblem{{Process: "web", Err: errors.New("not started: db is not ready: not ready after 30s")}}}, nil
}

func TestProcessFormReadinessFields(t *testing.T) {
	m, pm := projectModel(t)
	press(m, char('n'))
	openForm(t, m, press(m, char('r')))
	f := m.cform.(*processForm)
	f.name.SetValue("api")
	f.command.SetValue("go run ./cmd/api")
	f.deps.SetValue("db, cache")
	f.ready.SetValue("http http://localhost:8080/health timeout 1m")
	f.focus = pfRestart
	press(m, keyFor("right"))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "‹ on-failure ›") || !strings.Contains(view, "Ready check") {
		t.Errorf("form:\n%s", view)
	}
	saveForm(t, m)
	if m.cform != nil {
		t.Fatalf("form error: %s", f.err)
	}
	if len(pm.calls) != 1 {
		t.Fatalf("calls = %v", pm.calls)
	}
	for _, bad := range []struct{ ready, want string }{
		{"port abc", `"abc" is not a port`},
		{"tcp 80", `unknown kind "tcp"`},
		{"log", "expected port <number>, http <url>, or log <text>"},
		{"port 80 timeout soon", `"soon" is not a duration`},
	} {
		if _, err := app.ParseReadyCheck(bad.ready); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("ParseReadyCheck(%q) = %v, want %q", bad.ready, err, bad.want)
		}
	}
	if c, err := app.ParseReadyCheck("log ready in 3 ms"); err != nil || c.Log != "ready in 3 ms" {
		t.Errorf("log with spaces = %+v %v", c, err)
	}
}

func TestProcessFormKeepsReadiness(t *testing.T) {
	svc := &fakeService{}
	m := newTestModel(t, svc)
	pm := &fakeProjects{list: testProjects, spec: app.ProcessSpec{Name: "web", Mode: domain.ModeManaged, Executable: "pnpm",
		DependsOn: []string{"db"}, Ready: domain.ReadyCheck{Port: 5432, Timeout: time.Minute}, Restart: domain.RestartAlways}}
	m.projectMgr = pm
	press(m, keyTab)
	openForm(t, m, press(m, char('e')))
	f := m.cform.(*processForm)
	spec, err := f.spec()
	if err != nil || spec.Ready != pm.spec.Ready || spec.Restart != domain.RestartAlways || len(spec.DependsOn) != 1 {
		t.Errorf("an unchanged form lost settings: %+v %v", spec, err)
	}
}
