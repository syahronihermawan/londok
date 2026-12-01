package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/terminal"
)

type fakeSub struct{ ch chan domain.ProcessEvent }

func (s fakeSub) Events() <-chan domain.ProcessEvent { return s.ch }
func (s fakeSub) Close()                             {}

type fakeService struct {
	mu       sync.Mutex
	statuses []domain.ProcessStatus
	agents   []domain.AgentStatus
	logs     map[domain.ProcessID][]domain.LogLine
	calls    []string
	// screens are interactive processes' screens; resized records
	// ResizeTerminal calls, apart from calls since it runs on every refresh.
	screens map[domain.ProcessID][]string
	resized []string
	// screen gives every screen its cursor and input modes; written
	// records WriteTerminal calls, which fail with writeErr.
	screen   app.TerminalScreen
	written  []string
	writeErr error
	err      error
	sub      fakeSub
	runtime  map[string]domain.ProcessRuntime
	// needDeps makes StartProcess ask for dependencies unless it may start
	// them.
	needDeps []string
}

func (f *fakeService) record(call string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
}

func (f *fakeService) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "; ")
}

func (f *fakeService) Processes() []domain.ProcessStatus { return f.statuses }

func (f *fakeService) StartWorkspace(_ context.Context, p, w string, opts app.StartOptions) (app.StartResult, error) {
	f.record("start-ws " + p + "/" + w + " " + sizeString(opts.TerminalSize))
	return app.StartResult{Started: []domain.ProcessID{"x#1"}}, f.err
}

func (f *fakeService) StopWorkspace(_ context.Context, p, w string, _ app.StopOptions) ([]app.StopResult, error) {
	f.record("stop-ws " + p + "/" + w)
	return []app.StopResult{{ID: "x#1"}}, f.err
}

func (f *fakeService) StartProcess(_ context.Context, p, w, proc string, opts app.StartOptions) (domain.ProcessID, error) {
	if len(f.needDeps) > 0 && !opts.WithDependencies {
		return "", &app.DependenciesError{Process: proc, Missing: f.needDeps}
	}
	call := "start " + p + "/" + w + "/" + proc + " " + sizeString(opts.TerminalSize)
	if opts.WithDependencies {
		call += " with dependencies"
	}
	f.record(call)
	return "", f.err
}

func (f *fakeService) Runtime() map[string]domain.ProcessRuntime {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]domain.ProcessRuntime{}
	for k, v := range f.runtime {
		out[k] = v
	}
	return out
}

func (f *fakeService) CancelRestart(p, w, proc string) bool {
	f.record("cancel restart " + p + "/" + w + "/" + proc)
	f.mu.Lock()
	defer f.mu.Unlock()
	rt, ok := f.runtime[p+"/"+w+"/"+proc]
	if !ok || rt.RestartAt.IsZero() {
		return false
	}
	rt.RestartAt = time.Time{}
	f.runtime[p+"/"+w+"/"+proc] = rt
	return true
}

func (f *fakeService) StopProcess(_ context.Context, id domain.ProcessID, opts app.StopOptions) error {
	call := "stop " + string(id)
	if opts.Force {
		call += " force"
	}
	f.record(call)
	return f.err
}

func (f *fakeService) Logs(id domain.ProcessID, _ int) ([]domain.LogLine, error) {
	return f.logs[id], nil
}

func (f *fakeService) Attach(_ context.Context, id domain.ProcessID, size domain.TerminalSize) (app.TerminalSession, error) {
	f.record("attach " + string(id) + " " + sizeString(size))
	return nil, f.err
}

func (f *fakeService) Subscribe(int) app.Subscription { return f.sub }

func (f *fakeService) Screen(id domain.ProcessID, scroll int) (app.TerminalScreen, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rows, ok := f.screens[id]
	if !ok {
		return app.TerminalScreen{}, app.ErrNotInteractive
	}
	scr := f.screen
	scr.Rows = rows
	if !scr.AltScreen {
		scr.Scroll = max(0, min(scroll, scr.ScrollbackLen))
	}
	return scr, nil
}

func (f *fakeService) WriteTerminal(id domain.ProcessID, p []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	f.written = append(f.written, string(id)+" "+fmt.Sprintf("%q", p))
	return nil
}

func (f *fakeService) ResizeTerminal(id domain.ProcessID, size domain.TerminalSize) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resized = append(f.resized, string(id)+" "+sizeString(size))
	return nil
}

func (f *fakeService) StartAgent(_ context.Context, p, w, a string, opts app.StartOptions) (domain.AgentID, error) {
	call := "start-agent " + p + "/" + w + "/" + a + " " + sizeString(opts.TerminalSize)
	if opts.Resume != "" {
		call += " resume=" + opts.Resume
	}
	if opts.Fork {
		call += " fork"
	}
	f.record(call)
	return "", f.err
}

func (f *fakeService) Agents() []domain.AgentStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.AgentStatus(nil), f.agents...)
}

func (f *fakeService) Shutdown(context.Context) error {
	f.record("shutdown")
	return nil
}

func sizeString(s domain.TerminalSize) string {
	return fmt.Sprintf("%dx%d", s.Cols, s.Rows)
}

var testProjects = []domain.Project{
	{
		Name: "app",
		Workspaces: []domain.Workspace{
			{Name: "dev", Processes: []domain.ProcessDefinition{
				{Name: "web", Mode: domain.ModeManaged, AutoStart: true},
				{Name: "shell", Mode: domain.ModeInteractive},
			}},
			{Name: "ci", Processes: []domain.ProcessDefinition{{Name: "test", Mode: domain.ModeManaged}}},
		},
	},
	{
		Name: "lib",
		Workspaces: []domain.Workspace{{
			Name:      "dev",
			Processes: []domain.ProcessDefinition{{Name: "watch", Mode: domain.ModeManaged}},
			Agents: []domain.AgentDefinition{{Name: "claude", Provider: "claude", Mode: domain.ModeInteractive, PermissionMode: "manual",
				Env: map[string]string{"CLAUDE_CONFIG_DIR": "/home/me/.claude-personal"}}},
		}},
	},
}

func running(project, ws, proc string, run int, mode domain.Mode) domain.ProcessStatus {
	return domain.ProcessStatus{
		ID: domain.NewProcessID(project, ws, proc, run), Project: project, Workspace: ws, Process: proc,
		Run: run, Mode: mode, State: domain.StateRunning, PID: 4000 + run,
	}
}

func newTestModel(t *testing.T, svc *fakeService) *model {
	t.Helper()
	svc.sub = fakeSub{ch: make(chan domain.ProcessEvent, 16)}
	m := newModel(context.Background(), svc, testProjects, svc.sub)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	return m
}

func press(m *model, keys ...tea.KeyPressMsg) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range keys {
		_, cmd = m.Update(k)
	}
	return cmd
}

var (
	keyDown  = tea.KeyPressMsg{Code: tea.KeyDown}
	keyUp    = tea.KeyPressMsg{Code: tea.KeyUp}
	keyTab   = tea.KeyPressMsg{Code: tea.KeyTab}
	keyEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
	keyCtrlC = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
)

func char(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }

// run executes a command and feeds its message back into the model.
func run(t *testing.T, m *model, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected a command")
	}
	msg := cmd()
	m.Update(msg)
	return msg
}

func TestKeyStrings(t *testing.T) {
	for k, want := range map[tea.KeyPressMsg]string{keyDown: "down", keyTab: "tab", keyEnter: "enter", keyCtrlC: "ctrl+c", char('q'): "q"} {
		if got := k.String(); got != want {
			t.Errorf("%+v.String() = %q, want %q", k, got, want)
		}
	}
}

func TestNavigation(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	press(m, keyDown, keyDown, keyDown) // clamps at the last workspace
	if m.wsCursor != 2 {
		t.Fatalf("wsCursor = %d, want 2", m.wsCursor)
	}
	press(m, keyUp, keyUp)
	press(m, keyTab, keyDown, keyDown)
	if m.focus != paneProcesses || m.procCursor != 1 {
		t.Fatalf("focus=%d procCursor=%d", m.focus, m.procCursor)
	}
	press(m, char('1'), keyDown)
	if m.procCursor != 0 || m.wsCursor != 1 {
		t.Errorf("changing workspace should reset the process cursor: ws=%d proc=%d", m.wsCursor, m.procCursor)
	}
	press(m, keyUp, keyEnter)
	if m.focus != paneProcesses {
		t.Error("enter on a workspace should focus its processes")
	}
}

func TestStartAndStopWorkspace(t *testing.T) {
	svc := &fakeService{}
	m := newTestModel(t, svc)
	run(t, m, press(m, char('s')))
	run(t, m, press(m, char('x')))
	if got := svc.called(); got != "start-ws app/dev 80x36; stop-ws app/dev" {
		t.Errorf("calls = %q", got)
	}
	if m.message != "stopped app/dev" || m.messageIsErr {
		t.Errorf("message = %q", m.message)
	}

	svc.err = errors.New("start of app/dev failed:\n  - web: boom")
	run(t, m, press(m, char('s')))
	if !m.messageIsErr || !strings.Contains(m.render(), "start of app/dev failed:") {
		t.Errorf("error not shown: %q", m.message)
	}
}

func TestEventsUpdateStateAndLogs(t *testing.T) {
	svc := &fakeService{logs: map[domain.ProcessID][]domain.LogLine{"app/dev/web#1": {{Text: "\x1b[32mlistening\x1b[0m on :8080"}}}}
	m := newTestModel(t, svc)
	press(m, keyTab)

	st := running("app", "dev", "web", 1, domain.ModeManaged)
	m.Update(eventMsg{Type: domain.EventState, ID: st.ID, Status: st})
	if m.cell().logID != st.ID || len(m.cell().logs) != 1 || m.cell().logs[0].plain != "listening on :8080" || m.cell().logs[0].text != "\x1b[32mlistening\x1b[0m on :8080\x1b[0m" {
		t.Fatalf("logs not loaded for the selected run: %+v (id %s)", m.cell().logs, m.cell().logID)
	}
	m.Update(eventMsg{Type: domain.EventOutput, ID: st.ID, Line: domain.LogLine{Text: "GET /\r\x07"}})
	m.Update(eventMsg{Type: domain.EventOutput, ID: "app/dev/shell#1", Line: domain.LogLine{Text: "other"}})
	if len(m.cell().logs) != 2 || m.cell().logs[1].plain != "GET /" {
		t.Errorf("logs = %+v", m.cell().logs)
	}
	view := m.render()
	for _, want := range []string{"running", "pid 4001", "web · run 1", "GET /", "1/2"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}

	// An older run never replaces a newer one.
	old := st
	old.Run, old.State = 0, domain.StateFailed
	m.Update(eventMsg{Type: domain.EventState, ID: old.ID, Status: old})
	if m.statuses["app/dev/web"].Run != 1 {
		t.Error("older run replaced the latest")
	}

	// Lagged events trigger a full refresh.
	exited := st
	exited.State = domain.StateExited
	svc.statuses = []domain.ProcessStatus{exited}
	m.Update(eventMsg{Type: domain.EventLagged, Dropped: 3})
	if m.statuses["app/dev/web"].State != domain.StateExited {
		t.Error("lagged event did not refresh statuses")
	}
}

func TestStateLabelsAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	_, label, _ := stateLook(domain.ProcessStatus{}, false)
	seen[label] = true
	for _, s := range []domain.ProcessState{domain.StateStarting, domain.StateRunning, domain.StateStopping, domain.StateExited, domain.StateFailed, domain.StateUnknown} {
		_, label, _ := stateLook(domain.ProcessStatus{State: s}, true)
		if seen[label] {
			t.Errorf("label %q used twice", label)
		}
		seen[label] = true
	}
}

func TestProcessActions(t *testing.T) {
	svc := &fakeService{statuses: []domain.ProcessStatus{running("app", "dev", "shell", 2, domain.ModeInteractive)}}
	m := newTestModel(t, svc)
	press(m, keyTab)

	// web is not started: enter starts it.
	run(t, m, press(m, keyEnter))
	// a on a managed process explains instead of attaching.
	if cmd := press(m, char('a')); cmd != nil || !m.messageIsErr {
		t.Errorf("attach to managed: cmd=%v message=%q", cmd, m.message)
	}
	// d on a stopped process explains.
	if cmd := press(m, char('d')); cmd != nil || !strings.Contains(m.message, "not running") {
		t.Errorf("stop of stopped process: %q", m.message)
	}

	// shell is running and interactive: enter types into it, a attaches,
	// d stops.
	press(m, keyDown)
	if cmd := press(m, keyEnter); cmd != nil || m.typing != "app/dev/shell#2" {
		t.Fatalf("enter on running interactive: cmd=%v typing=%q", cmd, m.typing)
	}
	m.stopTyping()
	msg := run(t, m, press(m, char('a')))
	if _, ok := msg.(attachReadyMsg); !ok {
		t.Fatalf("enter on running interactive = %T, want attachReadyMsg", msg)
	}
	run(t, m, press(m, char('d')))
	want := "start app/dev/web 80x36; attach app/dev/shell#2 120x40; stop app/dev/shell#2"
	if got := svc.called(); got != want {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

func TestAttachMessages(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	if _, cmd := m.Update(attachReadyMsg{name: "shell"}); cmd == nil {
		t.Error("attachReadyMsg should produce an exec command")
	}
	m.Update(attachDoneMsg{name: "shell", result: terminal.Detached})
	if !strings.Contains(m.message, "detached from shell; it is still running") {
		t.Errorf("message = %q", m.message)
	}
	m.Update(attachDoneMsg{name: "shell", result: terminal.Exited})
	if m.message != "shell exited" {
		t.Errorf("message = %q", m.message)
	}
	m.Update(attachDoneMsg{name: "shell", err: errors.New("no tty")})
	if !m.messageIsErr {
		t.Error("attach error not shown as error")
	}
}

func TestQuitWithoutRunningProcesses(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	cmd := press(m, char('q'))
	if cmd == nil {
		t.Fatal("no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("q should quit when nothing runs")
	}
}

func TestQuitDialog(t *testing.T) {
	svc := &fakeService{statuses: []domain.ProcessStatus{running("app", "dev", "web", 1, domain.ModeManaged)}}
	m := newTestModel(t, svc)

	press(m, keyCtrlC)
	if m.quit != quitConfirm || !strings.Contains(m.render(), "Quit Londok?") || !strings.Contains(m.render(), "[enter] Leave running and quit") ||
		!strings.Contains(m.render(), "[s] Stop all and quit") {
		t.Fatalf("dialog not shown:\n%s", m.render())
	}
	press(m, char('n'))
	if m.quit != quitNone {
		t.Fatal("n should cancel")
	}

	// Enter leaves the processes running: the daemon keeps them.
	press(m, char('q'))
	if quit := press(m, keyEnter); quit == nil {
		t.Fatal("enter should quit")
	} else if _, ok := quit().(tea.QuitMsg); !ok || svc.called() != "" {
		t.Errorf("leaving them running: quit=%v calls=%q", ok, svc.called())
	}

	m.quit = quitNone
	press(m, char('q'))
	cmd := press(m, char('s'))
	if m.quit != quitStopping || !strings.Contains(m.render(), "Stopping processes") {
		t.Fatalf("stopping not shown:\n%s", m.render())
	}
	if force := press(m, char('q')); force == nil {
		t.Fatal("q while stopping should force")
	} else {
		force()
	}
	msg := cmd()
	if _, ok := msg.(shutdownDoneMsg); !ok {
		t.Fatalf("shutdown command returned %T", msg)
	}
	if _, quit := m.Update(msg); quit == nil {
		t.Fatal("no quit after shutdown")
	} else if _, ok := quit().(tea.QuitMsg); !ok {
		t.Error("shutdown done should quit")
	}
	if got := svc.called(); got != "stop app/dev/web#1 force; shutdown" {
		t.Errorf("calls = %q", got)
	}
}

func TestLayoutFitsTerminal(t *testing.T) {
	svc := &fakeService{statuses: []domain.ProcessStatus{running("app", "dev", "web", 1, domain.ModeManaged)}}
	m := newTestModel(t, svc)
	for _, size := range [][2]int{{120, 40}, {80, 24}, {40, 12}, {200, 60}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		for _, help := range []bool{false, true} {
			m.popup = nil
			if help {
				m.openHelp()
			}
			view := m.render()
			lines := strings.Split(view, "\n")
			if len(lines) != size[1] {
				t.Errorf("%dx%d help=%v: %d lines", size[0], size[1], help, len(lines))
			}
			for i, l := range lines {
				if w := lipgloss.Width(l); w > size[0] {
					t.Errorf("%dx%d: line %d is %d wide", size[0], size[1], i, w)
				}
			}
		}
	}
	m.Update(tea.WindowSizeMsg{Width: 30, Height: 10})
	if !strings.Contains(m.render(), "Terminal too small") {
		t.Error("small terminal not reported")
	}
}

func TestAgentRows(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	svc := &fakeService{}
	m := newTestModel(t, svc)
	m.now = func() time.Time { return now }
	press(m, keyDown, keyDown) // lib/dev
	press(m, char('3'))        // claude

	// Not started: enter starts the agent.
	if !strings.Contains(m.render(), "claude  not started") {
		t.Errorf("agent row missing:\n%s", m.render())
	}
	// Info names the agent's env, not its values.
	press(m, char('i'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "CLAUDE_CONFIG_DIR (values hidden)") || strings.Contains(view, ".claude-personal") {
		t.Errorf("agent info env:\n%s", view)
	}
	press(m, char('i'))
	run(t, m, press(m, keyEnter))
	if got := svc.called(); got != "start-agent lib/dev/claude 80x36" {
		t.Errorf("calls = %q", got)
	}

	// Running and waiting for input: shown separately from the process state.
	proc := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	m.Update(eventMsg{Type: domain.EventState, ID: proc.ID, Status: proc})
	svc.mu.Lock()
	svc.agents = []domain.AgentStatus{{
		ID: "lib/dev/claude#1", Project: "lib", Workspace: "dev", Agent: "claude", Run: 1,
		State: domain.AgentWaitingForInput, Detail: "Write needs permission", LastEventAt: now.Add(-5 * time.Second),
	}}
	svc.mu.Unlock()
	if _, cmd := m.Update(agentTickMsg{}); cmd == nil {
		t.Error("agent tick should schedule the next tick")
	}
	view := m.render()
	for _, want := range []string{"running", "waiting for input · Write needs permission · 5s ago", "⚑1"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}

	// Running interactive agent: a attaches.
	if msg := run(t, m, press(m, char('a'))); msg == nil {
		t.Fatal("no attach")
	}
	if got := svc.called(); !strings.HasSuffix(got, "attach lib/dev/claude#1 120x40") {
		t.Errorf("calls = %q", got)
	}
}

func TestAgentLabels(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range []domain.AgentState{domain.AgentStarting, domain.AgentIdle, domain.AgentWorking, domain.AgentWaitingForInput,
		domain.AgentFailed, domain.AgentStopped, domain.AgentCompleted, domain.AgentUnknown} {
		label, _ := agentLook(s)
		if seen[label] {
			t.Errorf("label %q used twice", label)
		}
		seen[label] = true
	}
	for d, want := range map[time.Duration]string{5 * time.Second: "5s", 3 * time.Minute: "3m", 2 * time.Hour: "2h"} {
		if got := formatAge(d); got != want {
			t.Errorf("formatAge(%v) = %q", d, got)
		}
	}
}

// TestAgentTaskInstance: an agent session started for a task runs as
// "claude.t1"; the workspace view must show it on the agent's row and
// attach to it rather than start another session.
func TestAgentTaskInstance(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	proc := running("lib", "dev", "claude.t1", 1, domain.ModeInteractive)
	svc := &fakeService{
		statuses: []domain.ProcessStatus{proc},
		agents: []domain.AgentStatus{{ID: domain.AgentID(proc.ID), ProcessID: proc.ID, Project: "lib", Workspace: "dev",
			Agent: "claude", TaskID: 1, Run: 1, State: domain.AgentIdle, StartedAt: now, LastEventAt: now}},
	}
	m := newTestModel(t, svc)
	m.now = func() time.Time { return now }
	press(m, keyDown, keyDown, char('3')) // lib/dev, claude
	view := m.render()
	if !strings.Contains(view, "running") || !strings.Contains(view, "idle") {
		t.Errorf("agent row does not show the task session:\n%s", view)
	}
	if press(m, keyEnter); m.typing != proc.ID {
		t.Errorf("enter types into %q, want the task session", m.typing)
	}
	m.stopTyping()
	run(t, m, press(m, char('a')))
	if got := svc.called(); got != "attach lib/dev/claude.t1#1 120x40" {
		t.Errorf("calls = %q, want an attach to the task session", got)
	}
}

func TestQuitDialogClosesWhenNothingIsLeft(t *testing.T) {
	st := running("app", "dev", "shell", 1, domain.ModeInteractive)
	svc := &fakeService{statuses: []domain.ProcessStatus{st}}
	m := newTestModel(t, svc)
	press(m, char('q'))
	if m.quit != quitConfirm {
		t.Fatal("no quit dialog with a running process")
	}
	st.State = domain.StateExited
	_, cmd := m.Update(eventMsg(domain.ProcessEvent{Type: domain.EventState, ID: st.ID, Status: st}))
	if cmd == nil {
		t.Fatal("no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("should quit once nothing is running")
	}
}
