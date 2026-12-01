package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/domain"
)

type orchFixture struct {
	*wtFixture
	orch *Orchestrator
}

func newOrchFixture(t *testing.T, max int) *orchFixture {
	t.Helper()
	repo := gitRepo(t)
	return newOrchFixtureAt(t, repo, repo, max)
}

func newOrchFixtureAt(t *testing.T, repo, root string, max int) *orchFixture {
	f := newWorktreeFixture(t, repo, root)
	return &orchFixture{wtFixture: f, orch: NewOrchestrator(f.svc, f.ws, max)}
}

// task adds an assigned task with a criterion verified by "tests".
func (f *orchFixture) task(t *testing.T, title string) domain.TaskID {
	t.Helper()
	task := f.add(t, NewTask{Workspace: "dev", Title: title, Criteria: []domain.Criterion{{Text: "tests pass", Process: "tests"}}})
	if _, err := f.svc.Assign(bg, task.ID, "dev/claude"); err != nil {
		t.Fatal(err)
	}
	return task.ID
}

func (f *orchFixture) step(t *testing.T) []domain.TaskID {
	t.Helper()
	started, err := f.orch.Step(bg, domain.TerminalSize{Cols: 100, Rows: 30})
	if err != nil {
		t.Fatal(err)
	}
	return started
}

func (f *orchFixture) readiness(t *testing.T) map[domain.TaskID]string {
	t.Helper()
	plan, err := f.orch.Plan(bg)
	if err != nil {
		t.Fatal(err)
	}
	out := map[domain.TaskID]string{}
	for _, it := range plan.Items {
		out[it.Task.ID] = string(it.Readiness)
		if it.Reason != "" {
			out[it.Task.ID] += ": " + it.Reason
		}
	}
	return out
}

// endSession makes the agent process of a task exit and waits for the
// agent to be finalized.
func (f *orchFixture) endSession(t *testing.T, id domain.TaskID, code int) {
	t.Helper()
	var aid domain.AgentID
	for _, a := range f.ws.Agents() {
		if a.TaskID == id && !a.State.Terminal() {
			aid = a.ID
		}
	}
	if aid == "" {
		t.Fatalf("no running agent for %s", id)
	}
	state := domain.StateExited
	if code != 0 {
		state = domain.StateFailed
	}
	f.sup.setState(domain.ProcessID(aid), state, code)
	waitAgent(t, f.ws, aid, func(st domain.AgentStatus) bool { return st.State.Terminal() })
}

func TestOrchestratorRespectsDependenciesAndLimit(t *testing.T) {
	f := newOrchFixture(t, 2)
	t1 := f.task(t, "schema")
	t2 := f.task(t, "api")
	t3 := f.task(t, "page")
	t4 := f.task(t, "docs")
	if err := f.svc.Depend(bg, t2, t1); err != nil {
		t.Fatal(err)
	}
	f.svc.Depend(bg, t3, t2)
	if err := f.svc.Depend(bg, t1, t3); !errors.Is(err, ErrDependencyCycle) {
		t.Errorf("cycle accepted: %v", err)
	}

	got := f.readiness(t)
	if got[t1] != "ready" || got[t4] != "ready" || got[t2] != "waiting: waiting for T1" || got[t3] != "waiting: waiting for T2" {
		t.Fatalf("readiness = %v", got)
	}

	// Two slots: the two ready tasks start, each in its own worktree.
	if started := f.step(t); len(started) != 2 || started[0] != t1 || started[1] != t4 {
		t.Fatalf("started = %v", started)
	}
	for _, id := range []domain.TaskID{t1, t4} {
		if _, active, _ := f.svc.ActiveWorktree(bg, id); !active {
			t.Errorf("%s has no worktree", id)
		}
		if task, _ := f.svc.Task(bg, id); task.State != domain.TaskInProgress {
			t.Errorf("%s state = %s", id, task.State)
		}
	}
	if started := f.step(t); len(started) != 0 {
		t.Fatalf("started beyond the limit: %v", started)
	}

	// T1's session ends: it needs review, its criteria are verified as
	// evidence, and T2 keeps waiting until T1 is completed.
	f.endSession(t, t1, 0)
	if started := f.step(t); len(started) != 0 {
		t.Fatalf("started %v before T1 was completed", started)
	}
	f.orch.Wait()
	if got := f.readiness(t)[t1]; got != "needs_review: the agent session ended; review the work" {
		t.Errorf("T1 = %q", got)
	}
	task1, _ := f.svc.Task(bg, t1)
	if task1.Criteria[0].LastRun == nil {
		t.Error("T1's criteria were not verified after its session")
	}
	if task1.State != domain.TaskInProgress {
		t.Errorf("orchestration changed T1's state to %s", task1.State)
	}
	if steps := f.step(t); len(steps) != 0 {
		t.Fatalf("restarted a task that needs review: %v", steps)
	}

	// The agent committed on T1's branch; the user reviews and completes T1
	// without merging yet. T2 starts, told about T1 and that it is unmerged.
	w1, _, _ := f.svc.ActiveWorktree(bg, t1)
	os.WriteFile(filepath.Join(w1.Path, "schema.sql"), []byte("create table cart();\n"), 0o644)
	gitRun(t, w1.Path, "add", ".")
	gitRun(t, w1.Path, "commit", "-q", "-m", "schema")
	if _, err := f.svc.Complete(bg, t1, "", true); err != nil {
		t.Fatal(err)
	}
	if w := warnings(t, f, t2); len(w) != 1 || !strings.Contains(w[0], "T1's branch londok/T1-schema is not merged, so T2 will not include its work") {
		t.Errorf("T2 warnings = %v", w)
	}
	if started := f.step(t); len(started) != 1 || started[0] != t2 {
		t.Fatalf("started = %v, want T2", started)
	}
	for _, want := range []string{"This task builds on:", "- T1: schema (completed), branch londok/T1-schema, not merged"} {
		if prompt := f.prov.lastPrompt(); !strings.Contains(prompt, want) {
			t.Errorf("T2's prompt missing %q:\n%s", want, prompt)
		}
	}
	if plan, _ := f.orch.Plan(bg); plan.Running != 2 || plan.Max != 2 {
		t.Errorf("running = %d/%d", plan.Running, plan.Max)
	}
	// T2 made no commits, so T3, ready once T2 is completed, gets no
	// merge warning.
	if _, err := f.svc.Complete(bg, t2, "", true); err != nil {
		t.Fatal(err)
	}
	if w := warnings(t, f, t3); len(w) != 0 {
		t.Errorf("T3 warnings = %v", w)
	}
}

func warnings(t *testing.T, f *orchFixture, id domain.TaskID) []string {
	t.Helper()
	plan, err := f.orch.Plan(bg)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range plan.Items {
		if it.Task.ID == id {
			return it.Warnings
		}
	}
	return nil
}

func TestOrchestratorDoesNotRetry(t *testing.T) {
	f := newOrchFixture(t, 2)
	t1 := f.task(t, "flaky")
	f.step(t)
	f.endSession(t, t1, 1)
	f.step(t)
	if got := f.readiness(t)[t1]; got != "needs_attention: the agent session failed" {
		t.Errorf("T1 = %q", got)
	}
	launches := strings.Count(f.sup.callLog(), "start claude")
	f.step(t)
	f.step(t)
	if n := strings.Count(f.sup.callLog(), "start claude"); n != launches {
		t.Errorf("a failed session was retried: %d launches", n)
	}

	// A start that fails is reported, not retried, until errors are cleared.
	t2 := f.task(t, "broken")
	f.prov.mu.Lock()
	f.prov.launchErr = errors.New("provider unavailable")
	f.prov.mu.Unlock()
	f.step(t)
	f.step(t)
	if got := f.readiness(t)[t2]; !strings.Contains(got, "needs_attention") || !strings.Contains(got, "provider unavailable") {
		t.Errorf("T2 = %q", got)
	}
	f.prov.mu.Lock()
	f.prov.launchErr = nil
	f.prov.mu.Unlock()
	f.orch.ClearErrors()
	if started := f.step(t); len(started) != 1 || started[0] != t2 {
		t.Errorf("after clearing errors, started = %v", started)
	}
}

func TestOrchestratorBlocksAndCountsManualAgents(t *testing.T) {
	f := newOrchFixture(t, 1)
	t1 := f.task(t, "a")
	t2 := f.task(t, "b")
	f.svc.Depend(bg, t2, t1)
	f.svc.SetState(bg, t1, domain.TaskCancelled, "")
	unassigned := f.add(t, NewTask{Title: "c"}).ID
	if got := f.readiness(t); got[t2] != "blocked: dependency T1 failed or was cancelled" || got[unassigned] != "unassigned: no agent assigned" {
		t.Errorf("readiness = %v", got)
	}

	// An agent started by hand takes the only slot.
	t3 := f.task(t, "d")
	if _, err := f.ws.StartAgent(bg, "app", "dev", "claude", StartOptions{}); err != nil {
		t.Fatal(err)
	}
	if started := f.step(t); len(started) != 0 {
		t.Errorf("started %v with no free slot", started)
	}
	if got := f.readiness(t)[t3]; got != "ready" {
		t.Errorf("T3 = %q", got)
	}
}

func TestOrchestratorNeedsARepository(t *testing.T) {
	f := newOrchFixtureAt(t, "", t.TempDir(), 2)
	id := f.task(t, "x")
	if got := f.readiness(t)[id]; !strings.HasPrefix(got, "blocked: cannot create a worktree:") {
		t.Errorf("readiness = %q", got)
	}
	if started := f.step(t); len(started) != 0 {
		t.Errorf("started %v without a repository", started)
	}
}

func TestOrchestratorRemembersEndedSessionsAcrossRestarts(t *testing.T) {
	f := newOrchFixture(t, 2)
	id := f.task(t, "x")
	f.step(t)
	f.endSession(t, id, 0)
	f.orch.Wait()

	// A new Londok (new services, same database) does not start it again.
	restarted := newWorktreeFixture(t, f.repo, f.repo)
	restarted.store = f.store
	restarted.svc = NewTaskService(f.store, restarted.svc.projects.all(), restarted.ws, TaskOptions{Git: f.svc.git})
	orch := NewOrchestrator(restarted.svc, restarted.ws, 2)
	started, err := orch.Step(bg, domain.TerminalSize{})
	if err != nil || len(started) != 0 {
		t.Errorf("after restart started %v, %v", started, err)
	}
	plan, _ := orch.Plan(bg)
	if plan.Items[0].Readiness != domain.ReadyNeedsReview {
		t.Errorf("readiness = %s", plan.Items[0].Readiness)
	}
}

// The daemon remembers ended sessions, so a TUI opened later has another
// orchestrator that sees them: it does not run their criteria again.
func TestOrchestratorDoesNotVerifyTwice(t *testing.T) {
	f := newOrchFixture(t, 2)
	id := f.task(t, "x")
	f.step(t)
	f.endSession(t, id, 0)
	f.step(t)
	f.orch.Wait()
	task, _ := f.svc.Task(bg, id)
	first := task.Criteria[0].LastRun
	if first == nil {
		t.Fatal("criteria not verified after the session")
	}

	other := NewOrchestrator(f.svc, f.ws, 2)
	if _, err := other.Step(bg, domain.TerminalSize{}); err != nil {
		t.Fatal(err)
	}
	other.Wait()
	task, _ = f.svc.Task(bg, id)
	if again := task.Criteria[0].LastRun; !again.At.Equal(first.At) {
		t.Errorf("criteria verified again at %s, after %s", again.At, first.At)
	}
}
