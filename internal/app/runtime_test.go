package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// eventSupervisor is a fake supervisor that numbers runs and publishes
// events, for the scheduler and restart tests.
type eventSupervisor struct {
	mu       sync.Mutex
	runs     map[string]int
	statuses []domain.ProcessStatus
	logs     map[domain.ProcessID][]domain.LogLine
	starts   []string
	ch       chan domain.ProcessEvent
}

type eventSub struct{ ch chan domain.ProcessEvent }

func (s eventSub) Events() <-chan domain.ProcessEvent { return s.ch }
func (s eventSub) Close()                             {}

func newEventSupervisor() *eventSupervisor {
	return &eventSupervisor{runs: map[string]int{}, logs: map[domain.ProcessID][]domain.LogLine{}, ch: make(chan domain.ProcessEvent, 1024)}
}

func (f *eventSupervisor) Start(_ context.Context, spec LaunchSpec) (domain.ProcessID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[spec.Process]++
	id := domain.NewProcessID(spec.Project, spec.Workspace, spec.Process, f.runs[spec.Process])
	st := domain.ProcessStatus{ID: id, Project: spec.Project, Workspace: spec.Workspace, Process: spec.Process,
		Run: f.runs[spec.Process], Mode: spec.Mode, State: domain.StateRunning, PID: 100 + len(f.statuses)}
	f.statuses = append(f.statuses, st)
	f.starts = append(f.starts, string(id))
	f.ch <- domain.ProcessEvent{Type: domain.EventState, ID: id, Status: st}
	return id, nil
}

// end finishes a run with an exit code, as if it ended by itself.
func (f *eventSupervisor) end(id domain.ProcessID, code int, stopRequested bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.statuses {
		if f.statuses[i].ID == id {
			st := &f.statuses[i]
			st.State, st.ExitCode, st.StopRequested = domain.StateExited, &code, stopRequested
			if code != 0 {
				st.State = domain.StateFailed
			}
			f.ch <- domain.ProcessEvent{Type: domain.EventState, ID: id, Status: *st}
		}
	}
}

func (f *eventSupervisor) output(id domain.ProcessID, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs[id] = append(f.logs[id], domain.LogLine{Text: text})
	f.ch <- domain.ProcessEvent{Type: domain.EventOutput, ID: id, Line: domain.LogLine{Text: text}}
}

func (f *eventSupervisor) Stop(_ context.Context, id domain.ProcessID, _ StopOptions) error {
	f.mu.Lock()
	running := false
	for _, st := range f.statuses {
		if st.ID == id && !st.State.Terminal() {
			running = true
		}
	}
	f.mu.Unlock()
	if running {
		f.end(id, 143, true)
	}
	return nil
}

func (f *eventSupervisor) Status(id domain.ProcessID) (domain.ProcessStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, st := range f.statuses {
		if st.ID == id {
			return st, nil
		}
	}
	return domain.ProcessStatus{}, ErrNotFound
}

func (f *eventSupervisor) List() []domain.ProcessStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.ProcessStatus(nil), f.statuses...)
}

func (f *eventSupervisor) Logs(id domain.ProcessID, _ int) ([]domain.LogLine, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.LogLine(nil), f.logs[id]...), nil
}

func (f *eventSupervisor) Subscribe(int) Subscription     { return eventSub{f.ch} }
func (f *eventSupervisor) Shutdown(context.Context) error { return nil }
func (f *eventSupervisor) Attach(context.Context, domain.ProcessID, domain.TerminalSize) (TerminalSession, error) {
	return nil, ErrNotInteractive
}
func (f *eventSupervisor) Screen(domain.ProcessID, int) (TerminalScreen, error) {
	return TerminalScreen{}, ErrNotInteractive
}
func (f *eventSupervisor) WriteTerminal(domain.ProcessID, []byte) error { return ErrNotInteractive }
func (f *eventSupervisor) ResizeTerminal(domain.ProcessID, domain.TerminalSize) error {
	return ErrNotInteractive
}

func (f *eventSupervisor) started() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.starts, " ")
}

func runtimeService(t *testing.T, sup *eventSupervisor, procs ...domain.ProcessDefinition) *WorkspaceService {
	t.Helper()
	dir := t.TempDir()
	for i := range procs {
		procs[i].WorkingDir, procs[i].Executable = dir, procs[i].Name
		if procs[i].Mode == "" {
			procs[i].Mode = domain.ModeManaged
		}
	}
	svc := NewWorkspaceService([]domain.Project{{Name: "app", RootPath: dir, Workspaces: []domain.Workspace{{Name: "dev", Processes: procs}}}}, sup, Options{
		LookPath: lookPath, StartupGrace: 20 * time.Millisecond, ReadyPoll: 5 * time.Millisecond,
		RestartBackoff: 10 * time.Millisecond, RestartMaxBackoff: 40 * time.Millisecond,
	})
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	return svc
}

// eventually waits for cond.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

func TestOrderedStart(t *testing.T) {
	sup := newEventSupervisor()
	port := freePort(t)
	svc := runtimeService(t, sup,
		domain.ProcessDefinition{Name: "web", AutoStart: true, DependsOn: []string{"api"}},
		domain.ProcessDefinition{Name: "api", AutoStart: true, DependsOn: []string{"db"}, Ready: domain.ReadyCheck{Log: "listening"}},
		domain.ProcessDefinition{Name: "db", Ready: domain.ReadyCheck{Port: port}}, // not auto_start: started as a dependency
	)
	type out struct {
		res StartResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := svc.StartWorkspace(bg, "app", "dev", StartOptions{})
		done <- out{res, err}
	}()
	eventually(t, "db to start", func() bool { return sup.started() == "app/dev/db#1" })
	eventually(t, "api to wait for db", func() bool {
		rt := svc.Runtime()["app/dev/api"]
		return rt.Readiness == domain.RunWaiting && len(rt.WaitingFor) == 1 && rt.WaitingFor[0] == "db"
	})
	if rt := svc.Runtime()["app/dev/db"]; rt.Readiness != domain.RunChecking || rt.Reason != fmt.Sprintf("checking: port %d", port) {
		t.Errorf("db = %+v", rt)
	}

	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	eventually(t, "api to start", func() bool { return strings.Contains(sup.started(), "app/dev/api#1") })
	if strings.Contains(sup.started(), "web") {
		t.Fatal("web started before api was ready")
	}
	sup.output("app/dev/api#1", "server listening on :8080")
	r := <-done
	if r.err != nil || len(r.res.Started) != 3 || len(r.res.Problems) != 0 {
		t.Fatalf("result = %+v, %v", r.res, r.err)
	}
	if got := sup.started(); got != "app/dev/db#1 app/dev/api#1 app/dev/web#1" {
		t.Errorf("order = %s", got)
	}
	eventually(t, "web to be ready", func() bool { return svc.Runtime()["app/dev/web"].Readiness == domain.RunReady })
}

func TestOrderedStartTimeout(t *testing.T) {
	sup := newEventSupervisor()
	svc := runtimeService(t, sup,
		domain.ProcessDefinition{Name: "db", AutoStart: true, Ready: domain.ReadyCheck{Port: freePort(t), Timeout: 50 * time.Millisecond}},
		domain.ProcessDefinition{Name: "api", AutoStart: true, DependsOn: []string{"db"}},
		domain.ProcessDefinition{Name: "web", AutoStart: true, DependsOn: []string{"api"}},
		domain.ProcessDefinition{Name: "docs", AutoStart: true},
	)
	res, err := svc.StartWorkspace(bg, "app", "dev", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := sup.started(); got != "app/dev/db#1 app/dev/docs#1" {
		t.Errorf("started = %s", got)
	}
	var problems []string
	for _, p := range res.Problems {
		problems = append(problems, p.Process+": "+p.Err.Error())
	}
	want := []string{"api: not started: db is not ready: not ready after 50ms", "web: not started: api was not started"}
	if len(problems) != 2 || !strings.HasPrefix(problems[0], want[0]) || !strings.HasPrefix(problems[1], want[1]) {
		t.Errorf("problems = %q", problems)
	}
	// db keeps running, so its output can be looked at.
	if st, _ := sup.Status("app/dev/db#1"); st.State != domain.StateRunning {
		t.Errorf("db = %s", st.State)
	}
	if rt := svc.Runtime()["app/dev/db"]; rt.Readiness != domain.RunTimedOut {
		t.Errorf("db readiness = %+v", rt)
	}
}

func TestDependencyEndsBeforeReady(t *testing.T) {
	sup := newEventSupervisor()
	svc := runtimeService(t, sup,
		domain.ProcessDefinition{Name: "db", AutoStart: true, Ready: domain.ReadyCheck{Log: "ready"}},
		domain.ProcessDefinition{Name: "api", AutoStart: true, DependsOn: []string{"db"}},
	)
	done := make(chan StartResult, 1)
	go func() {
		res, _ := svc.StartWorkspace(bg, "app", "dev", StartOptions{})
		done <- res
	}()
	eventually(t, "db to start", func() bool { return sup.started() == "app/dev/db#1" })
	sup.end("app/dev/db#1", 1, false)
	res := <-done
	if len(res.Problems) != 2 || !strings.Contains(res.Problems[0].Err.Error(), "db is not ready: it exited with code 1") ||
		res.Problems[1].Process != "db" {
		t.Errorf("problems = %+v", res.Problems)
	}
}

func TestStartProcessWithDependencies(t *testing.T) {
	sup := newEventSupervisor()
	svc := runtimeService(t, sup,
		domain.ProcessDefinition{Name: "db"},
		domain.ProcessDefinition{Name: "api", DependsOn: []string{"db"}},
	)
	_, err := svc.StartProcess(bg, "app", "dev", "api", StartOptions{})
	var derr *DependenciesError
	if !errors.As(err, &derr) || derr.Error() != "api depends on db, which is not running" {
		t.Fatalf("err = %v", err)
	}
	id, err := svc.StartProcess(bg, "app", "dev", "api", StartOptions{WithDependencies: true})
	if err != nil || id != "app/dev/api#1" || sup.started() != "app/dev/db#1 app/dev/api#1" {
		t.Errorf("id %s err %v started %s", id, err, sup.started())
	}
	// With db running, api starts on its own.
	sup.Stop(bg, id, StopOptions{})
	if id, err := svc.StartProcess(bg, "app", "dev", "api", StartOptions{}); err != nil || id != "app/dev/api#2" {
		t.Errorf("restart api: %s %v", id, err)
	}
}

func TestHTTPReady(t *testing.T) {
	var ok atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ok.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	sup := newEventSupervisor()
	svc := runtimeService(t, sup, domain.ProcessDefinition{Name: "api", Ready: domain.ReadyCheck{HTTP: srv.URL}})
	if _, err := svc.StartProcess(bg, "app", "dev", "api", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if rt := svc.Runtime()["app/dev/api"]; rt.Readiness != domain.RunChecking {
		t.Fatalf("503 counted as ready: %+v", rt)
	}
	ok.Store(true)
	eventually(t, "api to be ready", func() bool { return svc.Runtime()["app/dev/api"].Readiness == domain.RunReady })
}

func TestRestartPolicies(t *testing.T) {
	sup := newEventSupervisor()
	svc := runtimeService(t, sup,
		domain.ProcessDefinition{Name: "api", Restart: domain.RestartOnFailure},
		domain.ProcessDefinition{Name: "worker", Restart: domain.RestartAlways},
		domain.ProcessDefinition{Name: "once"},
	)
	for _, p := range []string{"api", "worker", "once"} {
		if _, err := svc.StartProcess(bg, "app", "dev", p, StartOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	// A failure restarts api, after the backoff.
	sup.end("app/dev/api#1", 1, false)
	eventually(t, "a restart to be scheduled", func() bool { return !svc.Runtime()["app/dev/api"].RestartAt.IsZero() })
	if rt := svc.Runtime()["app/dev/api"]; rt.Reason != "exited with code 1; restarting" {
		t.Errorf("api = %+v", rt)
	}
	eventually(t, "api to restart", func() bool { return strings.Contains(sup.started(), "app/dev/api#2") })
	if rt := svc.Runtime()["app/dev/api"]; rt.Restarts != 1 || !rt.RestartAt.IsZero() {
		t.Errorf("api after restart = %+v", rt)
	}
	// A clean exit does not restart on-failure, but does restart always.
	sup.end("app/dev/api#2", 0, false)
	sup.end("app/dev/worker#1", 0, false)
	eventually(t, "worker to restart", func() bool { return strings.Contains(sup.started(), "app/dev/worker#2") })
	// No policy, no restart; a requested stop never restarts.
	sup.end("app/dev/once#1", 1, false)
	svc.StopProcess(bg, "app/dev/worker#2", StopOptions{})
	time.Sleep(60 * time.Millisecond)
	for _, unwanted := range []string{"api#3", "once#2", "worker#3"} {
		if strings.Contains(sup.started(), unwanted) {
			t.Errorf("unexpected restart %s: %s", unwanted, sup.started())
		}
	}
}

func TestRestartGivesUp(t *testing.T) {
	sup := newEventSupervisor()
	svc := runtimeService(t, sup, domain.ProcessDefinition{Name: "api", Restart: domain.RestartOnFailure})
	svc.StartProcess(bg, "app", "dev", "api", StartOptions{})
	for run := 1; run <= RestartLimit; run++ {
		sup.end(domain.NewProcessID("app", "dev", "api", run), 1, false)
		next := domain.NewProcessID("app", "dev", "api", run+1)
		eventually(t, "restart "+string(next), func() bool { return strings.Contains(sup.started(), string(next)) })
	}
	sup.end(domain.NewProcessID("app", "dev", "api", RestartLimit+1), 1, false)
	eventually(t, "giving up", func() bool { return svc.Runtime()["app/dev/api"].GaveUp })
	if rt := svc.Runtime()["app/dev/api"]; !strings.Contains(rt.Reason, "gave up after 5 restarts in 10m0s") || rt.Restarts != RestartLimit {
		t.Errorf("api = %+v", rt)
	}
	// Starting it by hand starts over.
	svc.StartProcess(bg, "app", "dev", "api", StartOptions{})
	if rt := svc.Runtime()["app/dev/api"]; rt.GaveUp || rt.Restarts != 0 {
		t.Errorf("after a manual start: %+v", rt)
	}
}

func TestPendingRestartIsCancelled(t *testing.T) {
	sup := newEventSupervisor()
	svc := runtimeService(t, sup, domain.ProcessDefinition{Name: "api", Restart: domain.RestartAlways})
	svc.restartBackoff, svc.restartMaxBackoff = time.Hour, time.Hour

	svc.StartProcess(bg, "app", "dev", "api", StartOptions{})
	sup.end("app/dev/api#1", 1, false)
	eventually(t, "a pending restart", func() bool { return !svc.Runtime()["app/dev/api"].RestartAt.IsZero() })
	// Stopping the (ended) process cancels the restart.
	svc.StopProcess(bg, "app/dev/api#1", StopOptions{})
	if rt := svc.Runtime()["app/dev/api"]; !rt.RestartAt.IsZero() || rt.Reason != "restart cancelled" {
		t.Errorf("after stop: %+v", rt)
	}

	svc.StartProcess(bg, "app", "dev", "api", StartOptions{})
	sup.end("app/dev/api#2", 1, false)
	eventually(t, "another pending restart", func() bool { return !svc.Runtime()["app/dev/api"].RestartAt.IsZero() })
	if _, err := svc.StopWorkspace(bg, "app", "dev", StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if rt := svc.Runtime()["app/dev/api"]; !rt.RestartAt.IsZero() {
		t.Errorf("after stopping the workspace: %+v", rt)
	}

	svc.restartBackoff, svc.restartMaxBackoff = 20*time.Millisecond, 20*time.Millisecond
	svc.StartProcess(bg, "app", "dev", "api", StartOptions{})
	sup.end("app/dev/api#3", 1, false)
	eventually(t, "a third pending restart", func() bool { return !svc.Runtime()["app/dev/api"].RestartAt.IsZero() })
	svc.Shutdown(bg)
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(sup.started(), "api#4") {
		t.Errorf("restarted after shutdown: %s", sup.started())
	}
}
