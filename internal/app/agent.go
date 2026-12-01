package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/preflight"
)

const (
	// DefaultEventPoll is how often agent event files are read.
	DefaultEventPoll = 200 * time.Millisecond
	// eventsSuffix names the event files, one per agent process name.
	eventsSuffix = ".events.jsonl"
	// keepAgentRuns bounds finished agent runs kept in memory per agent.
	keepAgentRuns = 5
	// keepEventFiles bounds the event files kept per agent definition: its
	// own and those of its task instances.
	keepEventFiles = 20
	// maxEventLine bounds one recorded event.
	maxEventLine = 1 << 20
)

// maxEventFile bounds an event file: one larger is emptied when a run
// starts, since a run reads only what is recorded after it starts. It is a
// variable for tests.
var maxEventFile int64 = 8 << 20

// agentRun is one agent session. status is guarded by agents.mu; session is
// used only by the watcher; the other fields are set before the watcher
// starts and never change.
type agentRun struct {
	status     domain.AgentStatus
	provider   AgentProvider
	eventsPath string
	// offset is where this run's events start in eventsPath.
	offset int64
	// session is the provider session whose events are applied. It starts
	// as the one Londok launched and follows the conversation if the
	// provider continues it under another ID. It is empty until the first
	// event of a provider that assigns its own session IDs.
	session string
	// launchID is the ID Londok chose for the session; it names the event
	// file, and the session record if the provider never told its own.
	launchID string
}

// agentRegistry holds agent sessions.
type agentRegistry struct {
	mu    sync.Mutex
	runs  map[domain.AgentID]*agentRun
	order []domain.AgentID
	// watchers counts goroutines following event files.
	watchers sync.WaitGroup
	// stop is closed on shutdown so watchers finish even if a process
	// could not be confirmed stopped.
	stop     chan struct{}
	stopOnce sync.Once
}

// preparedAgent is an agent session ready to launch.
type preparedAgent struct {
	spec LaunchSpec
	run  *agentRun
}

// StartAgent starts an interactive agent session.
func (s *WorkspaceService) StartAgent(ctx context.Context, project, workspace, agent string, opts StartOptions) (domain.AgentID, error) {
	ws, err := s.workspace(project, workspace)
	if err != nil {
		return "", err
	}
	def, ok := ws.Agent(agent)
	if !ok {
		return "", fmt.Errorf("agent %q in %s/%s: %w", agent, project, workspace, ErrNotFound)
	}
	if opts.WorkDir != "" {
		def.WorkingDir = opts.WorkDir
	}
	p, err := s.prepareAgent(ctx, project, workspace, def, opts)
	if err != nil {
		return "", &PreflightError{Workspace: project + "/" + workspace, Problems: []ProcessProblem{{def.Name, err}}}
	}
	return s.launchAgent(ctx, p)
}

// prepareAgent checks an agent can be launched and creates its event file.
func (s *WorkspaceService) prepareAgent(ctx context.Context, project, workspace string, def domain.AgentDefinition, opts StartOptions) (*preparedAgent, error) {
	switch def.Mode {
	case domain.ModeInteractive:
	case domain.ModeHeadless:
		if opts.Prompt == "" {
			return nil, errors.New("headless agents run on a task: start them with work on a task")
		}
	default:
		return nil, fmt.Errorf("mode %q is not supported for agents", def.Mode)
	}
	provider, ok := s.providers[def.Provider]
	if !ok {
		return nil, fmt.Errorf("provider %q is not available", def.Provider)
	}
	if err := checkResume(provider, def, opts); err != nil {
		return nil, err
	}
	if s.agentDir == "" || len(s.hookCommand) == 0 {
		return nil, errors.New("agent support is not configured")
	}
	if err := provider.Validate(def); err != nil {
		return nil, err
	}
	if err := preflight.CheckDir(def.WorkingDir); err != nil {
		return nil, fmt.Errorf("working_dir: %w", err)
	}
	exe, err := preflight.ResolveExecutable(provider.Executable(), def.WorkingDir, s.lookPath)
	if err != nil {
		return nil, fmt.Errorf("executable: %w", err)
	}
	var prepared any
	if p, ok := provider.(AgentPreparer); ok {
		if prepared, err = p.Prepare(ctx, def, exe); err != nil {
			return nil, err
		}
	}

	if len(opts.Prompt) > MaxPrompt || strings.ContainsRune(opts.Prompt, 0) {
		return nil, fmt.Errorf("invalid prompt (at most %d bytes, no NUL)", MaxPrompt)
	}
	sessionID := newUUID()
	dir := filepath.Join(s.agentDir, project, workspace, def.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create agent event directory: %w", err)
	}
	// One event file per process name, kept across runs: a conversation may
	// outlive the run that started it (such as a Claude Code background
	// session) and keep recording into the file it was started with, where
	// a later run reads it. A conversation resumed by a run records with
	// that run's hooks (ADR-030).
	process := agentProcessName(def.Name, opts.TaskID)
	eventsPath := filepath.Join(dir, process+eventsSuffix)
	pruneEventFiles(dir, keepEventFiles-1, eventsPath)
	offset, err := openEventFile(eventsPath)
	if err != nil {
		return nil, fmt.Errorf("agent event file: %w", err)
	}

	hook := append(slices.Clone(s.hookCommand), "--events", eventsPath)
	launch, err := provider.Launch(def, LaunchRequest{SessionID: sessionID, Hook: hook, EventsPath: eventsPath, Dir: dir, Prompt: opts.Prompt, Prepared: prepared,
		Resume: opts.Resume, Fork: opts.Fork})
	if err == nil {
		launch.Env, err = agentEnv(def, launch.Env)
	}
	if err == nil {
		err = writeLaunchFiles(dir, launch.Files)
	}
	if err != nil {
		return nil, err
	}
	return &preparedAgent{
		spec: LaunchSpec{
			Project:      project,
			Workspace:    workspace,
			Process:      process,
			Mode:         processMode(def.Mode),
			Executable:   exe,
			Args:         launch.Args,
			Dir:          def.WorkingDir,
			Env:          launch.Env,
			TerminalSize: opts.TerminalSize,
		},
		run: &agentRun{
			provider:   provider,
			eventsPath: eventsPath,
			offset:     offset,
			session:    launch.SessionID,
			launchID:   sessionID,
			status: domain.AgentStatus{
				Project:           project,
				Workspace:         workspace,
				Agent:             def.Name,
				Provider:          def.Provider,
				ProviderSessionID: launch.SessionID,
				Mode:              def.Mode,
				TaskID:            opts.TaskID,
				State:             domain.AgentStarting,
			},
		},
	}, nil
}

// writeLaunchFiles writes the files a provider asked for into dir. Each is
// replaced whole, so a session starting meanwhile never reads half of one.
func writeLaunchFiles(dir string, files map[string][]byte) error {
	for name, data := range files {
		if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
			return fmt.Errorf("invalid launch file name %q", name)
		}
		tmp, err := os.CreateTemp(dir, ".tmp-"+name+"-*")
		if err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
		_, werr := tmp.Write(data)
		if err := errors.Join(werr, tmp.Close()); err != nil {
			os.Remove(tmp.Name())
			return fmt.Errorf("write %s: %w", name, err)
		}
		if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
			os.Remove(tmp.Name())
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

// checkResume checks that a resumed session can be started: by a provider
// that can continue conversations, for an interactive agent.
func checkResume(provider AgentProvider, def domain.AgentDefinition, opts StartOptions) error {
	switch {
	case opts.Resume == "" && opts.Fork:
		return errors.New("fork needs a conversation to resume")
	case opts.Resume == "":
		return nil
	case def.Mode != domain.ModeInteractive || opts.TaskID != 0:
		return errors.New("only an interactive agent outside a task can resume a conversation")
	}
	if _, ok := provider.(ConversationLister); !ok {
		return fmt.Errorf("the %s provider cannot resume conversations", def.Provider)
	}
	return nil
}

// agentEnv adds the definition's env to the provider's. A variable the
// provider sets is refused rather than overridden: the provider relies on
// it, for example to record the agent's events.
func agentEnv(def domain.AgentDefinition, provider map[string]string) (map[string]string, error) {
	if len(def.Env) == 0 {
		return provider, nil
	}
	env := maps.Clone(def.Env)
	for _, k := range slices.Sorted(maps.Keys(provider)) {
		if _, ok := env[k]; ok {
			return nil, fmt.Errorf("env %s is set by Londok for the %s provider and cannot be overridden", k, def.Provider)
		}
		env[k] = provider[k]
	}
	return env, nil
}

// agentProcessName names the process of an agent session. A session started
// for a task gets its own instance ("claude.t3"), so several tasks assigned
// to the same agent definition can run in parallel; the supervisor allows
// one active run per name.
func agentProcessName(agent string, task domain.TaskID) string {
	if task == 0 {
		return agent
	}
	return fmt.Sprintf("%s.t%d", agent, task)
}

// processMode is how an agent session's process runs: headless sessions
// need no terminal.
func processMode(m domain.Mode) domain.Mode {
	if m == domain.ModeHeadless {
		return domain.ModeManaged
	}
	return domain.ModeInteractive
}

// discard forgets an agent that was never launched. Its event file stays:
// it is shared with the agent's other runs.
func (p *preparedAgent) discard() {}

func (s *WorkspaceService) launchAgent(ctx context.Context, p *preparedAgent) (domain.AgentID, error) {
	pid, err := s.sup.Start(ctx, p.spec)
	if err != nil {
		p.discard()
		return "", err
	}
	st, err := s.sup.Status(pid)
	if err != nil {
		return "", err
	}
	run := p.run
	run.status.ID = domain.AgentID(pid)
	run.status.ProcessID = pid
	run.status.Run = st.Run
	run.status.StartedAt = s.now()

	r := &s.agents
	r.mu.Lock()
	r.runs[run.status.ID] = run
	r.order = append(r.order, run.status.ID)
	r.pruneLocked(run.status.Project, run.status.Workspace, run.status.Agent)
	r.watchers.Add(1)
	st0 := run.status
	r.mu.Unlock()
	s.recordSession(st0)
	go s.watchAgent(run)
	return run.status.ID, nil
}

// watchAgent follows a session's event file until its process has finished.
func (s *WorkspaceService) watchAgent(run *agentRun) {
	defer s.agents.watchers.Done()
	f, err := os.Open(run.eventsPath)
	if err == nil {
		_, err = f.Seek(run.offset, io.SeekStart)
	}
	if err != nil {
		s.updateAgent(run, func(st *domain.AgentStatus) {
			st.State, st.Detail = domain.AgentUnknown, "cannot read agent events: "+err.Error()
		})
	} else {
		defer f.Close()
	}
	reader := &eventReader{f: f}
	ticker := time.NewTicker(s.eventPoll)
	defer ticker.Stop()
	for {
		s.applyEvents(run, reader.next())
		st, err := s.sup.Status(run.status.ProcessID)
		if err != nil || st.State.Terminal() {
			// Read events recorded just before the process exited.
			s.applyEvents(run, reader.next())
			s.finishAgent(run, st, err)
			return
		}
		select {
		case <-ticker.C:
		case <-s.agents.stop:
			s.applyEvents(run, reader.next())
			st, err := s.sup.Status(run.status.ProcessID)
			s.finishAgent(run, st, err)
			return
		}
	}
}

// eventReader returns complete new lines from a growing file.
type eventReader struct {
	f       *os.File
	partial []byte
}

func (r *eventReader) next() [][]byte {
	if r.f == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(r.f, 4*maxEventLine))
	if err != nil || len(data) == 0 {
		return nil
	}
	data = append(r.partial, data...)
	var lines [][]byte
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		if i > 0 {
			lines = append(lines, data[:i])
		}
		data = data[i+1:]
	}
	r.partial = nil
	if len(data) <= maxEventLine {
		r.partial = slices.Clone(data)
	}
	return lines
}

func (s *WorkspaceService) applyEvents(run *agentRun, lines [][]byte) {
	for _, line := range lines {
		ev, err := run.provider.ParseEvent(line)
		if err != nil {
			continue // malformed records carry no reliable state
		}
		if run.session == "" && ev.SessionID != "" && !ev.Subagent {
			// The provider assigns session IDs: the first main session's
			// event tells this one.
			run.session = ev.SessionID
			s.updateAgent(run, func(st *domain.AgentStatus) { st.ProviderSessionID = ev.SessionID })
			s.recordSession(s.agentStatus(run))
		}
		if ev.SessionID != "" && ev.SessionID != run.session {
			// A provider may continue the conversation under a new session
			// ID (after clearing or resuming it, or moving it to the
			// background). Only this run's hooks write to this file, and a
			// prompt shows where the user works now: follow it.
			if ev.Kind != domain.AgentEventPromptSubmitted || ev.Subagent {
				continue // another session's event
			}
			run.session = ev.SessionID
		}
		now := s.now()
		s.updateAgent(run, func(st *domain.AgentStatus) {
			if ev.Subagent {
				return
			}
			st.LastEventAt = now
			next := domain.NextAgentStateFor(st.Mode, st.State, ev)
			if st.Mode == domain.ModeHeadless && ev.Kind == domain.AgentEventPermissionRequired {
				// Nobody can answer in a headless session: the provider
				// denied it. Keep track so the review shows it.
				if tool := deniedName(ev); tool != "" && !slices.Contains(st.Denied, tool) {
					st.Denied = append(st.Denied, tool)
				}
				st.Detail = deniedDetail(st.Denied)
			} else if st.Mode == domain.ModeHeadless && next.Terminal() && len(st.Denied) > 0 {
				// The denials matter more than how the session ended.
				st.Detail = deniedDetail(st.Denied)
			} else if next != st.State || ev.Kind != domain.AgentEventOther {
				st.Detail = eventDetail(ev)
			}
			st.State = next
		})
	}
}

func deniedDetail(tools []string) string {
	if len(tools) == 0 {
		return "an action was denied"
	}
	return "denied: " + strings.Join(tools, ", ")
}

// eventDetail is a short, provider-neutral explanation of an event.
func eventDetail(ev domain.AgentEvent) string {
	switch ev.Kind {
	case domain.AgentEventPermissionRequired:
		var d string
		if ev.Tool != "" {
			d = ev.Tool + " needs permission"
		} else {
			d = "needs permission"
		}
		if ev.Target != "" {
			d += ": " + ev.Target
		}
		return d
	case domain.AgentEventToolStarted:
		return ev.Tool
	case domain.AgentEventSessionEnded, domain.AgentEventWorking:
		return ev.Detail
	}
	return ""
}

// deniedName names a denied action in a headless session's review: the
// tool, and what it would have acted on.
func deniedName(ev domain.AgentEvent) string {
	if ev.Target == "" {
		return ev.Tool
	}
	return ev.Tool + " (" + ev.Target + ")"
}

// finishAgent records the end of a session once its process has finished.
// A session that did not report its own end is stopped if its process
// exited cleanly and failed otherwise.
func (s *WorkspaceService) finishAgent(run *agentRun, proc domain.ProcessStatus, statusErr error) {
	now := s.now()
	s.updateAgent(run, func(st *domain.AgentStatus) {
		st.FinishedAt = now
		headless := st.Mode == domain.ModeHeadless
		if headless && len(st.Denied) > 0 {
			st.Detail = deniedDetail(st.Denied)
		}
		failed := statusErr == nil && proc.State == domain.StateFailed
		if st.State.Terminal() && !(headless && failed) {
			return
		}
		switch {
		case statusErr != nil:
			st.State, st.Detail = domain.AgentUnknown, "process status unavailable"
		case !proc.State.Terminal():
			// Shutting down, but the process could not be confirmed stopped.
			st.State, st.Detail = domain.AgentUnknown, "process "+string(proc.State)
		case proc.State == domain.StateExited && headless:
			// The session ran to its end. That is all it means: whether
			// the task succeeded is for the user to review.
			st.State = domain.AgentCompleted
		case proc.State == domain.StateExited:
			st.State, st.Detail = domain.AgentStopped, ""
		default:
			st.State, st.Detail = domain.AgentFailed, DescribeExit(proc)
		}
	})
	s.updateAgent(run, func(st *domain.AgentStatus) {
		if st.ProviderSessionID == "" {
			// The provider never told its own ID; record the session anyway.
			st.ProviderSessionID = run.launchID
		}
	})
	s.recordSession(s.agentStatus(run))
}

// agentStatus returns a copy of a session's status.
func (s *WorkspaceService) agentStatus(run *agentRun) domain.AgentStatus {
	s.agents.mu.Lock()
	defer s.agents.mu.Unlock()
	return run.status
}

// recordSession saves an agent session record, if a store is configured.
// Recording is best effort: the in-memory status stays authoritative.
func (s *WorkspaceService) recordSession(st domain.AgentStatus) {
	if s.sessions == nil || st.ProviderSessionID == "" {
		return // a session is recorded once its ID is known
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.sessions.SaveAgentSession(ctx, domain.AgentSessionRecord{
		ProviderSessionID: st.ProviderSessionID,
		AgentID:           st.ID,
		Provider:          st.Provider,
		Project:           st.Project,
		Workspace:         st.Workspace,
		Agent:             st.Agent,
		TaskID:            st.TaskID,
		StartedAt:         st.StartedAt,
		FinishedAt:        st.FinishedAt,
		State:             st.State,
	})
}

func (s *WorkspaceService) updateAgent(run *agentRun, f func(*domain.AgentStatus)) {
	s.agents.mu.Lock()
	defer s.agents.mu.Unlock()
	f(&run.status)
}

// Agents returns all known agent sessions in start order.
func (s *WorkspaceService) Agents() []domain.AgentStatus {
	r := &s.agents
	r.mu.Lock()
	defer r.mu.Unlock()
	list := make([]domain.AgentStatus, 0, len(r.order))
	for _, id := range r.order {
		list = append(list, r.runs[id].status)
	}
	return list
}

// pruneLocked keeps at most keepAgentRuns finished sessions per agent.
func (r *agentRegistry) pruneLocked(project, workspace, agent string) {
	var finished []domain.AgentID
	for _, id := range r.order {
		st := r.runs[id].status
		if st.Project == project && st.Workspace == workspace && st.Agent == agent && st.State.Terminal() {
			finished = append(finished, id)
		}
	}
	excess := len(finished) - keepAgentRuns
	if excess <= 0 {
		return
	}
	drop := map[domain.AgentID]bool{}
	for _, id := range finished[:excess] {
		drop[id] = true
		delete(r.runs, id)
	}
	r.order = slices.DeleteFunc(r.order, func(id domain.AgentID) bool { return drop[id] })
}

// openEventFile creates an event file if needed, emptying one larger than
// maxEventFile, and returns where the next event will be recorded.
func openEventFile(path string) (int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > maxEventFile {
		return 0, f.Truncate(0)
	}
	return info.Size(), nil
}

// pruneEventFiles deletes the least recently written event files in dir,
// keeping keep and never except. Files named by session, from Londok
// versions that wrote one per run, are pruned the same way.
func pruneEventFiles(dir string, keep int, except string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type file struct {
		name string
		mod  time.Time
	}
	var files []file
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), eventsSuffix) || filepath.Join(dir, e.Name()) == except {
			continue
		}
		if info, err := e.Info(); err == nil {
			files = append(files, file{e.Name(), info.ModTime()})
		}
	}
	slices.SortFunc(files, func(a, b file) int { return a.mod.Compare(b.mod) })
	for len(files) > max(keep, 0) {
		os.Remove(filepath.Join(dir, files[0].name))
		files = files[1:]
	}
}

// newUUID returns a random (version 4) UUID.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
