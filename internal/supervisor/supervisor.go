// Package supervisor starts and supervises OS processes for Londok. It is
// the only package that holds *exec.Cmd and *os.Process values; callers see
// plain data addressed by domain.ProcessID (see app.Supervisor).
//
// Each process runs in its own process group. Stopping sends SIGTERM to the
// group, waits for a grace period, then sends SIGKILL. When a process exits,
// anything left in its group is terminated the same way, so descendants such
// as dev servers spawned by package managers are not orphaned. Descendants
// that move to another process group or session (setsid, daemonizing) escape
// this cleanup.
//
// Processes live only as long as the Londok process that owns them (ADR-005).
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Defaults for Options. They are constants in the MVP (ADR-008).
const (
	DefaultStopGrace    = 10 * time.Second
	DefaultKillWait     = 5 * time.Second
	DefaultWaitDelay    = 2 * time.Second
	DefaultRingLines    = 1000
	DefaultMaxLogBytes  = 10 << 20
	DefaultKeepRuns     = 5
	DefaultMaxLineBytes = 64 << 10
)

var errUnsupported = errors.New("process supervision is only supported on Unix")

// Options configures a Supervisor. Zero values select the defaults.
type Options struct {
	// LogDir is the root directory for log files. Logs for a run are written
	// to LogDir/<project>/<workspace>/<process>/. Empty disables log files.
	LogDir string
	// StopGrace is how long Stop waits after SIGTERM before sending SIGKILL.
	StopGrace time.Duration
	// KillWait is how long Stop waits after SIGKILL before reporting the
	// process state as unknown.
	KillWait time.Duration
	// WaitDelay bounds how long output is read after a process exits, in case
	// a descendant keeps its stdout or stderr open.
	WaitDelay time.Duration
	// RingLines is the number of recent output lines kept in memory per run.
	RingLines int
	// MaxLogBytes caps each log file.
	MaxLogBytes int64
	// KeepRuns is the number of finished runs per process kept in memory, and
	// the number of log files kept per process.
	KeepRuns int
	// MaxLineBytes splits longer output lines.
	MaxLineBytes int
}

func (o Options) withDefaults() Options {
	setDefault(&o.StopGrace, DefaultStopGrace)
	setDefault(&o.KillWait, DefaultKillWait)
	setDefault(&o.WaitDelay, DefaultWaitDelay)
	setDefault(&o.RingLines, DefaultRingLines)
	setDefault(&o.MaxLogBytes, DefaultMaxLogBytes)
	setDefault(&o.KeepRuns, DefaultKeepRuns)
	setDefault(&o.MaxLineBytes, DefaultMaxLineBytes)
	return o
}

func setDefault[T int | int64 | time.Duration](v *T, def T) {
	if *v <= 0 {
		*v = def
	}
}

// Supervisor implements app.Supervisor for local OS processes.
type Supervisor struct {
	opts   Options
	events *broker

	mu     sync.Mutex
	procs  map[domain.ProcessID]*proc
	order  []domain.ProcessID
	runs   map[string]int              // definition key -> last run number
	active map[string]domain.ProcessID // definition key -> unfinished run
	closed bool

	// monitors counts goroutines that wait for processes and clean up their
	// process groups. Shutdown waits for them.
	monitors sync.WaitGroup
}

var _ app.Supervisor = (*Supervisor)(nil)

// proc is one run. Fields other than id, key, done, launched, output, and log
// are guarded by Supervisor.mu.
type proc struct {
	id     domain.ProcessID
	key    string
	status domain.ProcessStatus
	cmd    *exec.Cmd
	reaped bool
	// stopSignal asks the process to stop: SIGTERM for managed processes,
	// SIGHUP for interactive ones, as when a terminal window closes
	// (interactive shells ignore SIGTERM).
	stopSignal syscall.Signal
	term       *ptyState     // nil for managed processes
	launched   chan struct{} // closed once the launch attempt finished
	done       chan struct{} // closed once the run reached a terminal state
	output     *ring
	log        *logSink
}

// New returns a Supervisor.
func New(opts Options) *Supervisor {
	return &Supervisor{
		opts:   opts.withDefaults(),
		events: newBroker(),
		procs:  map[domain.ProcessID]*proc{},
		runs:   map[string]int{},
		active: map[string]domain.ProcessID{},
	}
}

// Start launches spec. ctx only bounds the launch; the process lives until it
// exits or is stopped.
func (s *Supervisor) Start(ctx context.Context, spec app.LaunchSpec) (domain.ProcessID, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := validateSpec(spec); err != nil {
		return "", err
	}
	key := spec.Project + "/" + spec.Workspace + "/" + spec.Process

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", fmt.Errorf("start %s: %w", key, app.ErrClosed)
	}
	if id, ok := s.active[key]; ok {
		s.mu.Unlock()
		return "", fmt.Errorf("start %s: %w as %s", key, app.ErrAlreadyRunning, id)
	}
	s.runs[key]++
	run := s.runs[key]
	id := domain.NewProcessID(spec.Project, spec.Workspace, spec.Process, run)
	p := &proc{
		id:       id,
		key:      key,
		launched: make(chan struct{}),
		done:     make(chan struct{}),
		output:   newRing(s.opts.RingLines),
		status: domain.ProcessStatus{
			ID:        id,
			Project:   spec.Project,
			Workspace: spec.Workspace,
			Process:   spec.Process,
			Run:       run,
			Mode:      spec.Mode,
			State:     domain.StateStarting,
		},
		stopSignal: syscall.SIGTERM,
	}
	if spec.Mode == domain.ModeInteractive {
		p.stopSignal = syscall.SIGHUP
		p.term = newPTYState(spec.TerminalSize)
	}
	s.procs[id] = p
	s.order = append(s.order, id)
	s.active[key] = id
	// Counted now so a concurrent Shutdown waits for this run.
	s.monitors.Add(1)
	s.publishLocked(p)
	s.mu.Unlock()

	var logPath, logErr string
	if s.opts.LogDir != "" {
		dir := filepath.Join(s.opts.LogDir, spec.Project, spec.Workspace, spec.Process)
		sink, path, err := openLog(dir, run, time.Now(), s.opts.KeepRuns, s.opts.MaxLogBytes)
		if err != nil {
			logErr = err.Error()
		} else {
			p.log, logPath = sink, path
		}
	}

	stdout := newLineWriter(s.opts.MaxLineBytes, func(text string) { s.output(p, domain.StreamStdout, text) })
	stderr := newLineWriter(s.opts.MaxLineBytes, func(text string) { s.output(p, domain.StreamStderr, text) })
	cmd := exec.Command(spec.Executable, spec.Args...)
	cmd.Dir = spec.Dir
	env := os.Environ()
	if p.term != nil {
		// The program talks to Londok's emulator, an xterm with 24-bit
		// color, not to the terminal Londok was started in; the definition
		// may still set these.
		env = mergeEnv(env, ptyEnv)
	}
	cmd.Env = mergeEnv(env, spec.Env)
	if spec.Dir != "" {
		// PWD is inherited from Londok, which runs in another directory
		// (the daemon in "/"). Some programs, such as opencode, trust it over
		// their real working directory, so it must name spec.Dir.
		cmd.Env = mergeEnv(cmd.Env, map[string]string{"PWD": spec.Dir})
	}
	var startErr error
	if p.term != nil {
		p.term.master, startErr = startPTY(cmd, p.term.size)
	} else {
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		cmd.SysProcAttr = procAttr()
		cmd.WaitDelay = s.opts.WaitDelay
		startErr = cmd.Start()
	}
	if startErr != nil {
		p.log.close()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(p.launched)
	p.status.LogPath, p.status.LogErr = logPath, logErr
	if startErr != nil {
		p.status.Err = startErr.Error()
		s.finishLocked(p, domain.StateFailed)
		s.monitors.Done()
		return id, fmt.Errorf("start %s: %w", id, startErr)
	}
	p.cmd = cmd
	p.status.PID = cmd.Process.Pid
	p.status.StartedAt = time.Now()
	s.setStateLocked(p, domain.StateRunning)
	if p.term != nil {
		// PTY output has a single stream; it is logged as stdout.
		readerDone := make(chan struct{})
		go p.term.answer()
		go s.readPTY(p, stdout, readerDone)
		go s.monitorPTY(p, readerDone)
	} else {
		go s.monitor(p, stdout, stderr)
	}
	return id, nil
}

func validateSpec(spec app.LaunchSpec) error {
	if !groupsSupported {
		return errUnsupported
	}
	for _, name := range []string{spec.Project, spec.Workspace, spec.Process} {
		if err := domain.ValidateName(name); err != nil {
			return fmt.Errorf("start: %w", err)
		}
	}
	if spec.Mode != domain.ModeManaged && spec.Mode != domain.ModeInteractive {
		return fmt.Errorf("start %s: mode %q is not supported", spec.Process, spec.Mode)
	}
	if !filepath.IsAbs(spec.Executable) || !filepath.IsAbs(spec.Dir) {
		return fmt.Errorf("start %s: executable and working directory must be absolute paths", spec.Process)
	}
	return nil
}

// monitor waits for a managed process to exit, records the outcome, and
// then cleans up anything left in its process group.
func (s *Supervisor) monitor(p *proc, stdout, stderr *lineWriter) {
	defer s.monitors.Done()
	waitErr := p.cmd.Wait()
	stdout.Flush()
	stderr.Flush()
	s.finish(p, waitErr)
	s.cleanupGroup(p.status.PID, p.stopSignal)
}

// monitorPTY waits for an interactive process to exit. Output still buffered
// in the PTY is read for up to WaitDelay; if a descendant keeps the terminal
// open longer, closing the master stops the reader (and hangs up the
// terminal). The master is always closed before the group is cleaned up.
func (s *Supervisor) monitorPTY(p *proc, readerDone <-chan struct{}) {
	defer s.monitors.Done()
	waitErr := p.cmd.Wait()
	select {
	case <-readerDone:
	case <-time.After(s.opts.WaitDelay):
	}
	_ = p.term.master.Close()
	<-readerDone
	s.finish(p, waitErr)
	s.cleanupGroup(p.status.PID, p.stopSignal)
}

// finish records how the run ended. PID is immutable after launch, so
// callers may read it afterwards without the lock.
func (s *Supervisor) finish(p *proc, waitErr error) {
	logErr := p.log.close()

	s.mu.Lock()
	defer s.mu.Unlock()
	p.reaped = true
	ps := p.cmd.ProcessState
	if ps != nil {
		if code := ps.ExitCode(); code >= 0 {
			p.status.ExitCode = &code
		}
		p.status.Signal = exitSignal(ps.Sys())
	} else if waitErr != nil {
		p.status.Err = waitErr.Error()
	}
	if logErr != nil && p.status.LogErr == "" {
		p.status.LogErr = logErr.Error()
	}
	state := domain.StateExited
	if !p.status.StopRequested && (ps == nil || !ps.Success()) {
		state = domain.StateFailed
	}
	s.finishLocked(p, state)
}

// cleanupGroup terminates processes left in a group after its leader exited,
// with sig and then SIGKILL. The group ID cannot be reused while members
// remain, so signalling a group that still exists only reaches this run's
// descendants.
func (s *Supervisor) cleanupGroup(pgid int, sig syscall.Signal) {
	if !groupExists(pgid) {
		return
	}
	_ = signalGroup(pgid, sig)
	if waitGroupGone(pgid, s.opts.StopGrace) {
		return
	}
	_ = signalGroup(pgid, syscall.SIGKILL)
	waitGroupGone(pgid, s.opts.KillWait)
}

func waitGroupGone(pgid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for groupExists(pgid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// Stop asks the run to stop: SIGTERM (SIGHUP for interactive processes) to
// its process group, then SIGKILL after
// StopGrace (immediately with Force). It returns once the run has finished.
// If ctx ends first, Stop returns ctx's error and the stop continues in the
// background. If the run is still alive KillWait after SIGKILL, its state
// becomes unknown and Stop returns an error.
func (s *Supervisor) Stop(ctx context.Context, id domain.ProcessID, opts app.StopOptions) error {
	p, err := s.launchedProc(ctx, id)
	if err != nil {
		return err
	}
	if p.status.State.Terminal() {
		s.mu.Unlock()
		return nil
	}
	first := !p.status.StopRequested
	p.status.StopRequested = true
	if p.status.State == domain.StateRunning {
		s.setStateLocked(p, domain.StateStopping)
	}
	switch {
	case opts.Force:
		s.signalLocked(p, syscall.SIGKILL)
	case first:
		s.signalLocked(p, p.stopSignal)
	}
	s.mu.Unlock()

	if !opts.Force {
		finished, err := waitDone(ctx, p.done, s.opts.StopGrace)
		if finished || err != nil {
			return err
		}
		s.mu.Lock()
		s.signalLocked(p, syscall.SIGKILL)
		s.mu.Unlock()
	}
	finished, err := waitDone(ctx, p.done, s.opts.KillWait)
	if finished || err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if p.status.State == domain.StateStopping {
		p.status.Err = "process did not exit after SIGKILL"
		s.setStateLocked(p, domain.StateUnknown)
	}
	return fmt.Errorf("stop %s: process did not exit after SIGKILL", id)
}

// launchedProc returns the run with s.mu held, waiting first if it is still
// being launched.
func (s *Supervisor) launchedProc(ctx context.Context, id domain.ProcessID) (*proc, error) {
	for {
		s.mu.Lock()
		p, ok := s.procs[id]
		if !ok {
			s.mu.Unlock()
			return nil, fmt.Errorf("stop %s: %w", id, app.ErrNotFound)
		}
		if p.status.State != domain.StateStarting {
			return p, nil
		}
		s.mu.Unlock()
		select {
		case <-p.launched:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// waitDone waits until done is closed, timeout elapses, or ctx ends.
func waitDone(ctx context.Context, done <-chan struct{}, timeout time.Duration) (bool, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true, nil
	case <-timer.C:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// signalLocked signals the run's leader and its process group. It does nothing
// once the leader has been reaped, because its PID and group ID may then be
// reused by unrelated processes. The leader is signalled through os.Process,
// which uses a pidfd on Linux and so cannot hit a reused PID.
func (s *Supervisor) signalLocked(p *proc, sig syscall.Signal) {
	if p.cmd == nil || p.reaped {
		return
	}
	_ = p.cmd.Process.Signal(sig)
	_ = signalGroup(p.status.PID, sig)
}

// Status returns a snapshot of one run.
func (s *Supervisor) Status(id domain.ProcessID) (domain.ProcessStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.procs[id]
	if !ok {
		return domain.ProcessStatus{}, fmt.Errorf("status %s: %w", id, app.ErrNotFound)
	}
	return p.status, nil
}

// List returns snapshots of all known runs in start order.
func (s *Supervisor) List() []domain.ProcessStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]domain.ProcessStatus, 0, len(s.order))
	for _, id := range s.order {
		list = append(list, s.procs[id].status)
	}
	return list
}

// Logs returns up to maxLines of a run's most recent output. A negative
// maxLines returns everything kept in memory.
func (s *Supervisor) Logs(id domain.ProcessID, maxLines int) ([]domain.LogLine, error) {
	s.mu.Lock()
	p, ok := s.procs[id]
	s.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("logs %s: %w", id, app.ErrNotFound)
	}
	return p.output.last(maxLines), nil
}

// Subscribe delivers events published after the call.
func (s *Supervisor) Subscribe(buffer int) app.Subscription {
	return s.events.subscribe(buffer)
}

// Shutdown stops every unfinished run, waits for process group cleanup, and
// closes all subscriptions. Start fails afterwards.
func (s *Supervisor) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	var ids []domain.ProcessID
	for _, id := range slices.Backward(s.order) {
		if !s.procs[id].status.State.Terminal() {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()

	var wg sync.WaitGroup
	errs := make([]error, len(ids))
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.Stop(ctx, id, app.StopOptions{})
		}()
	}
	wg.Wait()

	monitorsDone := make(chan struct{})
	go func() {
		s.monitors.Wait()
		close(monitorsDone)
	}()
	select {
	case <-monitorsDone:
	case <-ctx.Done():
		errs = append(errs, fmt.Errorf("waiting for process cleanup: %w", ctx.Err()))
	}
	s.events.close()
	return errors.Join(errs...)
}

func (s *Supervisor) output(p *proc, stream domain.LogStream, text string) {
	line := domain.LogLine{Time: time.Now(), Stream: stream, Text: text}
	p.output.add(line)
	p.log.write(line)
	s.events.publish(domain.ProcessEvent{Type: domain.EventOutput, ID: p.id, Line: line})
}

func (s *Supervisor) setStateLocked(p *proc, state domain.ProcessState) {
	p.status.State = state
	s.publishLocked(p)
}

func (s *Supervisor) publishLocked(p *proc) {
	s.events.publish(domain.ProcessEvent{Type: domain.EventState, ID: p.id, Status: p.status})
}

// finishLocked moves a run to a terminal state and forgets old finished runs.
func (s *Supervisor) finishLocked(p *proc, state domain.ProcessState) {
	p.status.FinishedAt = time.Now()
	s.setStateLocked(p, state)
	if s.active[p.key] == p.id {
		delete(s.active, p.key)
	}
	close(p.done)
	s.pruneLocked(p.key)
}

// pruneLocked keeps at most KeepRuns finished runs of a definition.
func (s *Supervisor) pruneLocked(key string) {
	var finished []domain.ProcessID
	for _, id := range s.order {
		if p := s.procs[id]; p.key == key && p.status.State.Terminal() {
			finished = append(finished, id)
		}
	}
	excess := len(finished) - s.opts.KeepRuns
	if excess <= 0 {
		return
	}
	drop := map[domain.ProcessID]bool{}
	for _, id := range finished[:excess] {
		drop[id] = true
		delete(s.procs, id)
	}
	s.order = slices.DeleteFunc(s.order, func(id domain.ProcessID) bool { return drop[id] })
}

// mergeEnv applies overrides on top of base, replacing variables with the
// same name. Overrides are appended in sorted order for determinism.
func mergeEnv(base []string, overrides map[string]string) []string {
	env := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if _, ok := overrides[name]; !ok {
			env = append(env, kv)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(overrides)) {
		env = append(env, name+"="+overrides[name])
	}
	return env
}
