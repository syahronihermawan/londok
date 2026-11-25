package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/helloEmsah/devdock/internal/domain"
)

// What DevDock does around runs beyond starting and stopping them: start
// processes in dependency order once their dependencies are ready, check
// readiness, and restart processes that end, by policy. The supervisor is
// unaware of all of it; this watches its events.

// Restart limits: the delay doubles from RestartBackoff up to
// RestartMaxBackoff, and after RestartLimit restarts within restartWindow
// DevDock gives up.
const (
	DefaultRestartBackoff    = time.Second
	DefaultRestartMaxBackoff = 30 * time.Second
	DefaultReadyPoll         = 250 * time.Millisecond
	// RestartLimit is how many automatic restarts a process gets within
	// restartWindow before DevDock gives up.
	RestartLimit  = 5
	restartWindow = 10 * time.Minute
)

// DependenciesError reports that a process cannot start because processes
// it depends on are not running. Start it with WithDependencies to start
// them too.
type DependenciesError struct {
	Process string
	Missing []string
}

func (e *DependenciesError) Error() string {
	return fmt.Sprintf("%s depends on %s, which %s not running", e.Process, strings.Join(e.Missing, ", "),
		map[bool]string{true: "is", false: "are"}[len(e.Missing) == 1])
}

type runtimeState struct {
	mu      sync.Mutex
	procs   map[string]*procState // by "project/workspace/process"
	changed chan struct{}         // closed and replaced on every change
	closing bool
}

type procState struct {
	rt domain.ProcessRuntime
	// run is the run readiness refers to; handled is the last ended run
	// the restart policy has seen.
	run, handled domain.ProcessID
	cancelCheck  context.CancelFunc
	logNeedle    string
	logHit       chan struct{}
	timer        *time.Timer
	restarts     []time.Time
}

func newRuntimeState() *runtimeState {
	return &runtimeState{procs: map[string]*procState{}, changed: make(chan struct{})}
}

func runKey(project, workspace, process string) string {
	return project + "/" + workspace + "/" + process
}

// get returns a process's state; the caller holds mu.
func (r *runtimeState) get(key string) *procState {
	ps := r.procs[key]
	if ps == nil {
		ps = &procState{}
		r.procs[key] = ps
	}
	return ps
}

// notify wakes waiters; the caller holds mu.
func (r *runtimeState) notify() {
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *runtimeState) wait() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changed
}

// Runtime returns what DevDock does around each process, keyed by
// "project/workspace/process".
func (s *WorkspaceService) Runtime() map[string]domain.ProcessRuntime {
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	out := make(map[string]domain.ProcessRuntime, len(s.rt.procs))
	for k, ps := range s.rt.procs {
		rt := ps.rt
		rt.WaitingFor = slices.Clone(rt.WaitingFor)
		out[k] = rt
	}
	return out
}

func (s *WorkspaceService) setRuntime(key string, f func(*procState)) {
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	f(s.rt.get(key))
	s.rt.notify()
}

// beginRun records a new run and checks its readiness in the background.
// A process without a check is ready once it has run for the startup grace
// period.
func (s *WorkspaceService) beginRun(project, workspace string, def domain.ProcessDefinition, id domain.ProcessID) {
	key := runKey(project, workspace, def.Name)
	ctx, cancel := context.WithCancel(context.Background())
	hit := make(chan struct{})
	s.rt.mu.Lock()
	ps := s.rt.get(key)
	if ps.cancelCheck != nil {
		ps.cancelCheck()
	}
	ps.run, ps.cancelCheck, ps.logNeedle, ps.logHit = id, cancel, def.Ready.Log, hit
	ps.rt.Readiness, ps.rt.WaitingFor = domain.RunChecking, nil
	if def.Ready.IsZero() {
		ps.rt.Reason = ""
	} else {
		ps.rt.Reason = "checking: " + def.Ready.String()
	}
	s.rt.notify()
	s.rt.mu.Unlock()
	go s.checkReady(ctx, key, def, id, hit)
}

func (s *WorkspaceService) checkReady(ctx context.Context, key string, def domain.ProcessDefinition, id domain.ProcessID, hit chan struct{}) {
	finish := func(r domain.RunReadiness, reason string) {
		s.setRuntime(key, func(ps *procState) {
			if ps.run == id {
				ps.rt.Readiness, ps.rt.Reason = r, reason
			}
		})
	}
	ended := func() bool {
		st, err := s.sup.Status(id)
		return err != nil || st.State.Terminal()
	}
	if def.Ready.IsZero() {
		select {
		case <-ctx.Done():
		case <-time.After(s.startupGrace):
			if !ended() {
				finish(domain.RunReady, "")
			}
		}
		return
	}
	// A log line may have arrived before the check began.
	if def.Ready.Log != "" {
		if lines, err := s.sup.Logs(id, 1000); err == nil && slices.ContainsFunc(lines, func(l domain.LogLine) bool {
			return strings.Contains(l.Text, def.Ready.Log)
		}) {
			finish(domain.RunReady, "ready: "+def.Ready.String())
			return
		}
	}
	deadline := time.NewTimer(def.Ready.Wait())
	defer deadline.Stop()
	tick := time.NewTicker(s.readyPoll)
	defer tick.Stop()
	for {
		if def.Ready.Log == "" && probe(ctx, def.Ready) {
			finish(domain.RunReady, "ready: "+def.Ready.String())
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-hit:
			finish(domain.RunReady, "ready: "+def.Ready.String())
			return
		case <-deadline.C:
			finish(domain.RunTimedOut, fmt.Sprintf("not ready after %s: %s", def.Ready.Wait(), def.Ready.String()))
			return
		case <-tick.C:
			if ended() {
				finish(domain.RunNotScheduled, "ended before it was ready")
				return
			}
		}
	}
}

// probe runs a port or HTTP check once.
func probe(ctx context.Context, c domain.ReadyCheck) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	switch {
	case c.Port != 0:
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort("localhost", strconv.Itoa(c.Port)))
		if err != nil {
			return false
		}
		conn.Close()
		return true
	case c.HTTP != "":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.HTTP, nil)
		if err != nil {
			return false
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode >= 200 && resp.StatusCode < 300
	}
	return false
}

// watchRuns follows the supervisor's events for log checks and restarts.
func (s *WorkspaceService) watchRuns(sub Subscription) {
	defer sub.Close()
	for ev := range sub.Events() {
		switch ev.Type {
		case domain.EventOutput:
			s.matchLog(ev)
		case domain.EventState:
			if ev.Status.State.Terminal() {
				s.runEnded(ev.Status)
			}
		case domain.EventLagged:
			for _, st := range s.sup.List() {
				if st.State.Terminal() {
					s.runEnded(st)
				}
			}
		}
	}
}

func (s *WorkspaceService) matchLog(ev domain.ProcessEvent) {
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	for _, ps := range s.rt.procs {
		if ps.run == ev.ID && ps.logNeedle != "" && ps.logHit != nil && strings.Contains(ev.Line.Text, ps.logNeedle) {
			close(ps.logHit)
			ps.logHit = nil
		}
	}
}

// runEnded applies the restart policy to a run that ended.
func (s *WorkspaceService) runEnded(st domain.ProcessStatus) {
	def, ok := s.processDef(st.Project, st.Workspace, st.Process)
	key := runKey(st.Project, st.Workspace, st.Process)
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	ps := s.rt.get(key)
	if ps.run != st.ID || ps.handled == st.ID {
		return // an older run, or one already handled
	}
	ps.handled = st.ID
	if ps.cancelCheck != nil {
		ps.cancelCheck()
	}
	if !ok || !willRestart(def, st) || s.rt.closing {
		return
	}
	now := s.now()
	ps.restarts = slices.DeleteFunc(ps.restarts, func(t time.Time) bool { return now.Sub(t) > restartWindow })
	ended := DescribeExit(st)
	if len(ps.restarts) >= RestartLimit {
		ps.rt.GaveUp, ps.rt.RestartAt = true, time.Time{}
		ps.rt.Reason = fmt.Sprintf("%s; gave up after %d restarts in %s", ended, len(ps.restarts), restartWindow)
		s.rt.notify()
		return
	}
	delay := min(s.restartBackoff<<len(ps.restarts), s.restartMaxBackoff)
	ps.rt.RestartAt = now.Add(delay)
	ps.rt.Reason = ended + "; restarting"
	ps.timer = time.AfterFunc(delay, func() { s.restart(st.Project, st.Workspace, st.Process, ps) })
	s.rt.notify()
}

func (s *WorkspaceService) restart(project, workspace, process string, ps *procState) {
	s.rt.mu.Lock()
	if ps.timer == nil || s.rt.closing {
		s.rt.mu.Unlock()
		return // cancelled
	}
	ps.timer = nil
	ps.restarts = append(ps.restarts, s.now())
	ps.rt.Restarts, ps.rt.RestartAt = len(ps.restarts), time.Time{}
	s.rt.notify()
	s.rt.mu.Unlock()

	def, ok := s.processDef(project, workspace, process)
	fail := func(err error) {
		s.setRuntime(runKey(project, workspace, process), func(ps *procState) {
			ps.rt.GaveUp, ps.rt.Reason = true, "restart failed: "+err.Error()
		})
	}
	if !ok {
		fail(errors.New("it is no longer configured"))
		return
	}
	specs, err := s.prepare(project, workspace, []domain.ProcessDefinition{def}, domain.TerminalSize{})
	if err != nil {
		fail(err)
		return
	}
	id, err := s.sup.Start(context.Background(), specs[0])
	if err != nil {
		fail(err)
		return
	}
	s.beginRun(project, workspace, def, id)
}

// CancelRestart cancels a pending automatic restart.
func (s *WorkspaceService) CancelRestart(project, workspace, process string) bool {
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	ps, ok := s.rt.procs[runKey(project, workspace, process)]
	if !ok || ps.timer == nil {
		return false
	}
	ps.timer.Stop()
	ps.timer = nil
	ps.rt.RestartAt, ps.rt.Reason = time.Time{}, "restart cancelled"
	s.rt.notify()
	return true
}

// resetRestarts starts a process's restart count over, when it is started
// by hand.
func (s *WorkspaceService) resetRestarts(key string) {
	s.setRuntime(key, func(ps *procState) {
		if ps.timer != nil {
			ps.timer.Stop()
			ps.timer = nil
		}
		ps.restarts, ps.rt.Restarts, ps.rt.GaveUp, ps.rt.RestartAt = nil, 0, false, time.Time{}
	})
}

// closeRuntime cancels pending restarts and checks for shutdown.
func (s *WorkspaceService) closeRuntime() {
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	s.rt.closing = true
	for _, ps := range s.rt.procs {
		if ps.timer != nil {
			ps.timer.Stop()
			ps.timer = nil
			ps.rt.RestartAt = time.Time{}
		}
		if ps.cancelCheck != nil {
			ps.cancelCheck()
		}
	}
	s.rt.notify()
}

func (s *WorkspaceService) processDef(project, workspace, process string) (domain.ProcessDefinition, bool) {
	ws, err := s.workspace(project, workspace)
	if err != nil {
		return domain.ProcessDefinition{}, false
	}
	for _, d := range ws.Processes {
		if d.Name == process {
			return d, true
		}
	}
	return domain.ProcessDefinition{}, false
}

// LatestRun returns a process's most recent run.
func (s *WorkspaceService) LatestRun(project, workspace, process string) (domain.ProcessStatus, bool) {
	return s.latestRun(project, workspace, process)
}

// latestRun returns a process's most recent run.
func (s *WorkspaceService) latestRun(project, workspace, process string) (domain.ProcessStatus, bool) {
	var last domain.ProcessStatus
	found := false
	for _, st := range s.sup.List() {
		if st.Project == project && st.Workspace == workspace && st.Process == process && (!found || st.Run >= last.Run) {
			last, found = st, true
		}
	}
	return last, found
}

// withDependencies returns defs with the processes they depend on,
// directly or not, that are not running, in configuration order.
func (s *WorkspaceService) withDependencies(project string, ws domain.Workspace, defs []domain.ProcessDefinition) []domain.ProcessDefinition {
	want := map[string]bool{}
	var add func(name string)
	add = func(name string) {
		if want[name] {
			return
		}
		want[name] = true
		def, _ := processDefIn(ws, name)
		for _, dep := range def.DependsOn {
			if st, ok := s.latestRun(project, ws.Name, dep); !ok || st.State.Terminal() {
				add(dep)
			}
		}
	}
	for _, d := range defs {
		add(d.Name)
	}
	var out []domain.ProcessDefinition
	for _, d := range ws.Processes {
		if want[d.Name] {
			out = append(out, d)
		}
	}
	return out
}

func processDefIn(ws domain.Workspace, name string) (domain.ProcessDefinition, bool) {
	for _, d := range ws.Processes {
		if d.Name == name {
			return d, true
		}
	}
	return domain.ProcessDefinition{}, false
}

// startOrdered starts processes once the ones they depend on are ready.
// A process whose dependency ends or does not become ready in time is not
// started, and neither is anything depending on it; the processes already
// started keep running, so the problem can be looked into.
func (s *WorkspaceService) startOrdered(ctx context.Context, project string, ws domain.Workspace, defs []domain.ProcessDefinition, size domain.TerminalSize) ([]domain.ProcessID, []ProcessProblem, error) {
	specs, err := s.prepare(project, ws.Name, defs, size)
	if err != nil {
		return nil, nil, err
	}
	byName := map[string]LaunchSpec{}
	for _, sp := range specs {
		byName[sp.Process] = sp
	}
	pending := slices.Clone(defs)
	blocked := map[string]string{}
	var started []domain.ProcessID
	var problems []ProcessProblem
	for len(pending) > 0 {
		wake := s.rt.wait()
		progress := false
		queued := map[string]bool{}
		for _, def := range pending {
			queued[def.Name] = true
		}
		var still []domain.ProcessDefinition
		for _, def := range pending {
			key := runKey(project, ws.Name, def.Name)
			var waiting []string
			reason := ""
			for _, dep := range def.DependsOn {
				if why, ok := blocked[dep]; ok {
					reason = dep + " was not started (" + why + ")"
					break
				}
				if queued[dep] {
					waiting = append(waiting, dep) // started later in this round or the next
					continue
				}
				r, why := s.depReady(project, ws.Name, dep)
				switch r {
				case domain.RunReady:
				case domain.RunTimedOut, domain.RunNotScheduled:
					reason = dep + " is not ready: " + why
				default:
					waiting = append(waiting, dep)
				}
				if reason != "" {
					break
				}
			}
			switch {
			case reason != "":
				blocked[def.Name] = reason
				problems = append(problems, ProcessProblem{def.Name, errors.New("not started: " + reason)})
				s.setRuntime(key, func(ps *procState) {
					ps.rt.Readiness, ps.rt.WaitingFor, ps.rt.Reason = domain.RunNotScheduled, nil, "not started: "+reason
				})
				progress = true
			case len(waiting) > 0:
				s.setRuntime(key, func(ps *procState) {
					ps.rt.Readiness, ps.rt.WaitingFor, ps.rt.Reason = domain.RunWaiting, waiting, "waiting for "+strings.Join(waiting, ", ")
				})
				still = append(still, def)
			default:
				s.resetRestarts(key)
				id, err := s.sup.Start(ctx, byName[def.Name])
				if err != nil {
					blocked[def.Name] = err.Error()
					problems = append(problems, ProcessProblem{def.Name, err})
					s.setRuntime(key, func(ps *procState) {
						ps.rt.Readiness, ps.rt.WaitingFor, ps.rt.Reason = domain.RunNotScheduled, nil, "start failed: "+err.Error()
					})
				} else {
					started = append(started, id)
					s.beginRun(project, ws.Name, def, id)
				}
				progress = true
			}
		}
		pending = still
		if len(pending) == 0 || progress {
			continue
		}
		select {
		case <-wake:
		case <-ctx.Done():
			for _, def := range pending {
				s.setRuntime(runKey(project, ws.Name, def.Name), func(ps *procState) {
					ps.rt.Readiness, ps.rt.WaitingFor, ps.rt.Reason = domain.RunNotScheduled, nil, "start cancelled"
				})
			}
			return started, problems, ctx.Err()
		}
	}
	return started, problems, nil
}

// depReady reports whether a dependency's latest run is ready.
func (s *WorkspaceService) depReady(project, workspace, dep string) (domain.RunReadiness, string) {
	st, ok := s.latestRun(project, workspace, dep)
	if !ok {
		return domain.RunNotScheduled, "it is not running"
	}
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	ps := s.rt.get(runKey(project, workspace, dep))
	if st.State.Terminal() {
		// A dependency that will be restarted is waited for, until DevDock
		// gives up on it.
		if def, ok := s.processDef(project, workspace, dep); ok && willRestart(def, st) && !ps.rt.GaveUp && !s.rt.closing {
			return domain.RunWaiting, "restarting"
		}
		return domain.RunNotScheduled, "it " + DescribeExit(st)
	}
	if ps.run != st.ID {
		// Its check has not begun yet (it was just started), unless it was
		// started some other way long ago: then it counts as ready.
		if !st.StartedAt.IsZero() && s.now().Sub(st.StartedAt) > 2*s.startupGrace {
			return domain.RunReady, ""
		}
		return domain.RunWaiting, "starting"
	}
	return ps.rt.Readiness, ps.rt.Reason
}

// usesDependencies reports whether any of defs depends on another process.
func usesDependencies(defs []domain.ProcessDefinition) bool {
	return slices.ContainsFunc(defs, func(d domain.ProcessDefinition) bool { return len(d.DependsOn) > 0 })
}

// willRestart reports whether a run that ended is restarted by policy.
func willRestart(def domain.ProcessDefinition, st domain.ProcessStatus) bool {
	return !st.StopRequested && def.Mode == domain.ModeManaged &&
		(def.Restart == domain.RestartAlways || (def.Restart == domain.RestartOnFailure && st.State == domain.StateFailed))
}
