package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
)

var ctx = context.Background()

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func at(min int) time.Time { return time.Date(2026, 11, 24, 10, min, 0, 0, time.UTC) }

func newTask(title string) domain.Task {
	return domain.Task{Project: "app", Workspace: "dev", Title: title, State: domain.TaskPending, CreatedAt: at(0), UpdatedAt: at(0)}
}

func TestCreateAndRead(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "devdock.db"))
	in := newTask("first")
	in.Description = "details"
	in.Criteria = []domain.Criterion{{Text: "has tests"}, {Text: "suite passes", Process: "tests"}}
	t1, err := s.CreateTask(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	t2, _ := s.CreateTask(ctx, newTask("second"))
	if t1.ID != 1 || t2.ID != 2 || t1.Version != 1 {
		t.Fatalf("ids %v %v version %d", t1.ID, t2.ID, t1.Version)
	}
	got, err := s.Task(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, t1) {
		t.Errorf("Task(1) = %+v\nwant %+v", got, t1)
	}
	if _, err := s.Task(ctx, 99); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("Task(99) = %v", err)
	}
	events, _ := s.TaskEvents(ctx, 1)
	if len(events) != 1 || events[0].Kind != domain.TaskEventCreated || events[0].To != domain.TaskPending {
		t.Errorf("events = %+v", events)
	}
}

func TestFilter(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "devdock.db"))
	a := newTask("a")
	b := newTask("b")
	b.Project = "lib"
	c := newTask("c")
	c.State = domain.TaskBlocked
	for _, task := range []domain.Task{a, b, c} {
		s.CreateTask(ctx, task)
	}
	titles := func(f app.TaskFilter) []string {
		list, err := s.Tasks(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, task := range list {
			out = append(out, task.Title)
		}
		return out
	}
	if got := titles(app.TaskFilter{}); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("all = %v", got)
	}
	if got := titles(app.TaskFilter{Project: "app"}); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Errorf("app = %v", got)
	}
	if got := titles(app.TaskFilter{States: []domain.TaskState{domain.TaskBlocked, domain.TaskFailed}}); !reflect.DeepEqual(got, []string{"c"}) {
		t.Errorf("blocked = %v", got)
	}
}

func TestUpdateWithEventsAndConflict(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "devdock.db"))
	task, _ := s.CreateTask(ctx, newTask("t"))
	code := 0
	task.State = domain.TaskInProgress
	task.Assignee = "dev/claude"
	task.UpdatedAt = at(5)
	task.Criteria = []domain.Criterion{{Text: "x", Process: "tests", Checked: true, CheckedAt: at(4),
		LastRun: &domain.CriterionRun{ProcessID: "app/dev/tests#1", State: domain.StateExited, ExitCode: &code, Detail: "exited with code 0", At: at(3)}}}
	saved, err := s.UpdateTask(ctx, task, domain.TaskEvent{TaskID: task.ID, At: at(5), Kind: domain.TaskEventStateChanged, From: domain.TaskPending, To: domain.TaskInProgress, Note: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Version != 2 {
		t.Errorf("version = %d", saved.Version)
	}
	got, _ := s.Task(ctx, task.ID)
	if !reflect.DeepEqual(got, saved) {
		t.Errorf("stored = %+v\nwant %+v", got, saved)
	}

	// A writer holding the old version loses.
	stale := task // version 1
	stale.Title = "stale"
	if _, err := s.UpdateTask(ctx, stale); !errors.Is(err, app.ErrConflict) {
		t.Errorf("stale update = %v, want ErrConflict", err)
	}
	missing := task
	missing.ID = 42
	if _, err := s.UpdateTask(ctx, missing); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("missing update = %v", err)
	}
	events, _ := s.TaskEvents(ctx, task.ID)
	if len(events) != 2 || events[1].Note != "go" || !events[1].At.Equal(at(5)) {
		t.Errorf("events = %+v", events)
	}
}

func TestPersistsAcrossReopenAndProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "devdock.db")
	first := openStore(t, path)
	task, _ := first.CreateTask(ctx, newTask("survives"))

	// A second connection, as the CLI and TUI would have, sees the task and
	// detects concurrent changes.
	second := openStore(t, path)
	fromSecond, err := second.Task(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Title = "changed by first"
	if _, err := first.UpdateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	fromSecond.Title = "changed by second"
	if _, err := second.UpdateTask(ctx, fromSecond); !errors.Is(err, app.ErrConflict) {
		t.Errorf("concurrent update = %v, want ErrConflict", err)
	}
	first.Close()
	second.Close()

	reopened := openStore(t, path)
	got, err := reopened.Task(ctx, task.ID)
	if err != nil || got.Title != "changed by first" {
		t.Errorf("after reopen: %+v, %v", got, err)
	}
	// IDs keep increasing after a restart.
	next, _ := reopened.CreateTask(ctx, newTask("next"))
	if next.ID != task.ID+1 {
		t.Errorf("next id = %v", next.ID)
	}
}

func TestAgentSessions(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "devdock.db"))
	task, _ := s.CreateTask(ctx, newTask("t"))
	rec := domain.AgentSessionRecord{ProviderSessionID: "uuid-1", AgentID: "app/dev/claude#1", Provider: "claude",
		Project: "app", Workspace: "dev", Agent: "claude", TaskID: task.ID, StartedAt: at(1), State: domain.AgentStarting}
	if err := s.SaveAgentSession(ctx, rec); err != nil {
		t.Fatal(err)
	}
	rec.FinishedAt, rec.State = at(9), domain.AgentStopped
	if err := s.SaveAgentSession(ctx, rec); err != nil {
		t.Fatal(err)
	}
	// Sessions not started for a task are recorded too.
	if err := s.SaveAgentSession(ctx, domain.AgentSessionRecord{ProviderSessionID: "uuid-2", AgentID: "x", Provider: "claude", StartedAt: at(2), State: domain.AgentIdle}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AgentSessions(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].State != domain.AgentStopped || !got[0].FinishedAt.Equal(at(9)) || got[0].TaskID != task.ID {
		t.Errorf("sessions = %+v", got)
	}
}

func TestRefusesNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devdock.db")
	s := openStore(t, path)
	if _, err := s.db.Exec(`UPDATE schema_version SET version = 99`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("opened a database from a newer DevDock")
	}
}

func TestMigrationIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devdock.db")
	openStore(t, path).Close()
	s := openStore(t, path)
	var version int
	if err := s.db.QueryRow(`SELECT version FROM schema_version`).Scan(&version); err != nil || version != len(migrations) {
		t.Errorf("version = %d, %v", version, err)
	}
}

func TestWorktrees(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "devdock.db"))
	task, _ := s.CreateTask(ctx, newTask("t"))
	if _, err := s.Worktree(ctx, task.ID); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("missing worktree = %v", err)
	}
	w := domain.Worktree{TaskID: task.ID, Project: "app", Repo: "/r", Path: "/r.worktrees/T1-t", ProjectDir: "/r.worktrees/T1-t/app",
		Branch: "devdock/T1-t", BaseRef: "main", BaseCommit: "abc", State: domain.WorktreeActive, CreatedAt: at(1)}
	if err := s.SaveWorktree(ctx, w, domain.TaskEvent{TaskID: task.ID, At: at(1), Kind: "worktree_created", Note: w.Path}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Worktree(ctx, task.ID)
	if err != nil || !reflect.DeepEqual(got, w) {
		t.Fatalf("Worktree = %+v, %v\nwant %+v", got, err, w)
	}
	w.State, w.RemovedAt = domain.WorktreeRemoved, at(2)
	if err := s.SaveWorktree(ctx, w); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Worktree(ctx, task.ID); got.State != domain.WorktreeRemoved || !got.RemovedAt.Equal(at(2)) {
		t.Errorf("after update: %+v", got)
	}
	if events, _ := s.TaskEvents(ctx, task.ID); len(events) != 2 || events[1].Kind != "worktree_created" {
		t.Errorf("events = %+v", events)
	}
}

// TestMigratesVersion1 opens a database created by the M5 schema (version 1)
// and checks it is upgraded in place with its data intact.
func TestMigratesVersion1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devdock.db")
	all := migrations
	migrations = all[:1]
	old := openStore(t, path)
	task, _ := old.CreateTask(ctx, newTask("from M5"))
	old.Close()
	migrations = all

	s := openStore(t, path)
	if got, err := s.Task(ctx, task.ID); err != nil || got.Title != "from M5" {
		t.Fatalf("task after migration: %+v, %v", got, err)
	}
	if err := s.SaveWorktree(ctx, domain.Worktree{TaskID: task.ID, State: domain.WorktreeActive, CreatedAt: at(0)}); err != nil {
		t.Errorf("new table missing: %v", err)
	}
}

func TestDependencies(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "devdock.db"))
	for _, title := range []string{"a", "b", "c"} {
		s.CreateTask(ctx, newTask(title))
	}
	ev := func(id domain.TaskID) domain.TaskEvent {
		return domain.TaskEvent{TaskID: id, At: at(1), Kind: "dependency_added"}
	}
	if err := s.SetDependency(ctx, 2, 1, true, ev(2)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDependency(ctx, 3, 2, true, ev(3)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDependency(ctx, 2, 1, true); err != nil {
		t.Errorf("adding twice: %v", err)
	}
	if err := s.SetDependency(ctx, 1, 3, true, ev(1)); !errors.Is(err, app.ErrDependencyCycle) {
		t.Errorf("cycle = %v", err)
	}
	if events, _ := s.TaskEvents(ctx, 1); len(events) != 1 {
		t.Errorf("a refused dependency was recorded: %+v", events)
	}
	deps, err := s.Dependencies(ctx)
	if err != nil || !reflect.DeepEqual(deps, domain.Dependencies{2: {1}, 3: {2}}) {
		t.Fatalf("Dependencies = %v, %v", deps, err)
	}
	if err := s.SetDependency(ctx, 3, 2, false); err != nil {
		t.Fatal(err)
	}
	if deps, _ := s.Dependencies(ctx); !reflect.DeepEqual(deps, domain.Dependencies{2: {1}}) {
		t.Errorf("after removal = %v", deps)
	}
	if err := s.SetDependency(ctx, 2, 99, true); err == nil {
		t.Error("depended on a missing task")
	}
}

// A database at migration 3 gets the layouts table; layouts are saved,
// replaced only by newer changes, renamed, and removed.
func TestLayouts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devdock.db")
	all := migrations
	migrations = all[:3]
	openStore(t, path).Close()
	migrations = all

	s := openStore(t, path)
	t0 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	save := func(project, workspace, doc string, at time.Time) {
		t.Helper()
		if err := s.SaveLayout(ctx, app.Layout{Project: project, Workspace: workspace, Document: doc, ChangedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	docs := func() map[string]string {
		list, err := s.Layouts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, l := range list {
			out[l.Project+"/"+l.Workspace] = l.Document
		}
		return out
	}
	save("shop", "dev", "a", t0)
	save("shop", "ci", "b", t0)
	save("blog", "dev", "c", t0)
	save("shop", "dev", "newer", t0.Add(time.Second))
	save("shop", "dev", "older", t0.Add(time.Millisecond)) // a slow save must not win
	if got := docs(); got["shop/dev"] != "newer" || got["shop/ci"] != "b" || len(got) != 3 {
		t.Fatalf("layouts = %v", got)
	}

	if err := s.RenameLayouts(ctx, "shop", "store"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteLayouts(ctx, "store", "ci"); err != nil {
		t.Fatal(err)
	}
	if got := docs(); got["store/dev"] != "newer" || got["store/ci"] != "" || got["blog/dev"] != "c" || len(got) != 2 {
		t.Fatalf("after rename and delete: %v", got)
	}
	if err := s.DeleteLayouts(ctx, "store", ""); err != nil {
		t.Fatal(err)
	}
	if got := docs(); len(got) != 1 {
		t.Errorf("after deleting a project's: %v", got)
	}
}

func TestDeleteTask(t *testing.T) {
	s := openStore(t, filepath.Join(t.TempDir(), "devdock.db"))
	a, _ := s.CreateTask(ctx, newTask("a"))
	b, _ := s.CreateTask(ctx, newTask("b"))
	c, _ := s.CreateTask(ctx, newTask("c"))
	if err := s.SetDependency(ctx, a.ID, b.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAgentSession(ctx, domain.AgentSessionRecord{ProviderSessionID: "s", AgentID: "x", Provider: "claude", TaskID: c.ID, StartedAt: at(1), State: domain.AgentIdle}); err != nil {
		t.Fatal(err)
	}
	// b has a dependent and c an agent session: neither goes.
	for _, task := range []domain.Task{b, c} {
		if err := s.DeleteTask(ctx, task.ID, task.Version); !errors.Is(err, app.ErrConflict) {
			t.Errorf("delete %s = %v, want a conflict", task.ID, err)
		}
	}
	if err := s.DeleteTask(ctx, a.ID, a.Version+1); !errors.Is(err, app.ErrConflict) {
		t.Errorf("delete with a stale version = %v", err)
	}
	if err := s.DeleteTask(ctx, a.ID, a.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Task(ctx, a.ID); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("deleted task still read: %v", err)
	}
	// Its history and dependencies went with it; b can go now.
	if events, _ := s.TaskEvents(ctx, a.ID); len(events) != 0 {
		t.Errorf("events left: %v", events)
	}
	if deps, _ := s.Dependencies(ctx); len(deps) != 0 {
		t.Errorf("dependencies left: %v", deps)
	}
	if err := s.DeleteTask(ctx, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteTask(ctx, a.ID, a.Version); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("deleting twice = %v", err)
	}
	// IDs are never reused.
	d, _ := s.CreateTask(ctx, newTask("d"))
	if d.ID <= c.ID {
		t.Errorf("new task got %s after deleting", d.ID)
	}
}
