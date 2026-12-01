package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

func TestExitStatus(t *testing.T) {
	s := newSupervisor(t, testOptions(t))

	ok := waitFinished(t, s, mustStart(t, s, helperSpec(t, "ok", "exit", "0")))
	if ok.State != domain.StateExited || ok.ExitCode == nil || *ok.ExitCode != 0 {
		t.Errorf("exit 0: %+v, want exited with code 0", ok)
	}
	if ok.PID <= 0 || ok.StartedAt.IsZero() || ok.FinishedAt.IsZero() {
		t.Errorf("missing PID or timestamps: %+v", ok)
	}

	bad := waitFinished(t, s, mustStart(t, s, helperSpec(t, "bad", "exit", "3")))
	if bad.State != domain.StateFailed || bad.ExitCode == nil || *bad.ExitCode != 3 {
		t.Errorf("exit 3: %+v, want failed with code 3", bad)
	}

	lines, err := s.Logs(bad.ID, -1)
	if err != nil {
		t.Fatal(err)
	}
	streams := map[string]domain.LogStream{}
	for _, l := range lines {
		streams[l.Text] = l.Stream
	}
	if streams["out line"] != domain.StreamStdout || streams["err line"] != domain.StreamStderr {
		t.Errorf("logs = %+v, want stdout and stderr lines", lines)
	}
}

func TestStartErrors(t *testing.T) {
	s := newSupervisor(t, testOptions(t))

	spec := helperSpec(t, "missing", "exit", "0")
	spec.Executable = filepath.Join(t.TempDir(), "no-such-binary")
	id, err := s.Start(context.Background(), spec)
	if err == nil {
		t.Fatal("Start succeeded for a missing executable")
	}
	st, serr := s.Status(id)
	if serr != nil || st.State != domain.StateFailed || st.Err == "" {
		t.Errorf("status after launch failure = %+v, %v; want failed with an error", st, serr)
	}
	// A failed launch does not block the next one.
	waitFinished(t, s, mustStart(t, s, helperSpec(t, "missing", "exit", "0")))

	invalid := []func(*app.LaunchSpec){
		func(sp *app.LaunchSpec) { sp.Executable = "relative/bin" },
		func(sp *app.LaunchSpec) { sp.Dir = "relative" },
		func(sp *app.LaunchSpec) { sp.Process = "../escape" },
		func(sp *app.LaunchSpec) { sp.Mode = "pty" },
	}
	for i, mutate := range invalid {
		spec := helperSpec(t, "invalid", "exit", "0")
		mutate(&spec)
		if _, err := s.Start(context.Background(), spec); err == nil {
			t.Errorf("invalid spec %d: Start succeeded", i)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Start(ctx, helperSpec(t, "cancelled", "sleep")); !errors.Is(err, context.Canceled) {
		t.Errorf("Start with cancelled context = %v", err)
	}
}

func TestStopGraceful(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, helperSpec(t, "web", "sleep"))
	waitOutput(t, s, id, "ready")

	if err := s.Stop(context.Background(), id, app.StopOptions{}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	st, _ := s.Status(id)
	if st.State != domain.StateExited || !st.StopRequested || st.Signal != "terminated" || st.ExitCode != nil {
		t.Errorf("status = %+v, want exited by SIGTERM after a stop request", st)
	}
}

func TestStopEscalatesToKill(t *testing.T) {
	opts := testOptions(t)
	opts.StopGrace = 300 * time.Millisecond
	s := newSupervisor(t, opts)
	id := mustStart(t, s, helperSpec(t, "stubborn", "ignore-term"))
	waitOutput(t, s, id, "ready")

	start := time.Now()
	if err := s.Stop(context.Background(), id, app.StopOptions{}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if elapsed := time.Since(start); elapsed < opts.StopGrace || elapsed > opts.StopGrace+opts.KillWait {
		t.Errorf("Stop took %v, want between %v and %v", elapsed, opts.StopGrace, opts.StopGrace+opts.KillWait)
	}
	st, _ := s.Status(id)
	if st.State != domain.StateExited || st.Signal != "killed" {
		t.Errorf("status = %+v, want exited by SIGKILL", st)
	}
}

func TestStopForce(t *testing.T) {
	opts := testOptions(t)
	opts.StopGrace = time.Hour // must not be waited for
	s := newSupervisor(t, opts)
	id := mustStart(t, s, helperSpec(t, "stubborn", "ignore-term"))
	waitOutput(t, s, id, "ready")

	if err := s.Stop(context.Background(), id, app.StopOptions{Force: true}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if st, _ := s.Status(id); st.Signal != "killed" {
		t.Errorf("status = %+v, want killed", st)
	}
}

func TestStopIsIdempotent(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, helperSpec(t, "web", "sleep"))
	waitOutput(t, s, id, "ready")

	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.Stop(context.Background(), id, app.StopOptions{})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent Stop %d: %v", i, err)
		}
	}
	if err := s.Stop(context.Background(), id, app.StopOptions{}); err != nil {
		t.Errorf("Stop of finished run: %v", err)
	}
	if err := s.Stop(context.Background(), "proj/ws/none#1", app.StopOptions{}); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("Stop of unknown run = %v, want ErrNotFound", err)
	}
}

func TestStopContextCancelled(t *testing.T) {
	opts := testOptions(t)
	opts.StopGrace = time.Second
	s := newSupervisor(t, opts)
	id := mustStart(t, s, helperSpec(t, "stubborn", "ignore-term"))
	waitOutput(t, s, id, "ready")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.Stop(ctx, id, app.StopOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop = %v, want deadline exceeded", err)
	}
	if st, _ := s.Status(id); st.State != domain.StateStopping {
		t.Errorf("state = %s, want stopping", st.State)
	}
}

func TestStopKillsProcessGroup(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	pids := pidFile(t)
	id := mustStart(t, s, helperSpec(t, "parent", "spawn", pids, "wait"))
	grandchild := readPID(t, pids)
	waitOutput(t, s, id, "spawned")

	if err := s.Stop(context.Background(), id, app.StopOptions{}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitFor(t, "grandchild to exit", 5*time.Second, func() bool { return processGone(grandchild) })
}

func TestLeftoverGroupCleanedUpAfterLeaderExits(t *testing.T) {
	opts := testOptions(t)
	s := newSupervisor(t, opts)
	pids := pidFile(t)
	start := time.Now()
	id := mustStart(t, s, helperSpec(t, "parent", "spawn", pids, "exit"))
	grandchild := readPID(t, pids)

	// The grandchild holds the stdout pipe open; WaitDelay must stop the
	// supervisor from waiting for it indefinitely.
	st := waitFinished(t, s, id)
	if elapsed := time.Since(start); elapsed > opts.WaitDelay+5*time.Second {
		t.Errorf("run took %v to finish; WaitDelay not applied", elapsed)
	}
	if st.State != domain.StateExited {
		t.Errorf("state = %s, want exited (leader exited 0)", st.State)
	}
	waitFor(t, "leftover grandchild to be terminated", 5*time.Second, func() bool { return processGone(grandchild) })
}

func TestEnvironmentAndWorkingDir(t *testing.T) {
	// The daemon runs in "/"; PWD must name the process's own directory, as
	// programs such as opencode trust it over the real working directory.
	t.Setenv("PWD", "/")
	s := newSupervisor(t, testOptions(t))
	spec := helperSpec(t, "env", "env")
	spec.Env["DD_TEST_VAR"] = "hello"
	spec.Env["PWD"] = "/elsewhere"
	id := mustStart(t, s, spec)
	waitFinished(t, s, id)
	lines, _ := s.Logs(id, -1)
	var got []string
	for _, l := range lines {
		got = append(got, l.Text)
	}
	if want := []string{"var=hello", "dir=" + spec.Dir, "pwd=" + spec.Dir}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestOneActiveRunPerDefinition(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	spec := helperSpec(t, "web", "sleep")
	first := mustStart(t, s, spec)
	if _, err := s.Start(context.Background(), spec); !errors.Is(err, app.ErrAlreadyRunning) {
		t.Fatalf("second Start = %v, want ErrAlreadyRunning", err)
	}
	if err := s.Stop(context.Background(), first, app.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	second := mustStart(t, s, spec)
	if first != "proj/ws/web#1" || second != "proj/ws/web#2" {
		t.Errorf("ids = %s, %s", first, second)
	}
}

func TestFinishedRunsAndLogFilesAreBounded(t *testing.T) {
	opts := testOptions(t)
	opts.KeepRuns = 2
	s := newSupervisor(t, opts)
	for range 4 {
		waitFinished(t, s, mustStart(t, s, helperSpec(t, "job", "exit", "0")))
	}
	var ids []string
	for _, st := range s.List() {
		ids = append(ids, string(st.ID))
	}
	if got, want := strings.Join(ids, ","), "proj/ws/job#3,proj/ws/job#4"; got != want {
		t.Errorf("List = %s, want %s", got, want)
	}
	entries, err := os.ReadDir(filepath.Join(opts.LogDir, "proj", "ws", "job"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("log files = %d, want 2", len(entries))
	}
}

func TestLogFileAndRingAreBounded(t *testing.T) {
	opts := testOptions(t)
	opts.RingLines = 10
	opts.MaxLogBytes = 2000
	s := newSupervisor(t, opts)
	st := waitFinished(t, s, mustStart(t, s, helperSpec(t, "flood", "flood", "1000")))

	lines, _ := s.Logs(st.ID, -1)
	if len(lines) != 10 || lines[9].Text != "line 999" || lines[0].Text != "line 990" {
		t.Errorf("ring holds %d lines, want the last 10: %+v", len(lines), lines)
	}
	if few, _ := s.Logs(st.ID, 3); len(few) != 3 || few[2].Text != "line 999" {
		t.Errorf("Logs(3) = %+v", few)
	}

	data, err := os.ReadFile(st.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > int(opts.MaxLogBytes)+200 {
		t.Errorf("log file is %d bytes, cap %d", len(data), opts.MaxLogBytes)
	}
	text := string(data)
	if !strings.Contains(text, " stdout line 0\n") || !strings.Contains(text, "[log truncated") {
		t.Errorf("log file content unexpected:\n%s", text)
	}
}

func TestLongLinesAreSplit(t *testing.T) {
	opts := testOptions(t)
	opts.MaxLineBytes = 1000
	s := newSupervisor(t, opts)
	st := waitFinished(t, s, mustStart(t, s, helperSpec(t, "long", "longline", "2500")))
	lines, _ := s.Logs(st.ID, -1)
	var sizes []int
	for _, l := range lines {
		sizes = append(sizes, len(l.Text))
	}
	if len(sizes) != 3 || sizes[0] != 1000 || sizes[1] != 1000 || sizes[2] != 500 {
		t.Errorf("line sizes = %v, want [1000 1000 500]", sizes)
	}
}

func TestLogFileFailureDoesNotAffectProcess(t *testing.T) {
	opts := testOptions(t)
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	opts.LogDir = blocker
	s := newSupervisor(t, opts)
	st := waitFinished(t, s, mustStart(t, s, helperSpec(t, "job", "exit", "0")))
	if st.State != domain.StateExited || st.LogErr == "" || st.LogPath != "" {
		t.Errorf("status = %+v, want exited with a log error", st)
	}
	if lines, _ := s.Logs(st.ID, -1); len(lines) == 0 {
		t.Error("output not kept in memory")
	}
}

func TestEvents(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	sub := s.Subscribe(256)
	defer sub.Close()
	id := mustStart(t, s, helperSpec(t, "job", "exit", "0"))

	var states []domain.ProcessState
	var outputs int
	var lastSeq uint64
	timeout := time.After(10 * time.Second)
	for len(states) == 0 || !states[len(states)-1].Terminal() {
		select {
		case ev := <-sub.Events():
			if ev.Seq <= lastSeq {
				t.Fatalf("Seq %d after %d", ev.Seq, lastSeq)
			}
			lastSeq = ev.Seq
			if ev.ID != id {
				t.Fatalf("event for %s", ev.ID)
			}
			switch ev.Type {
			case domain.EventState:
				states = append(states, ev.Status.State)
			case domain.EventOutput:
				outputs++
			}
		case <-timeout:
			t.Fatalf("no terminal state; got %v", states)
		}
	}
	want := []domain.ProcessState{domain.StateStarting, domain.StateRunning, domain.StateExited}
	if len(states) != len(want) {
		t.Fatalf("states = %v, want %v", states, want)
	}
	for i := 1; i < len(states); i++ {
		if !domain.CanTransition(states[i-1], states[i]) {
			t.Errorf("invalid transition %s -> %s", states[i-1], states[i])
		}
	}
	if outputs != 2 {
		t.Errorf("output events = %d, want 2", outputs)
	}
}

func TestShutdown(t *testing.T) {
	s := newSupervisor(t, testOptions(t)) // cleanup shuts down even if the test fails early
	sub := s.Subscribe(1024)
	var ids []domain.ProcessID
	for _, name := range []string{"a", "b", "c"} {
		id := mustStart(t, s, helperSpec(t, name, "sleep"))
		waitOutput(t, s, id, "ready")
		ids = append(ids, id)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	for _, id := range ids {
		if st, _ := s.Status(id); st.State != domain.StateExited {
			t.Errorf("%s: state %s after Shutdown", id, st.State)
		}
	}
	if _, err := s.Start(context.Background(), helperSpec(t, "late", "sleep")); !errors.Is(err, app.ErrClosed) {
		t.Errorf("Start after Shutdown = %v, want ErrClosed", err)
	}
	for range sub.Events() {
	}
	if _, ok := <-s.Subscribe(1).Events(); ok {
		t.Error("subscription after Shutdown is open")
	}
}

// TestNoLeaks checks that goroutines and file descriptors return to their
// starting level after processes run, are stopped, and the supervisor shuts down.
func TestNoLeaks(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("needs /proc/self/fd")
	}
	goroutines := countGoroutines()
	fds := countFDs(t)

	s := newSupervisor(t, testOptions(t)) // cleanup shuts down even if the test fails early
	sub := s.Subscribe(1)
	running := mustStart(t, s, helperSpec(t, "web", "sleep"))
	waitOutput(t, s, running, "ready")
	waitFinished(t, s, mustStart(t, s, helperSpec(t, "job", "flood", "500")))
	waitFinished(t, s, mustStart(t, s, helperSpec(t, "bad", "exit", "1")))
	pids := pidFile(t)
	parent := mustStart(t, s, helperSpec(t, "parent", "spawn", pids, "exit"))
	readPID(t, pids)
	waitFinished(t, s, parent)
	if err := s.Stop(context.Background(), running, app.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	sub.Close()

	waitFor(t, "goroutines to return to baseline", 5*time.Second, func() bool {
		return countGoroutines() <= goroutines
	})
	if got := countFDs(t); got > fds {
		t.Errorf("open file descriptors: %d before, %d after", fds, got)
	}
}

func countGoroutines() int { return runtime.NumGoroutine() }

func countFDs(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}
