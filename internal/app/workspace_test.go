package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// fakeSupervisor records calls and keeps statuses in memory.
type fakeSupervisor struct {
	mu       sync.Mutex
	calls    []string
	statuses []domain.ProcessStatus
	// startErr fails Start for the named process.
	startErr map[string]error
	// failAfterStart marks the named process failed right after it starts.
	failAfterStart map[string]bool
	stopErr        map[domain.ProcessID]error
}

func (f *fakeSupervisor) Start(_ context.Context, spec LaunchSpec) (domain.ProcessID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start "+spec.Process)
	if err := f.startErr[spec.Process]; err != nil {
		return "", err
	}
	// Runs are numbered per process, as the supervisor does.
	run := 1
	for _, st := range f.statuses {
		if st.Project == spec.Project && st.Workspace == spec.Workspace && st.Process == spec.Process {
			run++
		}
	}
	id := domain.NewProcessID(spec.Project, spec.Workspace, spec.Process, run)
	st := domain.ProcessStatus{ID: id, Project: spec.Project, Workspace: spec.Workspace, Process: spec.Process, Run: run, State: domain.StateRunning}
	if f.failAfterStart[spec.Process] {
		code := 1
		st.State, st.ExitCode = domain.StateFailed, &code
	}
	f.statuses = append(f.statuses, st)
	return id, nil
}

func (f *fakeSupervisor) Stop(_ context.Context, id domain.ProcessID, opts StopOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := "stop " + string(id)
	if opts.Force {
		call += " force"
	}
	f.calls = append(f.calls, call)
	for i := range f.statuses {
		if f.statuses[i].ID == id && !f.statuses[i].State.Terminal() {
			f.statuses[i].State = domain.StateExited
		}
	}
	return f.stopErr[id]
}

func (f *fakeSupervisor) Status(id domain.ProcessID) (domain.ProcessStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, st := range f.statuses {
		if st.ID == id {
			return st, nil
		}
	}
	return domain.ProcessStatus{}, ErrNotFound
}

func (f *fakeSupervisor) List() []domain.ProcessStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.ProcessStatus(nil), f.statuses...)
}

func (f *fakeSupervisor) Logs(domain.ProcessID, int) ([]domain.LogLine, error) { return nil, nil }
func (f *fakeSupervisor) Subscribe(int) Subscription                           { return nil }
func (f *fakeSupervisor) Shutdown(context.Context) error                       { return nil }
func (f *fakeSupervisor) Attach(context.Context, domain.ProcessID, domain.TerminalSize) (TerminalSession, error) {
	return nil, ErrNotInteractive
}
func (f *fakeSupervisor) Screen(domain.ProcessID, int) (TerminalScreen, error) {
	return TerminalScreen{}, ErrNotInteractive
}
func (f *fakeSupervisor) WriteTerminal(domain.ProcessID, []byte) error { return ErrNotInteractive }
func (f *fakeSupervisor) ResizeTerminal(domain.ProcessID, domain.TerminalSize) error {
	return ErrNotInteractive
}

func (f *fakeSupervisor) callLog() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "; ")
}

func lookPath(name string) (string, error) {
	if name == "missing" {
		return "", errors.New(`exec: "missing": executable file not found in $PATH`)
	}
	return "/usr/bin/" + name, nil
}

func managed(name, dir string) domain.ProcessDefinition {
	return domain.ProcessDefinition{Name: name, Executable: name, WorkingDir: dir, Mode: domain.ModeManaged, AutoStart: true}
}

func newService(t *testing.T, sup Supervisor, procs ...domain.ProcessDefinition) *WorkspaceService {
	t.Helper()
	projects := []domain.Project{{
		Name:       "app",
		RootPath:   "/unused",
		Workspaces: []domain.Workspace{{Name: "dev", Processes: procs}},
	}}
	return NewWorkspaceService(projects, sup, Options{LookPath: lookPath, StartupGrace: 10 * time.Millisecond})
}

func TestStartWorkspace(t *testing.T) {
	dir := t.TempDir()
	sup := &fakeSupervisor{}
	optional := managed("optional", dir)
	optional.AutoStart = false
	svc := newService(t, sup, managed("db", dir), optional, managed("api", dir))

	res, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := sup.callLog(); got != "start db; start api" {
		t.Errorf("calls = %q", got)
	}
	if len(res.Started) != 2 || res.Started[0] != "app/dev/db#1" || len(res.Skipped) != 1 || res.Skipped[0] != "optional" {
		t.Errorf("result = %+v", res)
	}
}

func TestStartWorkspaceLaunchSpec(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "server"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	var got LaunchSpec
	sup := &recordingSupervisor{fakeSupervisor: &fakeSupervisor{}, onStart: func(s LaunchSpec) { got = s }}
	def := managed("web", dir)
	def.Executable = "./server"
	def.Args = []string{"--port", "1"}
	def.Env = map[string]string{"A": "b"}
	svc := newService(t, sup, def)
	if _, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if got.Executable != filepath.Join(dir, "server") || got.Dir != dir || got.Project != "app" || got.Workspace != "dev" ||
		got.Process != "web" || got.Mode != domain.ModeManaged || len(got.Args) != 2 || got.Env["A"] != "b" {
		t.Errorf("spec = %+v", got)
	}
}

type recordingSupervisor struct {
	*fakeSupervisor
	onStart func(LaunchSpec)
}

func (r *recordingSupervisor) Start(ctx context.Context, spec LaunchSpec) (domain.ProcessID, error) {
	r.onStart(spec)
	return r.fakeSupervisor.Start(ctx, spec)
}

func TestStartWorkspacePreflightStartsNothing(t *testing.T) {
	dir := t.TempDir()
	sup := &fakeSupervisor{}
	interactive := managed("shell", dir)
	interactive.Mode = domain.ModeInteractive
	svc := newService(t, sup,
		managed("ok", dir),
		managed("missing", dir),
		managed("nodir", filepath.Join(dir, "nope")),
		interactive,
	)
	_, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{})
	var perr *PreflightError
	if !errors.As(err, &perr) {
		t.Fatalf("error = %v, want *PreflightError", err)
	}
	if len(perr.Problems) != 2 {
		t.Fatalf("problems = %+v, want 2", perr.Problems)
	}
	msg := err.Error()
	for _, want := range []string{"nothing was started", "missing: executable:", "nodir: working_dir:"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error missing %q:\n%s", want, msg)
		}
	}
	if calls := sup.callLog(); calls != "" {
		t.Errorf("supervisor called: %q", calls)
	}
}

func TestStartWorkspaceRollsBackOnLaunchFailure(t *testing.T) {
	dir := t.TempDir()
	sup := &fakeSupervisor{startErr: map[string]error{"c": errors.New("exec format error")}}
	svc := newService(t, sup, managed("a", dir), managed("b", dir), managed("c", dir))

	_, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{})
	var serr *StartupError
	if !errors.As(err, &serr) {
		t.Fatalf("error = %v, want *StartupError", err)
	}
	if got := sup.callLog(); got != "start a; start b; start c; stop app/dev/b#1; stop app/dev/a#1" {
		t.Errorf("calls = %q, want reverse-order rollback", got)
	}
	if len(serr.Failed) != 1 || serr.Failed[0].Process != "c" || len(serr.RolledBack) != 2 {
		t.Errorf("startup error = %+v", serr)
	}
	if !strings.Contains(err.Error(), "c: exec format error") || !strings.Contains(err.Error(), "app/dev/b#1: stopped") {
		t.Errorf("message:\n%s", err)
	}
}

func TestStartWorkspaceRollsBackOnEarlyExit(t *testing.T) {
	dir := t.TempDir()
	sup := &fakeSupervisor{failAfterStart: map[string]bool{"a": true}}
	svc := newService(t, sup, managed("a", dir), managed("b", dir))

	_, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{})
	var serr *StartupError
	if !errors.As(err, &serr) {
		t.Fatalf("error = %v, want *StartupError", err)
	}
	if !strings.Contains(err.Error(), "a: exited with code 1") {
		t.Errorf("message:\n%s", err)
	}
	if got := sup.callLog(); got != "start a; start b; stop app/dev/b#1; stop app/dev/a#1" {
		t.Errorf("calls = %q", got)
	}
}

func TestStartWorkspaceCancelledDuringGrace(t *testing.T) {
	dir := t.TempDir()
	sup := &fakeSupervisor{}
	svc := NewWorkspaceService([]domain.Project{{Name: "app", Workspaces: []domain.Workspace{{Name: "dev", Processes: []domain.ProcessDefinition{managed("a", dir)}}}}},
		sup, Options{LookPath: lookPath, StartupGrace: time.Hour})

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	_, err := svc.StartWorkspace(ctx, "app", "dev", StartOptions{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if got := sup.callLog(); got != "start a; stop app/dev/a#1" {
		t.Errorf("calls = %q", got)
	}
}

func TestStopWorkspace(t *testing.T) {
	dir := t.TempDir()
	sup := &fakeSupervisor{}
	svc := newService(t, sup, managed("a", dir), managed("b", dir))
	if _, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	sup.stopErr = map[domain.ProcessID]error{"app/dev/a#1": errors.New("stuck")}

	results, err := svc.StopWorkspace(context.Background(), "app", "dev", StopOptions{Force: true})
	if err == nil || !strings.Contains(err.Error(), "stop app/dev/a#1: stuck") {
		t.Errorf("error = %v", err)
	}
	if len(results) != 2 || results[0].ID != "app/dev/b#1" {
		t.Errorf("results = %+v, want reverse order", results)
	}
	if got := sup.callLog(); !strings.HasSuffix(got, "stop app/dev/b#1 force; stop app/dev/a#1 force") {
		t.Errorf("calls = %q", got)
	}

	// Finished runs are not stopped again.
	results, err = svc.StopWorkspace(context.Background(), "app", "dev", StopOptions{})
	if err != nil || len(results) != 0 {
		t.Errorf("second stop = %+v, %v", results, err)
	}
}

func TestStartProcess(t *testing.T) {
	dir := t.TempDir()
	sup := &fakeSupervisor{}
	optional := managed("optional", dir)
	optional.AutoStart = false
	svc := newService(t, sup, optional)

	id, err := svc.StartProcess(context.Background(), "app", "dev", "optional", StartOptions{})
	if err != nil || id != "app/dev/optional#1" {
		t.Fatalf("StartProcess = %q, %v", id, err)
	}
	if _, err := svc.StartProcess(context.Background(), "app", "dev", "nope", StartOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown process: %v", err)
	}
}

func TestUnknownProjectOrWorkspace(t *testing.T) {
	svc := newService(t, &fakeSupervisor{})
	for _, args := range [][2]string{{"nope", "dev"}, {"app", "nope"}} {
		if _, err := svc.StartWorkspace(context.Background(), args[0], args[1], StartOptions{}); !errors.Is(err, ErrNotFound) {
			t.Errorf("StartWorkspace(%v) = %v, want ErrNotFound", args, err)
		}
		if _, err := svc.StopWorkspace(context.Background(), args[0], args[1], StopOptions{}); !errors.Is(err, ErrNotFound) {
			t.Errorf("StopWorkspace(%v) = %v, want ErrNotFound", args, err)
		}
	}
}

func TestDescribeExit(t *testing.T) {
	code := 2
	tests := []struct {
		st   domain.ProcessStatus
		want string
	}{
		{domain.ProcessStatus{ExitCode: &code}, "exited with code 2"},
		{domain.ProcessStatus{Signal: "killed"}, "terminated by signal: killed"},
		{domain.ProcessStatus{Err: "no such file"}, "no such file"},
		{domain.ProcessStatus{State: domain.StateUnknown}, "unknown"},
	}
	for _, tt := range tests {
		if got := DescribeExit(tt.st); got != tt.want {
			t.Errorf("DescribeExit = %q, want %q", got, tt.want)
		}
	}
}

func TestStartWorkspaceInteractive(t *testing.T) {
	dir := t.TempDir()
	interactive := managed("shell", dir)
	interactive.Mode = domain.ModeInteractive
	size := domain.TerminalSize{Cols: 120, Rows: 40}

	var specs []LaunchSpec
	sup := &recordingSupervisor{fakeSupervisor: &fakeSupervisor{}, onStart: func(s LaunchSpec) { specs = append(specs, s) }}
	svc := newService(t, sup, managed("web", dir), interactive)
	res, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{TerminalSize: size})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Started) != 2 || len(specs) != 2 || specs[1].Mode != domain.ModeInteractive || specs[1].TerminalSize != size {
		t.Errorf("result = %+v, specs = %+v", res, specs)
	}

	sup2 := &fakeSupervisor{}
	svc = newService(t, sup2, managed("web", dir), interactive)
	res, err = svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{SkipInteractive: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Started) != 1 || len(res.SkippedInteractive) != 1 || res.SkippedInteractive[0] != "shell" {
		t.Errorf("result = %+v", res)
	}
	if got := sup2.callLog(); got != "start web" {
		t.Errorf("calls = %q", got)
	}
}

func TestColorEnv(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	def := domain.ProcessDefinition{Mode: domain.ModeManaged, Env: map[string]string{"A": "1", "CLICOLOR_FORCE": "0"}}
	env := colorEnv(def)
	if env["FORCE_COLOR"] != "1" || env["CLICOLOR_FORCE"] != "0" || env["A"] != "1" {
		t.Errorf("env = %v", env)
	}
	if def.Env["FORCE_COLOR"] != "" {
		t.Error("the definition's env was modified")
	}
	for name, d := range map[string]domain.ProcessDefinition{
		"interactive": {Mode: domain.ModeInteractive},
		"opted out":   {Mode: domain.ModeManaged, NoColor: true},
		"NO_COLOR":    {Mode: domain.ModeManaged, Env: map[string]string{"NO_COLOR": "1"}},
	} {
		if env := colorEnv(d); env["FORCE_COLOR"] != "" {
			t.Errorf("%s: env = %v", name, env)
		}
	}
	t.Setenv("NO_COLOR", "1")
	if env := colorEnv(domain.ProcessDefinition{Mode: domain.ModeManaged}); env["FORCE_COLOR"] != "" {
		t.Errorf("user NO_COLOR: env = %v", env)
	}
}

// StopAll stops every running process and leaves the service usable.
func TestStopAll(t *testing.T) {
	dir := t.TempDir()
	svc := newService(t, &fakeSupervisor{}, managed("a", dir), managed("b", dir))
	if _, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := svc.StopAll(context.Background(), StopOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, st := range svc.Processes() {
		if !st.State.Terminal() {
			t.Errorf("%s still %s", st.ID, st.State)
		}
	}
	if _, err := svc.StartProcess(context.Background(), "app", "dev", "a", StartOptions{}); err != nil {
		t.Errorf("start after StopAll: %v", err)
	}
}
