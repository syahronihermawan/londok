package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helloEmsah/devdock/internal/domain"
)

// fakeProvider records what it was asked to launch and parses events of the
// form "<kind> <session> [tool] [sub]".
type fakeProvider struct {
	mu        sync.Mutex
	sessionID string
	hook      []string
	dir       string
	validate  error
	launchErr error
	prompt    string
	// ownSessions makes the provider assign session IDs, as opencode does.
	ownSessions bool
	files       map[string][]byte
	// agents are the provider's own agents, for preparer.
	agents   []string
	prepared any
	// resume and fork are the last launch's.
	resume string
	fork   bool
}

func (p *fakeProvider) Executable() string { return "fakeagent" }

func (p *fakeProvider) Info() ProviderInfo {
	return ProviderInfo{PermissionModes: []PermissionMode{{Name: "careful", Hint: "asks"}, {Name: "risky", Hint: "does not ask"}}}
}

func (p *fakeProvider) Validate(domain.AgentDefinition) error { return p.validate }

func (p *fakeProvider) Launch(def domain.AgentDefinition, req LaunchRequest) (AgentLaunch, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessionID, p.hook, p.prompt, p.dir = req.SessionID, req.Hook, req.Prompt, req.Dir
	p.prepared, p.resume, p.fork = req.Prepared, req.Resume, req.Fork
	if p.launchErr != nil {
		return AgentLaunch{}, p.launchErr
	}
	launch := AgentLaunch{Args: []string{"--session", req.SessionID}, Env: map[string]string{"A": "1"}, Files: p.files}
	if !p.ownSessions {
		launch.SessionID = req.SessionID
	}
	return launch, nil
}

// preparer is a fakeProvider that checks the agent a definition chose.
type preparer struct{ *fakeProvider }

func (p preparer) Prepare(ctx context.Context, def domain.AgentDefinition, exe string) (any, error) {
	if !slices.Contains(p.agents, def.ProviderAgent) {
		return nil, fmt.Errorf("no agent %q", def.ProviderAgent)
	}
	return exe + " " + def.ProviderAgent, nil
}

func (p *fakeProvider) Risks(def domain.AgentDefinition) []domain.AgentRisk {
	if def.PermissionMode == "risky" {
		return []domain.AgentRisk{{Message: "risky mode", High: true, Confirm: true}}
	}
	return nil
}

func (p *fakeProvider) ParseEvent(line []byte) (domain.AgentEvent, error) {
	f := strings.Fields(string(line))
	if len(f) < 2 {
		return domain.AgentEvent{}, errors.New("bad event")
	}
	ev := domain.AgentEvent{Kind: domain.AgentEventKind(f[0]), SessionID: f[1]}
	if len(f) > 2 {
		// "tool" or "tool:target"
		ev.Tool, ev.Target, _ = strings.Cut(f[2], ":")
	}
	ev.Subagent = len(f) > 3
	return ev, nil
}

func (p *fakeProvider) lastPrompt() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.prompt
}

func (p *fakeProvider) eventsPath() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.hook) < 2 {
		return ""
	}
	return p.hook[len(p.hook)-1]
}

func (p *fakeProvider) session() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessionID
}

// emit appends a recorded event, as the hook command would.
func emit(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeSupervisor) setState(id domain.ProcessID, state domain.ProcessState, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.statuses {
		if f.statuses[i].ID == id {
			f.statuses[i].State = state
			f.statuses[i].ExitCode = &code
		}
	}
}

func newAgentService(t *testing.T, sup Supervisor, prov *fakeProvider, agents ...domain.AgentDefinition) *WorkspaceService {
	t.Helper()
	projects := []domain.Project{{
		Name:       "app",
		Workspaces: []domain.Workspace{{Name: "dev", Agents: agents}},
	}}
	svc := NewWorkspaceService(projects, sup, Options{
		LookPath:     lookPath,
		StartupGrace: 10 * time.Millisecond,
		Providers:    map[string]AgentProvider{"fake": prov},
		AgentDir:     filepath.Join(t.TempDir(), "agents"),
		HookCommand:  []string{"/bin/devdock", "internal", "agent-hook"},
		EventPoll:    5 * time.Millisecond,
	})
	t.Cleanup(func() { svc.Shutdown(context.Background()) })
	return svc
}

func agentDef(name, dir string) domain.AgentDefinition {
	return domain.AgentDefinition{Name: name, Provider: "fake", Mode: domain.ModeInteractive, WorkingDir: dir}
}

func waitAgent(t *testing.T, svc *WorkspaceService, id domain.AgentID, cond func(domain.AgentStatus) bool) domain.AgentStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, st := range svc.Agents() {
			if st.ID == id && cond(st) {
				return st
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent %s never reached the expected state: %+v", id, svc.Agents())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func inState(s domain.AgentState) func(domain.AgentStatus) bool {
	return func(st domain.AgentStatus) bool { return st.State == s }
}

func TestAgentLifecycle(t *testing.T) {
	dir := t.TempDir()
	prov := &fakeProvider{}
	var spec LaunchSpec
	sup := &recordingSupervisor{fakeSupervisor: &fakeSupervisor{}, onStart: func(s LaunchSpec) { spec = s }}
	svc := newAgentService(t, sup, prov, agentDef("claude", dir))

	id, err := svc.StartAgent(context.Background(), "app", "dev", "claude", StartOptions{TerminalSize: domain.TerminalSize{Cols: 100, Rows: 30}})
	if err != nil {
		t.Fatal(err)
	}
	if id != "app/dev/claude#1" {
		t.Errorf("id = %s", id)
	}
	sid := prov.session()
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(sid) {
		t.Errorf("session id %q is not a v4 UUID", sid)
	}
	events := prov.eventsPath()
	if want := []string{"/bin/devdock", "internal", "agent-hook", "--events", events}; !slices.Equal(prov.hook, want) {
		t.Errorf("hook = %q", prov.hook)
	}
	if spec.Mode != domain.ModeInteractive || spec.Executable != "/usr/bin/fakeagent" || spec.Dir != dir ||
		spec.Process != "claude" || spec.Env["A"] != "1" || spec.TerminalSize.Cols != 100 || !slices.Equal(spec.Args, []string{"--session", sid}) {
		t.Errorf("launch spec = %+v", spec)
	}

	st := svc.Agents()[0]
	if st.State != domain.AgentStarting || st.ProviderSessionID != sid || st.ProcessID != domain.ProcessID(id) || st.Provider != "fake" {
		t.Errorf("initial status = %+v", st)
	}

	emit(t, events, "session_started "+sid)
	waitAgent(t, svc, id, inState(domain.AgentIdle))

	emit(t, events, "tool_started other-session Bash")    // ignored: another session
	emit(t, events, "tool_started "+sid+" Bash subagent") // ignored: subagent
	emit(t, events, "garbage")                            // ignored: malformed
	emit(t, events, "permission_required "+sid+" Write")
	st = waitAgent(t, svc, id, inState(domain.AgentWaitingForInput))
	if st.Detail != "Write needs permission" || st.LastEventAt.IsZero() {
		t.Errorf("status = %+v", st)
	}

	// A partial line is applied only once it is complete.
	f, _ := os.OpenFile(events, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("tool_finished " + sid)
	time.Sleep(30 * time.Millisecond)
	if st := svc.Agents()[0]; st.State != domain.AgentWaitingForInput {
		t.Errorf("partial line applied: %s", st.State)
	}
	f.WriteString("\n")
	f.Close()
	waitAgent(t, svc, id, inState(domain.AgentWorking))

	// The process exits without a session-end event: the session is stopped.
	if err := svc.StopProcess(context.Background(), domain.ProcessID(id), StopOptions{}); err != nil {
		t.Fatal(err)
	}
	st = waitAgent(t, svc, id, inState(domain.AgentStopped))
	if st.FinishedAt.IsZero() {
		t.Error("FinishedAt not set")
	}
}

// The provider may continue the conversation under a new session ID; the
// session the user last sent a prompt to is followed.
func TestAgentFollowsNewSession(t *testing.T) {
	prov := &fakeProvider{}
	svc := newAgentService(t, &fakeSupervisor{}, prov, agentDef("claude", t.TempDir()))
	id, err := svc.StartAgent(context.Background(), "app", "dev", "claude", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	events, sid := prov.eventsPath(), prov.session()
	emit(t, events, "session_started "+sid)
	emit(t, events, "session_started helper")
	emit(t, events, "session_started moved")
	waitAgent(t, svc, id, inState(domain.AgentIdle))

	emit(t, events, "prompt_submitted moved")
	waitAgent(t, svc, id, inState(domain.AgentWorking))
	emit(t, events, "session_ended "+sid)   // ignored: no longer followed
	emit(t, events, "session_ended helper") // ignored: never followed
	emit(t, events, "permission_required moved Write")
	st := waitAgent(t, svc, id, inState(domain.AgentWaitingForInput))
	if st.ProviderSessionID != sid {
		t.Errorf("ProviderSessionID = %s, want the launched %s", st.ProviderSessionID, sid)
	}

	// A prompt in the first session follows it back.
	emit(t, events, "prompt_submitted "+sid)
	emit(t, events, "turn_finished moved") // ignored
	emit(t, events, "tool_started "+sid+" Read")
	st = waitAgent(t, svc, id, func(st domain.AgentStatus) bool { return st.Detail == "Read" })
	if st.State != domain.AgentWorking {
		t.Errorf("state = %s, want working", st.State)
	}
}

func TestAgentProcessFailure(t *testing.T) {
	prov := &fakeProvider{}
	fake := &fakeSupervisor{}
	svc := newAgentService(t, fake, prov, agentDef("claude", t.TempDir()))
	id, err := svc.StartAgent(context.Background(), "app", "dev", "claude", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fake.setState(domain.ProcessID(id), domain.StateFailed, 3)
	st := waitAgent(t, svc, id, inState(domain.AgentFailed))
	if st.Detail != "exited with code 3" {
		t.Errorf("detail = %q", st.Detail)
	}
}

func TestAgentSessionEndIsFinal(t *testing.T) {
	prov := &fakeProvider{}
	fake := &fakeSupervisor{}
	svc := newAgentService(t, fake, prov, agentDef("claude", t.TempDir()))
	id, _ := svc.StartAgent(context.Background(), "app", "dev", "claude", StartOptions{})
	emit(t, prov.eventsPath(), "session_ended "+prov.session())
	waitAgent(t, svc, id, inState(domain.AgentStopped))
	// A failing exit afterwards does not overwrite the reported end.
	fake.setState(domain.ProcessID(id), domain.StateFailed, 1)
	st := waitAgent(t, svc, id, func(st domain.AgentStatus) bool { return !st.FinishedAt.IsZero() })
	if st.State != domain.AgentStopped {
		t.Errorf("state = %s, want stopped", st.State)
	}
}

func TestStartAgentErrors(t *testing.T) {
	dir := t.TempDir()
	missingExe := &fakeProvider{}
	tests := []struct {
		name    string
		def     domain.AgentDefinition
		prov    *fakeProvider
		lookup  func(string) (string, error)
		wantErr string
	}{
		{"unknown provider", domain.AgentDefinition{Name: "a", Provider: "nope", Mode: domain.ModeInteractive, WorkingDir: dir}, &fakeProvider{}, nil, `provider "nope" is not available`},
		{"invalid options", agentDef("a", dir), &fakeProvider{validate: errors.New("bad option")}, nil, "bad option"},
		{"missing dir", agentDef("a", filepath.Join(dir, "nope")), &fakeProvider{}, nil, "working_dir:"},
		{"missing executable", agentDef("a", dir), missingExe, func(string) (string, error) { return "", errors.New("not found") }, "executable: not found"},
		{"launch error", agentDef("a", dir), &fakeProvider{launchErr: errors.New("cannot build args")}, nil, "cannot build args"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sup := &fakeSupervisor{}
			svc := newAgentService(t, sup, tt.prov, tt.def)
			if tt.lookup != nil {
				svc.lookPath = tt.lookup
			}
			_, err := svc.StartAgent(context.Background(), "app", "dev", "a", StartOptions{})
			var perr *PreflightError
			if !errors.As(err, &perr) || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want preflight error containing %q", err, tt.wantErr)
			}
			if sup.callLog() != "" {
				t.Errorf("supervisor called: %q", sup.callLog())
			}
			// The agent's event file is shared by its runs, so it stays,
			// with nothing recorded.
			if p := tt.prov.eventsPath(); p != "" {
				if data, _ := os.ReadFile(p); len(data) != 0 {
					t.Errorf("event file %s holds %q", p, data)
				}
			}
		})
	}

	svc := newAgentService(t, &fakeSupervisor{}, &fakeProvider{})
	if _, err := svc.StartAgent(context.Background(), "app", "dev", "missing", StartOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown agent: %v", err)
	}
	unconfigured := NewWorkspaceService([]domain.Project{{Name: "app", Workspaces: []domain.Workspace{{Name: "dev", Agents: []domain.AgentDefinition{agentDef("a", dir)}}}}},
		&fakeSupervisor{}, Options{LookPath: lookPath, Providers: map[string]AgentProvider{"fake": &fakeProvider{}}})
	if _, err := unconfigured.StartAgent(context.Background(), "app", "dev", "a", StartOptions{}); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Errorf("unconfigured: %v", err)
	}
}

func TestStartWorkspaceWithAgents(t *testing.T) {
	dir := t.TempDir()
	auto := agentDef("claude", dir)
	auto.AutoStart = true
	manual := agentDef("reviewer", dir)
	prov := &fakeProvider{}
	sup := &fakeSupervisor{}
	projects := []domain.Project{{Name: "app", Workspaces: []domain.Workspace{{
		Name:      "dev",
		Processes: []domain.ProcessDefinition{managed("web", dir)},
		Agents:    []domain.AgentDefinition{auto, manual},
	}}}}
	svc := NewWorkspaceService(projects, sup, Options{
		LookPath: lookPath, StartupGrace: 10 * time.Millisecond,
		Providers: map[string]AgentProvider{"fake": prov},
		AgentDir:  t.TempDir(), HookCommand: []string{"devdock"}, EventPoll: 5 * time.Millisecond,
	})
	defer svc.Shutdown(context.Background())

	res, err := svc.StartWorkspace(context.Background(), "app", "dev", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := sup.callLog(); got != "start web; start claude" {
		t.Errorf("calls = %q", got)
	}
	if len(res.Started) != 2 || !slices.Equal(res.Skipped, []string{"reviewer"}) || len(svc.Agents()) != 1 {
		t.Errorf("result = %+v, agents = %+v", res, svc.Agents())
	}

	sup2 := &fakeSupervisor{}
	svc2 := NewWorkspaceService(projects, sup2, Options{LookPath: lookPath, StartupGrace: 10 * time.Millisecond,
		Providers: map[string]AgentProvider{"fake": prov}, AgentDir: t.TempDir(), HookCommand: []string{"devdock"}})
	defer svc2.Shutdown(context.Background())
	res, err = svc2.StartWorkspace(context.Background(), "app", "dev", StartOptions{SkipInteractive: true})
	if err != nil || !slices.Equal(res.SkippedInteractive, []string{"claude"}) || sup2.callLog() != "start web" {
		t.Errorf("skip interactive: %+v, %v, %q", res, err, sup2.callLog())
	}

	// A failed agent preflight starts nothing.
	broken := agentDef("claude", filepath.Join(dir, "nope"))
	broken.AutoStart = true
	projects[0].Workspaces[0].Agents = []domain.AgentDefinition{broken}
	sup3 := &fakeSupervisor{}
	svc3 := NewWorkspaceService(projects, sup3, Options{LookPath: lookPath, Providers: map[string]AgentProvider{"fake": prov},
		AgentDir: t.TempDir(), HookCommand: []string{"devdock"}})
	defer svc3.Shutdown(context.Background())
	var perr *PreflightError
	if _, err := svc3.StartWorkspace(context.Background(), "app", "dev", StartOptions{}); !errors.As(err, &perr) || sup3.callLog() != "" {
		t.Errorf("broken agent: %v, calls %q", err, sup3.callLog())
	}
}

func TestEventReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "e")
	os.WriteFile(path, []byte("a\n\nb\nparti"), 0o600)
	f, _ := os.Open(path)
	defer f.Close()
	r := &eventReader{f: f}
	if got := r.next(); len(got) != 2 || string(got[0]) != "a" || string(got[1]) != "b" {
		t.Fatalf("lines = %q", got)
	}
	w, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	w.WriteString("al\nc\n")
	w.Close()
	if got := r.next(); len(got) != 2 || string(got[0]) != "partial" || string(got[1]) != "c" {
		t.Fatalf("lines = %q", got)
	}
	if got := r.next(); got != nil {
		t.Errorf("no new data: %q", got)
	}
}

func TestPruneEventFiles(t *testing.T) {
	dir := t.TempDir()
	base := time.Now().Add(-time.Hour)
	for i, name := range []string{"a.events.jsonl", "b.events.jsonl", "c.events.jsonl", "keep.txt"} {
		p := filepath.Join(dir, name)
		os.WriteFile(p, nil, 0o600)
		os.Chtimes(p, base.Add(time.Duration(i)*time.Minute), base.Add(time.Duration(i)*time.Minute))
	}
	// The oldest, a, is kept as the file of the run starting now.
	pruneEventFiles(dir, 1, filepath.Join(dir, "a.events.jsonl"))
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"a.events.jsonl", "c.events.jsonl", "keep.txt"}) {
		t.Errorf("files = %v", names)
	}
}

// TestShutdownWithUnconfirmedProcess: if a process is still not stopped
// after the supervisor shuts down, Shutdown must still return and the agent
// is reported as unknown rather than as a confident state.
func TestShutdownWithUnconfirmedProcess(t *testing.T) {
	prov := &fakeProvider{}
	svc := newAgentService(t, &fakeSupervisor{}, prov, agentDef("claude", t.TempDir()))
	id, err := svc.StartAgent(context.Background(), "app", "dev", "claude", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := svc.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	st := waitAgent(t, svc, id, func(st domain.AgentStatus) bool { return !st.FinishedAt.IsZero() })
	if st.State != domain.AgentUnknown || st.Detail != "process running" {
		t.Errorf("status = %+v", st)
	}
}

func headlessDef(name, dir string) domain.AgentDefinition {
	d := agentDef(name, dir)
	d.Mode = domain.ModeHeadless
	return d
}

func TestHeadlessAgent(t *testing.T) {
	prov := &fakeProvider{}
	var spec LaunchSpec
	fake := &fakeSupervisor{}
	sup := &recordingSupervisor{fakeSupervisor: fake, onStart: func(s LaunchSpec) { spec = s }}
	svc := newAgentService(t, sup, prov, headlessDef("bot", t.TempDir()))

	var perr *PreflightError
	if _, err := svc.StartAgent(bg, "app", "dev", "bot", StartOptions{}); !errors.As(err, &perr) || !strings.Contains(err.Error(), "headless agents run on a task") {
		t.Fatalf("headless without prompt = %v", err)
	}

	id, err := svc.StartAgent(bg, "app", "dev", "bot", StartOptions{Prompt: "do it", TaskID: 7})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Mode != domain.ModeManaged || spec.Process != "bot.t7" {
		t.Errorf("spec = %+v, want a managed process named bot.t7", spec)
	}
	sid := prov.session()
	emit(t, prov.eventsPath(), "prompt_submitted "+sid)
	emit(t, prov.eventsPath(), "permission_required "+sid+" Bash")
	emit(t, prov.eventsPath(), "permission_required "+sid+" Bash")
	emit(t, prov.eventsPath(), "permission_required "+sid+" WebFetch")
	st := waitAgent(t, svc, id, func(st domain.AgentStatus) bool { return len(st.Denied) == 2 })
	if st.State != domain.AgentWorking || st.Detail != "denied: Bash, WebFetch" || st.Mode != domain.ModeHeadless {
		t.Errorf("status = %+v, want working with denials, not waiting", st)
	}

	// Exit 0: the session completed (which says nothing about the task).
	fake.setState(domain.ProcessID(id), domain.StateExited, 0)
	st = waitAgent(t, svc, id, inState(domain.AgentCompleted))
	if st.Detail != "denied: Bash, WebFetch" {
		t.Errorf("detail = %q", st.Detail)
	}
}

func TestHeadlessAgentFailure(t *testing.T) {
	prov := &fakeProvider{}
	fake := &fakeSupervisor{}
	svc := newAgentService(t, fake, prov, headlessDef("bot", t.TempDir()))
	id, err := svc.StartAgent(bg, "app", "dev", "bot", StartOptions{Prompt: "x", TaskID: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Even after a session-end event, a failing exit means failed.
	emit(t, prov.eventsPath(), "session_ended "+prov.session())
	waitAgent(t, svc, id, inState(domain.AgentCompleted))
	fake.setState(domain.ProcessID(id), domain.StateFailed, 2)
	st := waitAgent(t, svc, id, inState(domain.AgentFailed))
	if st.Detail != "exited with code 2" {
		t.Errorf("detail = %q", st.Detail)
	}
}

func TestAgentProviderSessionID(t *testing.T) {
	prov := &fakeProvider{ownSessions: true, files: map[string][]byte{"plugin.js": []byte("export {}")}}
	svc := newAgentService(t, &fakeSupervisor{}, prov, agentDef("oc", t.TempDir()))
	id, err := svc.StartAgent(context.Background(), "app", "dev", "oc", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(prov.dir, "plugin.js")); err != nil || string(data) != "export {}" {
		t.Errorf("launch file = %q, %v", data, err)
	}
	if st := svc.Agents()[0]; st.ProviderSessionID != "" {
		t.Errorf("session ID before any event = %q", st.ProviderSessionID)
	}
	events := prov.eventsPath()
	emit(t, events, "session_started child subagent x") // a subagent's session is not this one
	emit(t, events, "session_started ses_1")
	st := waitAgent(t, svc, id, inState(domain.AgentIdle))
	if st.ProviderSessionID != "ses_1" {
		t.Errorf("session ID = %q, want the first main session's", st.ProviderSessionID)
	}
	emit(t, events, "tool_started ses_2 Bash") // another session
	emit(t, events, "permission_required ses_1 Bash")
	waitAgent(t, svc, id, inState(domain.AgentWaitingForInput))
}

func TestAgentLaunchFileNames(t *testing.T) {
	for _, name := range []string{"", "../x.js", "a/b.js", ".hidden"} {
		prov := &fakeProvider{files: map[string][]byte{name: nil}}
		svc := newAgentService(t, &fakeSupervisor{}, prov, agentDef("oc", t.TempDir()))
		if _, err := svc.StartAgent(context.Background(), "app", "dev", "oc", StartOptions{}); err == nil {
			t.Errorf("launch file %q accepted", name)
		}

	}
}

func TestAgentPrepare(t *testing.T) {
	prov := &fakeProvider{agents: []string{"build", "plan"}}
	def := agentDef("oc", t.TempDir())
	def.ProviderAgent = "plna"
	svc := newAgentService(t, &fakeSupervisor{}, prov, def)
	svc.providers["fake"] = preparer{prov}
	_, err := svc.StartAgent(context.Background(), "app", "dev", "oc", StartOptions{})
	if err == nil || !strings.Contains(err.Error(), `no agent "plna"`) {
		t.Fatalf("err = %v", err)
	}
	def.ProviderAgent = "plan"
	svc = newAgentService(t, &fakeSupervisor{}, prov, def)
	svc.providers["fake"] = preparer{prov}
	if _, err := svc.StartAgent(context.Background(), "app", "dev", "oc", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if prov.prepared != "/usr/bin/fakeagent plan" {
		t.Errorf("Launch got %v from Prepare", prov.prepared)
	}
}

// resumer is a fakeProvider that can continue conversations.
type resumer struct{ *fakeProvider }

func (resumer) Conversations(context.Context, domain.AgentDefinition) ([]Conversation, error) {
	return []Conversation{{ID: "conv-1", Title: "earlier"}}, nil
}

// Resuming reaches the provider for an interactive agent, and is refused
// where it cannot work.
func TestAgentResume(t *testing.T) {
	prov := &fakeProvider{}
	svc := newAgentService(t, &fakeSupervisor{}, prov, agentDef("claude", t.TempDir()))
	if _, err := svc.StartAgent(bg, "app", "dev", "claude", StartOptions{Resume: "conv-1"}); err == nil || !strings.Contains(err.Error(), "cannot resume") {
		t.Errorf("a provider that cannot resume: %v", err)
	}
	svc.providers["fake"] = resumer{prov}
	if _, err := svc.StartAgent(bg, "app", "dev", "claude", StartOptions{Fork: true}); err == nil || !strings.Contains(err.Error(), "fork needs a conversation") {
		t.Errorf("fork alone: %v", err)
	}
	if _, err := svc.StartAgent(bg, "app", "dev", "claude", StartOptions{Resume: "conv-1", TaskID: 3, Prompt: "x"}); err == nil || !strings.Contains(err.Error(), "outside a task") {
		t.Errorf("resume for a task: %v", err)
	}
	if _, err := svc.StartAgent(bg, "app", "dev", "claude", StartOptions{Resume: "conv-1", Fork: true}); err != nil {
		t.Fatal(err)
	}
	if prov.resume != "conv-1" || !prov.fork {
		t.Errorf("launch got resume %q fork %v", prov.resume, prov.fork)
	}
}

// envSupervisor records the environment a launch asked for.
type envSupervisor struct {
	*fakeSupervisor
	env map[string]string
}

func (s *envSupervisor) Start(ctx context.Context, spec LaunchSpec) (domain.ProcessID, error) {
	s.env = spec.Env
	return s.fakeSupervisor.Start(ctx, spec)
}

// An agent's env is added to the provider's, which it cannot override.
func TestAgentEnv(t *testing.T) {
	def := agentDef("personal", t.TempDir())
	def.Env = map[string]string{"CLAUDE_CONFIG_DIR": "/home/me/.claude-personal"}
	sup := &envSupervisor{fakeSupervisor: &fakeSupervisor{}}
	svc := newAgentService(t, sup, &fakeProvider{}, def)
	if _, err := svc.StartAgent(bg, "app", "dev", "personal", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"A": "1", "CLAUDE_CONFIG_DIR": "/home/me/.claude-personal"}; !maps.Equal(sup.env, want) {
		t.Errorf("env = %v, want %v", sup.env, want)
	}

	def.Env = map[string]string{"A": "2"} // the fake provider sets A
	sup = &envSupervisor{fakeSupervisor: &fakeSupervisor{}}
	svc = newAgentService(t, sup, &fakeProvider{}, def)
	_, err := svc.StartAgent(bg, "app", "dev", "personal", StartOptions{})
	if err == nil || !strings.Contains(err.Error(), "env A is set by DevDock for the fake provider") {
		t.Errorf("err = %v", err)
	}
	if len(sup.calls) != 0 {
		t.Errorf("started anyway: %v", sup.calls)
	}
}

// A conversation started by an earlier run keeps recording into the agent's
// event file; a later run that continues it sees its events there. What was
// recorded before the run started is not read.
func TestAgentContinuedConversation(t *testing.T) {
	prov := &fakeProvider{}
	sup := &fakeSupervisor{}
	svc := newAgentService(t, sup, prov, agentDef("claude", t.TempDir()))
	first, err := svc.StartAgent(bg, "app", "dev", "claude", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	old, path := prov.session(), prov.eventsPath()
	if filepath.Base(path) != "claude.events.jsonl" {
		t.Errorf("event file = %s, want one named after the agent", path)
	}
	emit(t, path, "session_started "+old)
	waitAgent(t, svc, first, inState(domain.AgentIdle))
	sup.setState(domain.ProcessID(first), domain.StateExited, 0)
	waitAgent(t, svc, first, inState(domain.AgentStopped))
	emit(t, path, "tool_started "+old+" Bash") // before the next run: never read

	second, err := svc.StartAgent(bg, "app", "dev", "claude", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if prov.eventsPath() != path {
		t.Fatalf("second run records into %s, not %s", prov.eventsPath(), path)
	}
	if st := waitAgent(t, svc, second, func(domain.AgentStatus) bool { return true }); st.State != domain.AgentStarting {
		t.Errorf("an event from before the run was applied: %+v", st)
	}
	emit(t, path, "session_started "+prov.session())
	waitAgent(t, svc, second, inState(domain.AgentIdle))
	// The user resumes the earlier conversation in this run.
	emit(t, path, "prompt_submitted "+old)
	emit(t, path, "permission_required "+old+" Write")
	waitAgent(t, svc, second, inState(domain.AgentWaitingForInput))
}

// An event file larger than the bound is emptied when a run starts.
func TestAgentEventFileBounded(t *testing.T) {
	old := maxEventFile
	maxEventFile = 64
	t.Cleanup(func() { maxEventFile = old })
	dir := t.TempDir()
	prov := &fakeProvider{}
	svc := newAgentService(t, &fakeSupervisor{}, prov, agentDef("claude", dir))
	path := filepath.Join(svc.agentDir, "app", "dev", "claude", "claude.events.jsonl")
	os.MkdirAll(filepath.Dir(path), 0o700)
	os.WriteFile(path, []byte(strings.Repeat("idle x\n", 20)), 0o600)
	id, err := svc.StartAgent(bg, "app", "dev", "claude", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Size() != 0 {
		t.Errorf("event file is %d bytes after the run started", info.Size())
	}
	emit(t, path, "session_started "+prov.session())
	waitAgent(t, svc, id, inState(domain.AgentIdle))
}

// A denial names what was denied; a request asking interactively shows it.
func TestAgentDeniedTarget(t *testing.T) {
	prov := &fakeProvider{}
	svc := newAgentService(t, &fakeSupervisor{}, prov, headlessDef("bot", t.TempDir()))
	id, err := svc.StartAgent(bg, "app", "dev", "bot", StartOptions{Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	sid := prov.session()
	emit(t, prov.eventsPath(), "permission_required "+sid+" Bash:go-vet")
	emit(t, prov.eventsPath(), "permission_required "+sid+" WebFetch")
	st := waitAgent(t, svc, id, func(st domain.AgentStatus) bool { return len(st.Denied) == 2 })
	if st.Detail != "denied: Bash (go-vet), WebFetch" {
		t.Errorf("detail = %q", st.Detail)
	}
	if got := eventDetail(domain.AgentEvent{Kind: domain.AgentEventPermissionRequired, Tool: "Bash", Target: "git push"}); got != "Bash needs permission: git push" {
		t.Errorf("interactive detail = %q", got)
	}
	if got := eventDetail(domain.AgentEvent{Kind: domain.AgentEventWorking, Detail: "retrying: rate limit"}); got != "retrying: rate limit" {
		t.Errorf("retry detail = %q", got)
	}
}
