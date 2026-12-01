package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// memStore is an in-memory TaskStore with the same version semantics as the
// SQLite store.
type memStore struct {
	mu        sync.Mutex
	tasks     map[domain.TaskID]domain.Task
	events    []domain.TaskEvent
	sessions  map[string]domain.AgentSessionRecord
	worktrees map[domain.TaskID]domain.Worktree
	deps      domain.Dependencies
	next      domain.TaskID
	conflicts int // fail this many updates with ErrConflict
}

func newMemStore() *memStore {
	return &memStore{tasks: map[domain.TaskID]domain.Task{}, sessions: map[string]domain.AgentSessionRecord{}, worktrees: map[domain.TaskID]domain.Worktree{}, deps: domain.Dependencies{}}
}

func clone(t domain.Task) domain.Task {
	t.Criteria = append([]domain.Criterion(nil), t.Criteria...)
	return t
}

func (m *memStore) CreateTask(_ context.Context, t domain.Task) (domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	t.ID, t.Version = m.next, 1
	m.tasks[t.ID] = clone(t)
	m.events = append(m.events, domain.TaskEvent{TaskID: t.ID, Kind: domain.TaskEventCreated, To: t.State})
	return t, nil
}

func (m *memStore) Task(_ context.Context, id domain.TaskID) (domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return domain.Task{}, ErrNotFound
	}
	return clone(t), nil
}

func (m *memStore) Tasks(_ context.Context, f TaskFilter) ([]domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Task
	for id := domain.TaskID(1); id <= m.next; id++ {
		t, ok := m.tasks[id]
		if !ok || (f.Project != "" && t.Project != f.Project) || (len(f.States) > 0 && !slices.Contains(f.States, t.State)) {
			continue
		}
		out = append(out, clone(t))
	}
	return out, nil
}

func (m *memStore) UpdateTask(_ context.Context, t domain.Task, events ...domain.TaskEvent) (domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conflicts > 0 {
		m.conflicts--
		return domain.Task{}, ErrConflict
	}
	if cur, ok := m.tasks[t.ID]; !ok {
		return domain.Task{}, ErrNotFound
	} else if cur.Version != t.Version {
		return domain.Task{}, ErrConflict
	}
	t.Version++
	m.tasks[t.ID] = clone(t)
	m.events = append(m.events, events...)
	return t, nil
}

func (m *memStore) TaskEvents(_ context.Context, id domain.TaskID) ([]domain.TaskEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.TaskEvent
	for _, ev := range m.events {
		if ev.TaskID == id {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (m *memStore) SaveAgentSession(_ context.Context, r domain.AgentSessionRecord) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[r.ProviderSessionID] = r
	return nil
}

func (m *memStore) AgentSessions(_ context.Context, id domain.TaskID) ([]domain.AgentSessionRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.AgentSessionRecord
	for _, r := range m.sessions {
		if r.TaskID == id {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memStore) SaveWorktree(_ context.Context, w domain.Worktree, events ...domain.TaskEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.worktrees[w.TaskID] = w
	m.events = append(m.events, events...)
	return nil
}

func (m *memStore) Worktree(_ context.Context, id domain.TaskID) (domain.Worktree, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.worktrees[id]
	if !ok {
		return domain.Worktree{}, ErrNotFound
	}
	return w, nil
}

func (m *memStore) Dependencies(context.Context) (domain.Dependencies, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := domain.Dependencies{}
	for k, v := range m.deps {
		out[k] = append([]domain.TaskID(nil), v...)
	}
	return out, nil
}

func (m *memStore) DeleteTask(_ context.Context, id domain.TaskID, version int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return ErrNotFound
	}
	if t.Version != version {
		return ErrConflict
	}
	delete(m.tasks, id)
	delete(m.deps, id)
	return nil
}

func (m *memStore) SetDependency(_ context.Context, task, on domain.TaskID, add bool, events ...domain.TaskEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if add {
		if m.deps.WouldCycle(task, on) {
			return ErrDependencyCycle
		}
		if !slices.Contains(m.deps[task], on) {
			m.deps[task] = append(m.deps[task], on)
		}
	} else {
		m.deps[task] = slices.DeleteFunc(m.deps[task], func(id domain.TaskID) bool { return id == on })
	}
	m.events = append(m.events, events...)
	return nil
}

func (m *memStore) eventKinds(id domain.TaskID) []string {
	events, _ := m.TaskEvents(context.Background(), id)
	var out []string
	for _, ev := range events {
		k := string(ev.Kind)
		if ev.Kind == domain.TaskEventStateChanged {
			k += ":" + string(ev.To)
		}
		out = append(out, k)
	}
	return out
}

type taskFixture struct {
	store *memStore
	sup   *fakeSupervisor
	prov  *fakeProvider
	ws    *WorkspaceService
	svc   *TaskService
}

func newTaskFixture(t *testing.T) *taskFixture {
	t.Helper()
	dir := t.TempDir()
	interactive := managed("shell", dir)
	interactive.Mode = domain.ModeInteractive
	projects := []domain.Project{{Name: "app", Workspaces: []domain.Workspace{{
		Name:      "dev",
		Processes: []domain.ProcessDefinition{managed("tests", dir), interactive},
		Agents:    []domain.AgentDefinition{agentDef("claude", dir)},
	}}}}
	f := &taskFixture{store: newMemStore(), sup: &fakeSupervisor{}, prov: &fakeProvider{}}
	f.ws = NewWorkspaceService(projects, f.sup, Options{
		LookPath: lookPath, Providers: map[string]AgentProvider{"fake": f.prov},
		AgentDir: t.TempDir(), HookCommand: []string{"londok"}, EventPoll: 5 * time.Millisecond, Sessions: f.store,
	})
	t.Cleanup(func() { f.ws.Shutdown(context.Background()) })
	f.svc = NewTaskService(f.store, projects, f.ws, TaskOptions{CriterionTimeout: time.Second})
	return f
}

func (f *taskFixture) add(t *testing.T, n NewTask) domain.Task {
	t.Helper()
	if n.Project == "" {
		n.Project = "app"
	}
	task, err := f.svc.AddTask(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

var bg = context.Background()

func TestAddTaskValidation(t *testing.T) {
	f := newTaskFixture(t)
	task := f.add(t, NewTask{Workspace: "dev", Title: "  Add login  ", Criteria: []domain.Criterion{{Text: "tests pass", Process: "tests"}, {Text: "reviewed"}}})
	if task.ID != 1 || task.Title != "Add login" || task.State != domain.TaskPending || task.CreatedAt.IsZero() {
		t.Errorf("task = %+v", task)
	}
	tests := []struct {
		n       NewTask
		wantErr string
	}{
		{NewTask{Project: "nope", Title: "x"}, `project "nope"`},
		{NewTask{Project: "app", Workspace: "nope", Title: "x"}, `workspace "nope"`},
		{NewTask{Project: "app", Title: ""}, "title is required"},
		{NewTask{Project: "app", Title: "a\nb"}, "single line"},
		{NewTask{Project: "app", Title: strings.Repeat("x", 201)}, "longer than"},
		{NewTask{Project: "app", Title: "x", Description: strings.Repeat("x", maxDescription+1)}, "description is longer"},
		{NewTask{Project: "app", Title: "x", Criteria: []domain.Criterion{{Text: " "}}}, "criterion text is required"},
		{NewTask{Project: "app", Title: "x", Criteria: []domain.Criterion{{Text: "t", Process: "tests"}}}, "needs a workspace"},
		{NewTask{Project: "app", Workspace: "dev", Title: "x", Criteria: []domain.Criterion{{Text: "t", Process: "nope"}}}, `process "nope"`},
		{NewTask{Project: "app", Workspace: "dev", Title: "x", Criteria: []domain.Criterion{{Text: "t", Process: "shell"}}}, "must be managed"},
	}
	for _, tt := range tests {
		if _, err := f.svc.AddTask(bg, tt.n); err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("AddTask(%+v) = %v, want %q", tt.n.Title, err, tt.wantErr)
		}
	}
}

func TestTaskLifecycle(t *testing.T) {
	f := newTaskFixture(t)
	task := f.add(t, NewTask{Title: "t"})

	task, err := f.svc.Assign(bg, task.ID, "dev/claude")
	if err != nil || task.State != domain.TaskAssigned || task.Assignee != "dev/claude" {
		t.Fatalf("assign: %+v, %v", task, err)
	}
	if _, err := f.svc.Assign(bg, task.ID, "dev/nope"); err == nil {
		t.Error("assigned an unknown agent")
	}
	if _, err := f.svc.Assign(bg, task.ID, "claude"); err == nil {
		t.Error("accepted an assignee without a workspace")
	}
	task, _ = f.svc.Assign(bg, task.ID, "")
	if task.State != domain.TaskPending || task.Assignee != "" {
		t.Errorf("unassign: %+v", task)
	}

	task, _ = f.svc.SetState(bg, task.ID, domain.TaskInProgress, "starting")
	task, _ = f.svc.SetState(bg, task.ID, domain.TaskBlocked, "waiting on API keys")
	if _, err := f.svc.SetState(bg, task.ID, domain.TaskAssigned, ""); !errors.Is(err, domain.ErrInvalidTransition) {
		t.Errorf("blocked -> assigned = %v", err)
	}
	if _, err := f.svc.SetState(bg, task.ID, domain.TaskCompleted, ""); err == nil {
		t.Error("SetState completed allowed")
	}
	task, _ = f.svc.SetState(bg, task.ID, domain.TaskInProgress, "")
	task, err = f.svc.Complete(bg, task.ID, "done", false)
	if err != nil || task.State != domain.TaskCompleted || task.CompletedAt.IsZero() {
		t.Fatalf("complete: %+v, %v", task, err)
	}
	task, _ = f.svc.SetState(bg, task.ID, domain.TaskInProgress, "review found a bug")
	if !task.CompletedAt.IsZero() {
		t.Error("reopen should clear CompletedAt")
	}
	want := "created assigned state_changed:assigned assigned state_changed:pending state_changed:in_progress state_changed:blocked state_changed:in_progress state_changed:completed state_changed:in_progress"
	if got := strings.Join(f.store.eventKinds(task.ID), " "); got != want {
		t.Errorf("history:\n got %s\nwant %s", got, want)
	}

	task, _ = f.svc.SetState(bg, task.ID, domain.TaskCancelled, "")
	if _, err := f.svc.Assign(bg, task.ID, "dev/claude"); err == nil {
		t.Error("assigned a cancelled task")
	}
}

func TestCompleteRequiresCriteria(t *testing.T) {
	f := newTaskFixture(t)
	task := f.add(t, NewTask{Workspace: "dev", Title: "t", Criteria: []domain.Criterion{{Text: "a"}, {Text: "b", Process: "tests"}}})
	f.svc.SetState(bg, task.ID, domain.TaskInProgress, "")

	_, err := f.svc.Complete(bg, task.ID, "", false)
	var unmet *UnmetCriteriaError
	if !errors.As(err, &unmet) || len(unmet.Unmet) != 2 {
		t.Fatalf("Complete = %v", err)
	}
	if got, _ := f.svc.Task(bg, task.ID); got.State != domain.TaskInProgress {
		t.Error("refused completion changed state")
	}

	if _, err := f.svc.SetCriterion(bg, task.ID, 3, true); err == nil {
		t.Error("criterion 3 accepted")
	}
	f.svc.SetCriterion(bg, task.ID, 1, true)
	task, _ = f.svc.SetCriterion(bg, task.ID, 2, true)
	if task.Criteria[0].CheckedAt.IsZero() {
		t.Error("CheckedAt not set")
	}
	task, _ = f.svc.SetCriterion(bg, task.ID, 2, false)
	if _, err := f.svc.Complete(bg, task.ID, "", false); !errors.As(err, &unmet) || len(unmet.Unmet) != 1 || unmet.Unmet[0] != 2 {
		t.Fatalf("Complete = %v", err)
	}
	task, err = f.svc.Complete(bg, task.ID, "shipping anyway", true)
	if err != nil || task.State != domain.TaskCompleted {
		t.Fatalf("forced: %+v, %v", task, err)
	}
	events, _ := f.store.TaskEvents(bg, task.ID)
	if last := events[len(events)-1]; !strings.Contains(last.Note, "1 unmet criteria") {
		t.Errorf("forced completion not noted: %q", last.Note)
	}
}

func TestVerifyCriterion(t *testing.T) {
	f := newTaskFixture(t)
	task := f.add(t, NewTask{Workspace: "dev", Title: "t", Criteria: []domain.Criterion{{Text: "tests pass", Process: "tests"}, {Text: "manual"}}})

	// The process finishes on its own.
	go func() {
		time.Sleep(50 * time.Millisecond)
		f.sup.setState("app/dev/tests#1", domain.StateExited, 0)
	}()
	run, err := f.svc.VerifyCriterion(bg, task.ID, 1)
	if err != nil || !run.Passed() || run.ProcessID != "app/dev/tests#1" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	task, _ = f.svc.Task(bg, task.ID)
	if !task.Criteria[0].LastRun.Passed() || len(task.UnmetCriteria()) != 1 {
		t.Errorf("criteria = %+v", task.Criteria)
	}
	if kinds := f.store.eventKinds(task.ID); kinds[len(kinds)-1] != "criterion_run" {
		t.Errorf("history = %v", kinds)
	}
	if _, err := f.svc.VerifyCriterion(bg, task.ID, 2); err == nil {
		t.Error("verified a criterion without a process")
	}
}

func TestVerifyCriterionTimeout(t *testing.T) {
	f := newTaskFixture(t)
	f.svc.criterionTimeout = 50 * time.Millisecond
	task := f.add(t, NewTask{Workspace: "dev", Title: "t", Criteria: []domain.Criterion{{Text: "tests pass", Process: "tests"}}})
	run, err := f.svc.VerifyCriterion(bg, task.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if run.Passed() || !strings.Contains(run.Detail, "timed out") {
		t.Errorf("run = %+v", run)
	}
	if !strings.Contains(f.sup.callLog(), "stop app/dev/tests#1") {
		t.Errorf("process not stopped: %q", f.sup.callLog())
	}
}

func TestWork(t *testing.T) {
	f := newTaskFixture(t)
	task := f.add(t, NewTask{Workspace: "dev", Title: "Add login", Description: "Use OAuth.", Criteria: []domain.Criterion{{Text: "tests pass", Process: "tests"}}})
	if _, err := f.svc.Work(bg, task.ID, domain.TerminalSize{}); err == nil || !strings.Contains(err.Error(), "no assigned agent") {
		t.Fatalf("unassigned work = %v", err)
	}
	f.svc.Assign(bg, task.ID, "dev/claude")
	aid, err := f.svc.Work(bg, task.ID, domain.TerminalSize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	prompt := f.prov.lastPrompt()
	for _, want := range []string{"Task T1: Add login", "Use OAuth.", "Acceptance criteria:", `- tests pass (verified by running "tests")`, "The user will review"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	task, _ = f.svc.Task(bg, task.ID)
	if task.State != domain.TaskInProgress {
		t.Errorf("state = %s", task.State)
	}
	if kinds := strings.Join(f.store.eventKinds(task.ID), " "); !strings.HasSuffix(kinds, "agent_started state_changed:in_progress") {
		t.Errorf("history = %s", kinds)
	}
	// The session is linked to the task.
	agents := f.ws.Agents()
	if len(agents) != 1 || agents[0].ID != aid || agents[0].TaskID != task.ID {
		t.Errorf("agents = %+v", agents)
	}
	sessions, _ := f.svc.Sessions(bg, task.ID)
	if len(sessions) != 1 || sessions[0].AgentID != aid {
		t.Errorf("sessions = %+v", sessions)
	}

	// Finishing the session records its end state; the task is untouched.
	f.ws.StopProcess(bg, domain.ProcessID(aid), StopOptions{})
	waitAgent(t, f.ws, aid, inState(domain.AgentStopped))
	deadline := time.Now().Add(2 * time.Second)
	for {
		sessions, _ = f.svc.Sessions(bg, task.ID)
		if sessions[0].State == domain.AgentStopped {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session end not recorded: %+v", sessions)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got, _ := f.svc.Task(bg, task.ID); got.State != domain.TaskInProgress {
		t.Errorf("agent exit changed task state to %s", got.State)
	}
}

func TestUpdateRetriesConflicts(t *testing.T) {
	f := newTaskFixture(t)
	task := f.add(t, NewTask{Title: "t"})
	f.store.conflicts = 2
	if _, err := f.svc.SetState(bg, task.ID, domain.TaskInProgress, ""); err != nil {
		t.Errorf("SetState after 2 conflicts = %v", err)
	}
	f.store.conflicts = 10
	if _, err := f.svc.SetState(bg, task.ID, domain.TaskBlocked, ""); !errors.Is(err, ErrConflict) {
		t.Errorf("persistent conflict = %v", err)
	}
}

func TestEditTask(t *testing.T) {
	f := newTaskFixture(t)
	task := f.add(t, NewTask{Workspace: "dev", Title: "old"})
	title, desc := "new", "more"
	task, err := f.svc.EditTask(bg, task.ID, TaskEdit{Title: &title, Description: &desc, AddCriteria: []domain.Criterion{{Text: "c", Process: "tests"}}})
	if err != nil || task.Title != "new" || task.Description != "more" || len(task.Criteria) != 1 {
		t.Fatalf("edit: %+v, %v", task, err)
	}
	if _, err := f.svc.EditTask(bg, task.ID, TaskEdit{}); err == nil {
		t.Error("empty edit accepted")
	}
	bad := "a\nb"
	if _, err := f.svc.EditTask(bg, task.ID, TaskEdit{Title: &bad}); err == nil {
		t.Error("multi-line title accepted")
	}
	if !f.svc.ProjectKnown("app") || f.svc.ProjectKnown("gone") {
		t.Error("ProjectKnown")
	}
}

func TestDeleteTask(t *testing.T) {
	f := newTaskFixture(t)
	a := f.add(t, NewTask{Workspace: "dev", Title: "mistake"})
	b := f.add(t, NewTask{Workspace: "dev", Title: "later"})
	if err := f.svc.Depend(bg, b.ID, a.ID); err != nil {
		t.Fatal(err)
	}
	var inUse *TaskInUseError
	if err := f.svc.Delete(bg, a.ID); !errors.As(err, &inUse) || !strings.Contains(err.Error(), "T2 depend on it; cancel it instead") {
		t.Errorf("delete with a dependent = %v", err)
	}
	if err := f.svc.Delete(bg, b.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Delete(bg, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Task(bg, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted task: %v", err)
	}

	// A task an agent worked on, or with a worktree, keeps its history.
	c := f.add(t, NewTask{Workspace: "dev", Title: "worked"})
	f.store.SaveAgentSession(bg, domain.AgentSessionRecord{ProviderSessionID: "s1", TaskID: c.ID})
	f.store.worktrees[c.ID] = domain.Worktree{TaskID: c.ID}
	if _, err := f.svc.SetState(bg, c.ID, domain.TaskInProgress, ""); err != nil {
		t.Fatal(err)
	}
	err := f.svc.Delete(bg, c.ID)
	for _, want := range []string{"it is in progress", "agents worked on it (1 sessions)", "it has a worktree record"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}
