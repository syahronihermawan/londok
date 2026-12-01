package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/preflight"
)

// DefaultStartupGrace is how long StartWorkspace watches newly started
// processes before declaring the start successful. A process that fails
// within this window fails the whole start.
const DefaultStartupGrace = time.Second

// Options configures a WorkspaceService. Zero values select defaults.
type Options struct {
	// LookPath resolves bare executable names. Defaults to exec.LookPath.
	LookPath func(string) (string, error)
	// StartupGrace defaults to DefaultStartupGrace.
	StartupGrace time.Duration
	// Providers maps provider names to agent adapters.
	Providers map[string]AgentProvider
	// AgentDir holds per-session agent event files. Agents cannot start
	// without it.
	AgentDir string
	// HookCommand is the argv agent hooks run to record an event; the event
	// file is appended as "--events <path>".
	HookCommand []string
	// EventPoll defaults to DefaultEventPoll.
	EventPoll time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
	// Sessions, if set, records agent sessions durably. Recording is best
	// effort: a failure never affects the session.
	Sessions AgentSessionStore
	// RestartBackoff and RestartMaxBackoff bound the delay before an
	// automatic restart; ReadyPoll is how often ready checks run. They
	// default to DefaultRestartBackoff, DefaultRestartMaxBackoff, and
	// DefaultReadyPoll.
	RestartBackoff, RestartMaxBackoff, ReadyPoll time.Duration
}

// WorkspaceService starts and stops configured workspaces and processes.
type WorkspaceService struct {
	projects     projectList
	sup          Supervisor
	lookPath     func(string) (string, error)
	startupGrace time.Duration

	providers   map[string]AgentProvider
	agentDir    string
	hookCommand []string
	eventPoll   time.Duration
	now         func() time.Time
	agents      agentRegistry
	sessions    AgentSessionStore

	rt                                           *runtimeState
	restartBackoff, restartMaxBackoff, readyPoll time.Duration
}

// NewWorkspaceService returns a service for the given configured projects.
func NewWorkspaceService(projects []domain.Project, sup Supervisor, opts Options) *WorkspaceService {
	s := &WorkspaceService{
		projects:       projectList{list: projects},
		sup:            sup,
		lookPath:       opts.LookPath,
		startupGrace:   opts.StartupGrace,
		providers:      opts.Providers,
		agentDir:       opts.AgentDir,
		hookCommand:    opts.HookCommand,
		eventPoll:      opts.EventPoll,
		now:            opts.Now,
		sessions:       opts.Sessions,
		agents:         agentRegistry{runs: map[domain.AgentID]*agentRun{}, stop: make(chan struct{})},
		rt:             newRuntimeState(),
		restartBackoff: opts.RestartBackoff, restartMaxBackoff: opts.RestartMaxBackoff, readyPoll: opts.ReadyPoll,
	}
	if s.restartBackoff <= 0 {
		s.restartBackoff = DefaultRestartBackoff
	}
	if s.restartMaxBackoff <= 0 {
		s.restartMaxBackoff = DefaultRestartMaxBackoff
	}
	if s.readyPoll <= 0 {
		s.readyPoll = DefaultReadyPoll
	}
	if sub := sup.Subscribe(4096); sub != nil {
		go s.watchRuns(sub)
	}
	if s.lookPath == nil {
		s.lookPath = exec.LookPath
	}
	if s.startupGrace <= 0 {
		s.startupGrace = DefaultStartupGrace
	}
	if s.eventPoll <= 0 {
		s.eventPoll = DefaultEventPoll
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// StartOptions controls how processes are started.
type StartOptions struct {
	// SkipInteractive leaves interactive processes out of a workspace start,
	// for callers that cannot attach to them.
	SkipInteractive bool
	// TerminalSize is the initial size for interactive processes.
	TerminalSize domain.TerminalSize
	// Prompt is an initial prompt for an agent session.
	Prompt string
	// TaskID links an agent session to the task it was started for.
	TaskID domain.TaskID
	// Resume continues an earlier conversation of an interactive agent,
	// by its ID from ProjectService.Conversations; with Fork, a copy of it.
	Resume string
	Fork   bool
	// WorkDir, if set, replaces the configured working directory, for
	// example to run in a task's worktree.
	WorkDir string
	// WithDependencies also starts the processes a process depends on that
	// are not running; without it, StartProcess returns a
	// *DependenciesError instead.
	WithDependencies bool
}

// StartResult describes a successful workspace start.
type StartResult struct {
	// Started lists the runs launched, in start order. Some may already have
	// exited successfully (one-shot commands).
	Started []domain.ProcessID
	// Skipped lists processes with auto_start disabled.
	Skipped []string
	// SkippedInteractive lists interactive processes left out because of
	// StartOptions.SkipInteractive.
	SkippedInteractive []string
	// Problems lists processes of a workspace with dependencies that were
	// not started, or ended at once; the others keep running.
	Problems []ProcessProblem
}

// ProcessProblem pairs a process name with what went wrong.
type ProcessProblem struct {
	Process string
	Err     error
}

// StopResult reports the outcome of stopping one run.
type StopResult struct {
	ID  domain.ProcessID
	Err error
}

// PreflightError reports processes that cannot be launched. Nothing was started.
type PreflightError struct {
	Workspace string
	Problems  []ProcessProblem
}

func (e *PreflightError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "cannot start %s; nothing was started:", e.Workspace)
	for _, p := range e.Problems {
		fmt.Fprintf(&b, "\n  - %s: %v", p.Process, p.Err)
	}
	return b.String()
}

// StartupError reports a workspace start that failed after launching
// processes. Every process it had started was stopped again.
type StartupError struct {
	Workspace string
	// Failed lists the processes that failed to start or exited during the
	// startup grace period.
	Failed []ProcessProblem
	// Cause is set when the start was cancelled.
	Cause      error
	RolledBack []StopResult
}

func (e *StartupError) Error() string {
	var b strings.Builder
	if e.Cause != nil {
		fmt.Fprintf(&b, "start of %s interrupted: %v", e.Workspace, e.Cause)
	} else {
		fmt.Fprintf(&b, "start of %s failed:", e.Workspace)
	}
	for _, p := range e.Failed {
		fmt.Fprintf(&b, "\n  - %s: %v", p.Process, p.Err)
	}
	if len(e.RolledBack) > 0 {
		b.WriteString("\nrolled back:")
		for _, r := range e.RolledBack {
			if r.Err != nil {
				fmt.Fprintf(&b, "\n  - %s: stop failed: %v", r.ID, r.Err)
			} else {
				fmt.Fprintf(&b, "\n  - %s: stopped", r.ID)
			}
		}
	}
	return b.String()
}

func (e *StartupError) Unwrap() error { return e.Cause }

// StartWorkspace launches every auto_start process of a workspace in
// configuration order. All processes are checked before any is started. If a
// process fails to launch, or fails within the startup grace period, every
// process started so far is stopped in reverse order and a *StartupError is
// returned.
func (s *WorkspaceService) StartWorkspace(ctx context.Context, project, workspace string, opts StartOptions) (StartResult, error) {
	ws, err := s.workspace(project, workspace)
	if err != nil {
		return StartResult{}, err
	}
	name := project + "/" + workspace

	var result StartResult
	var defs []domain.ProcessDefinition
	for _, def := range ws.Processes {
		switch {
		case !def.AutoStart:
			result.Skipped = append(result.Skipped, def.Name)
		case opts.SkipInteractive && def.Mode == domain.ModeInteractive:
			result.SkippedInteractive = append(result.SkippedInteractive, def.Name)
		default:
			defs = append(defs, def)
		}
	}
	if usesDependencies(ws.Processes) {
		return s.startWorkspaceOrdered(ctx, project, ws, defs, opts, result)
	}
	specs, err := s.prepare(project, workspace, defs, opts.TerminalSize)
	var problems []ProcessProblem
	var perr *PreflightError
	if errors.As(err, &perr) {
		problems = perr.Problems
	} else if err != nil {
		return result, err
	}
	var agents []*preparedAgent
	for _, def := range ws.Agents {
		switch {
		case !def.AutoStart:
			result.Skipped = append(result.Skipped, def.Name)
		case opts.SkipInteractive:
			result.SkippedInteractive = append(result.SkippedInteractive, def.Name)
		default:
			p, err := s.prepareAgent(ctx, project, workspace, def, StartOptions{TerminalSize: opts.TerminalSize})
			if err != nil {
				problems = append(problems, ProcessProblem{def.Name, err})
				continue
			}
			agents = append(agents, p)
		}
	}
	if len(problems) > 0 {
		for _, p := range agents {
			p.discard()
		}
		return result, &PreflightError{Workspace: name, Problems: problems}
	}

	var started []domain.ProcessID
	for i, spec := range specs {
		s.resetRestarts(runKey(project, workspace, spec.Process))
		id, err := s.sup.Start(ctx, spec)
		if err != nil {
			for _, p := range agents {
				p.discard()
			}
			return result, s.rollback(ctx, &StartupError{Workspace: name, Failed: []ProcessProblem{{spec.Process, err}}}, started)
		}
		started = append(started, id)
		s.beginRun(project, workspace, defs[i], id)
	}
	for i, p := range agents {
		id, err := s.launchAgent(ctx, p)
		if err != nil {
			for _, rest := range agents[i+1:] {
				rest.discard()
			}
			return result, s.rollback(ctx, &StartupError{Workspace: name, Failed: []ProcessProblem{{p.spec.Process, err}}}, started)
		}
		started = append(started, domain.ProcessID(id))
	}

	timer := time.NewTimer(s.startupGrace)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return result, s.rollback(ctx, &StartupError{Workspace: name, Cause: ctx.Err()}, started)
	}

	var failed []ProcessProblem
	for i, id := range started {
		st, err := s.sup.Status(id)
		switch {
		case err != nil:
			failed = append(failed, ProcessProblem{specs[i].Process, err})
		case st.State == domain.StateFailed:
			failed = append(failed, ProcessProblem{specs[i].Process, errors.New(DescribeExit(st))})
		}
	}
	if len(failed) > 0 {
		return result, s.rollback(ctx, &StartupError{Workspace: name, Failed: failed}, started)
	}
	result.Started = started
	return result, nil
}

// rollback stops started processes in reverse order and returns serr. It
// keeps going even if ctx is cancelled, because leaving half a workspace
// running is the outcome a rollback exists to prevent; Stop is bounded by
// the supervisor's own timeouts.
func (s *WorkspaceService) rollback(ctx context.Context, serr *StartupError, started []domain.ProcessID) error {
	stopCtx := context.WithoutCancel(ctx)
	for i := len(started) - 1; i >= 0; i-- {
		err := s.sup.Stop(stopCtx, started[i], StopOptions{})
		serr.RolledBack = append(serr.RolledBack, StopResult{ID: started[i], Err: err})
	}
	return serr
}

// StopWorkspace stops every active run of a workspace in reverse start order.
func (s *WorkspaceService) StopWorkspace(ctx context.Context, project, workspace string, opts StopOptions) ([]StopResult, error) {
	if _, err := s.workspace(project, workspace); err != nil {
		return nil, err
	}
	s.rt.mu.Lock()
	var keys []string
	for k := range s.rt.procs {
		if strings.HasPrefix(k, project+"/"+workspace+"/") {
			keys = append(keys, k)
		}
	}
	s.rt.mu.Unlock()
	for _, k := range keys {
		parts := strings.SplitN(k, "/", 3)
		s.CancelRestart(parts[0], parts[1], parts[2])
	}
	list := s.sup.List()
	var results []StopResult
	var errs []error
	for i := len(list) - 1; i >= 0; i-- {
		st := list[i]
		if st.Project != project || st.Workspace != workspace || st.State.Terminal() {
			continue
		}
		err := s.sup.Stop(ctx, st.ID, opts)
		results = append(results, StopResult{ID: st.ID, Err: err})
		if err != nil {
			errs = append(errs, fmt.Errorf("stop %s: %w", st.ID, err))
		}
	}
	return results, errors.Join(errs...)
}

// StartProcess launches a single process definition, regardless of auto_start.
func (s *WorkspaceService) StartProcess(ctx context.Context, project, workspace, process string, opts StartOptions) (domain.ProcessID, error) {
	ws, err := s.workspace(project, workspace)
	if err != nil {
		return "", err
	}
	for _, def := range ws.Processes {
		if def.Name == process {
			if opts.WorkDir != "" {
				def.WorkingDir = opts.WorkDir
			}
			if len(def.DependsOn) > 0 {
				return s.startWithDependencies(ctx, project, ws, def, opts)
			}
			specs, err := s.prepare(project, workspace, []domain.ProcessDefinition{def}, opts.TerminalSize)
			if err != nil {
				return "", err
			}
			s.resetRestarts(runKey(project, workspace, process))
			id, err := s.sup.Start(ctx, specs[0])
			if err == nil {
				s.beginRun(project, workspace, def, id)
			}
			return id, err
		}
	}
	return "", fmt.Errorf("process %q in %s/%s: %w", process, project, workspace, ErrNotFound)
}

// StopProcess stops one run.
func (s *WorkspaceService) StopProcess(ctx context.Context, id domain.ProcessID, opts StopOptions) error {
	if st, err := s.sup.Status(id); err == nil {
		s.CancelRestart(st.Project, st.Workspace, st.Process)
	}
	return s.sup.Stop(ctx, id, opts)
}

// StopAll stops every running process and agent session at once, as quitting
// does, but leaves the service usable. Pending restarts are cancelled first,
// and a stopped process is not restarted.
func (s *WorkspaceService) StopAll(ctx context.Context, opts StopOptions) error {
	s.rt.mu.Lock()
	for _, ps := range s.rt.procs {
		if ps.timer != nil {
			ps.timer.Stop()
			ps.timer = nil
			ps.rt.RestartAt = time.Time{}
		}
	}
	s.rt.notify()
	s.rt.mu.Unlock()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	for _, st := range s.sup.List() {
		if st.State.Terminal() {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.sup.Stop(ctx, st.ID, opts); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Processes returns all known runs in start order.
func (s *WorkspaceService) Processes() []domain.ProcessStatus { return s.sup.List() }

// Status returns the status of one run.
func (s *WorkspaceService) Status(id domain.ProcessID) (domain.ProcessStatus, error) {
	return s.sup.Status(id)
}

// Logs returns up to maxLines of a run's most recent output.
func (s *WorkspaceService) Logs(id domain.ProcessID, maxLines int) ([]domain.LogLine, error) {
	return s.sup.Logs(id, maxLines)
}

// Attach connects to a running interactive process; see Supervisor.Attach.
func (s *WorkspaceService) Attach(ctx context.Context, id domain.ProcessID, size domain.TerminalSize) (TerminalSession, error) {
	return s.sup.Attach(ctx, id, size)
}

// Screen returns what an interactive process shows; see Supervisor.Screen.
func (s *WorkspaceService) Screen(id domain.ProcessID, scroll int) (TerminalScreen, error) {
	return s.sup.Screen(id, scroll)
}

// WriteTerminal types into an interactive process; see
// Supervisor.WriteTerminal.
func (s *WorkspaceService) WriteTerminal(id domain.ProcessID, p []byte) error {
	return s.sup.WriteTerminal(id, p)
}

// ResizeTerminal resizes an interactive process's terminal; see
// Supervisor.ResizeTerminal.
func (s *WorkspaceService) ResizeTerminal(id domain.ProcessID, size domain.TerminalSize) error {
	return s.sup.ResizeTerminal(id, size)
}

// Subscribe delivers process events; see Supervisor.Subscribe.
func (s *WorkspaceService) Subscribe(buffer int) Subscription { return s.sup.Subscribe(buffer) }

// Shutdown stops every running process and waits for agent sessions to be
// finalized. Call it on every exit path.
func (s *WorkspaceService) Shutdown(ctx context.Context) error {
	s.closeRuntime()
	err := s.sup.Shutdown(ctx)
	s.agents.stopOnce.Do(func() { close(s.agents.stop) })
	done := make(chan struct{})
	go func() {
		s.agents.watchers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		err = errors.Join(err, fmt.Errorf("waiting for agent sessions: %w", ctx.Err()))
	}
	return err
}

// SetProjects replaces the configured projects. Running processes keep the
// definitions they were started with.
func (s *WorkspaceService) SetProjects(projects []domain.Project) { s.projects.set(projects) }

func (s *WorkspaceService) workspace(project, workspace string) (domain.Workspace, error) {
	for _, p := range s.projects.all() {
		if p.Name != project {
			continue
		}
		if ws, ok := p.Workspace(workspace); ok {
			return ws, nil
		}
		return domain.Workspace{}, fmt.Errorf("workspace %q in project %q: %w", workspace, project, ErrNotFound)
	}
	return domain.Workspace{}, fmt.Errorf("project %q: %w", project, ErrNotFound)
}

// prepare runs pre-launch checks for every definition and returns launch
// specs only if all of them pass.
func (s *WorkspaceService) prepare(project, workspace string, defs []domain.ProcessDefinition, size domain.TerminalSize) ([]LaunchSpec, error) {
	var problems []ProcessProblem
	specs := make([]LaunchSpec, 0, len(defs))
	for _, def := range defs {
		if def.Mode != domain.ModeManaged && def.Mode != domain.ModeInteractive {
			problems = append(problems, ProcessProblem{def.Name, fmt.Errorf("unsupported mode %q", def.Mode)})
			continue
		}
		if err := preflight.CheckDir(def.WorkingDir); err != nil {
			problems = append(problems, ProcessProblem{def.Name, fmt.Errorf("working_dir: %w", err)})
			continue
		}
		exe, err := preflight.ResolveExecutable(def.Executable, def.WorkingDir, s.lookPath)
		if err != nil {
			problems = append(problems, ProcessProblem{def.Name, fmt.Errorf("executable: %w", err)})
			continue
		}
		specs = append(specs, LaunchSpec{
			Project:      project,
			Workspace:    workspace,
			Process:      def.Name,
			Mode:         def.Mode,
			Executable:   exe,
			Args:         def.Args,
			Dir:          def.WorkingDir,
			Env:          colorEnv(def),
			TerminalSize: size,
		})
	}
	if len(problems) > 0 {
		return nil, &PreflightError{Workspace: project + "/" + workspace, Problems: problems}
	}
	return specs, nil
}

// DescribeExit summarizes how a finished run ended.
func DescribeExit(st domain.ProcessStatus) string {
	switch {
	case st.ExitCode != nil:
		return fmt.Sprintf("exited with code %d", *st.ExitCode)
	case st.Signal != "":
		return "terminated by signal: " + st.Signal
	case st.Err != "":
		return st.Err
	default:
		return string(st.State)
	}
}

// colorEnv adds variables that ask a managed process for colored output,
// which most programs turn off when writing to a pipe. They are not added
// over the definition's own variables, when the definition opts out, or
// when the user asked for no color (NO_COLOR).
func colorEnv(def domain.ProcessDefinition) map[string]string {
	if def.Mode != domain.ModeManaged || def.NoColor || os.Getenv("NO_COLOR") != "" {
		return def.Env
	}
	if _, ok := def.Env["NO_COLOR"]; ok {
		return def.Env
	}
	env := maps.Clone(def.Env)
	if env == nil {
		env = map[string]string{}
	}
	for _, k := range []string{"FORCE_COLOR", "CLICOLOR_FORCE"} {
		if _, ok := env[k]; !ok {
			env[k] = "1"
		}
	}
	return env
}

// startWorkspaceOrdered starts a workspace whose processes depend on each
// other: in dependency order, waiting for readiness, and leaving processes
// that did start running when others do not (see startOrdered).
func (s *WorkspaceService) startWorkspaceOrdered(ctx context.Context, project string, ws domain.Workspace, defs []domain.ProcessDefinition, opts StartOptions, result StartResult) (StartResult, error) {
	full := s.withDependencies(project, ws, defs)
	started, problems, err := s.startOrdered(ctx, project, ws, full, opts.TerminalSize)
	if err != nil {
		var perr *PreflightError
		if errors.As(err, &perr) || len(started) == 0 {
			return result, err
		}
	}
	for _, def := range ws.Agents {
		if !def.AutoStart || opts.SkipInteractive {
			continue
		}
		p, err := s.prepareAgent(ctx, project, ws.Name, def, StartOptions{TerminalSize: opts.TerminalSize})
		if err == nil {
			var id domain.AgentID
			if id, err = s.launchAgent(ctx, p); err == nil {
				started = append(started, domain.ProcessID(id))
				continue
			}
		}
		problems = append(problems, ProcessProblem{def.Name, err})
	}
	// Report processes that ended at once, as a normal start does, unless
	// they are being restarted.
	select {
	case <-time.After(s.startupGrace):
	case <-ctx.Done():
	}
	for _, id := range started {
		st, err := s.sup.Status(id)
		if err != nil || st.State != domain.StateFailed {
			continue
		}
		latest, _ := s.latestRun(project, ws.Name, st.Process)
		rt := s.Runtime()[runKey(project, ws.Name, st.Process)]
		if latest.ID == id && rt.RestartAt.IsZero() {
			problems = append(problems, ProcessProblem{st.Process, errors.New(DescribeExit(st))})
		}
	}
	result.Started, result.Problems = started, problems
	return result, err
}

// startWithDependencies starts a process after the processes it depends on
// are ready, starting those that are not running if opts allows it.
func (s *WorkspaceService) startWithDependencies(ctx context.Context, project string, ws domain.Workspace, def domain.ProcessDefinition, opts StartOptions) (domain.ProcessID, error) {
	full := s.withDependencies(project, ws, []domain.ProcessDefinition{def})
	if len(full) > 1 && !opts.WithDependencies {
		var missing []string
		for _, d := range full {
			if d.Name != def.Name {
				missing = append(missing, d.Name)
			}
		}
		return "", &DependenciesError{Process: def.Name, Missing: missing}
	}
	for i := range full {
		if full[i].Name == def.Name {
			full[i] = def // keeps a WorkDir override
		}
	}
	started, problems, err := s.startOrdered(ctx, project, ws, full, opts.TerminalSize)
	for _, id := range started {
		if st, serr := s.sup.Status(id); serr == nil && st.Process == def.Name {
			return id, nil
		}
	}
	for _, p := range problems {
		if p.Process == def.Name {
			return "", fmt.Errorf("%s: %w", p.Process, p.Err)
		}
	}
	if err == nil {
		err = fmt.Errorf("%s was not started", def.Name)
	}
	return "", err
}
