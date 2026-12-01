package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

type fakeTasks struct {
	mu      sync.Mutex
	list    []domain.Task
	calls   []string
	unmet   bool // Complete without force fails with unmet criteria
	reviews map[domain.TaskID]app.WorktreeReview
	diffs   map[domain.TaskID]app.WorktreeDiff
}

func (f *fakeTasks) record(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeTasks) called() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "; ")
}

func (f *fakeTasks) Tasks(context.Context, app.TaskFilter) ([]domain.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.Task(nil), f.list...), nil
}

func (f *fakeTasks) SetState(_ context.Context, id domain.TaskID, to domain.TaskState, _ string) (domain.Task, error) {
	f.record(fmt.Sprintf("state %s %s", id, to))
	return domain.Task{}, nil
}

func (f *fakeTasks) Complete(_ context.Context, id domain.TaskID, _ string, force bool) (domain.Task, error) {
	f.record(fmt.Sprintf("complete %s force=%v", id, force))
	if f.unmet && !force {
		return domain.Task{}, &app.UnmetCriteriaError{Task: id, Unmet: []int{2}}
	}
	return domain.Task{}, nil
}

func (f *fakeTasks) SetCriterion(_ context.Context, id domain.TaskID, n int, checked bool) (domain.Task, error) {
	f.record(fmt.Sprintf("criterion %s %d %v", id, n, checked))
	return domain.Task{}, nil
}

func (f *fakeTasks) VerifyCriterion(_ context.Context, id domain.TaskID, n int) (domain.CriterionRun, error) {
	f.record(fmt.Sprintf("verify %s %d", id, n))
	one := 1
	return domain.CriterionRun{State: domain.StateFailed, ExitCode: &one}, nil
}

func (f *fakeTasks) Work(_ context.Context, id domain.TaskID, size domain.TerminalSize) (domain.AgentID, error) {
	f.record(fmt.Sprintf("work %s %s", id, sizeString(size)))
	return "app/dev/claude#1", nil
}

func (f *fakeTasks) PlanWorktree(_ context.Context, id domain.TaskID, base string) (app.WorktreePlan, error) {
	f.record(fmt.Sprintf("plan %s", id))
	return app.WorktreePlan{Path: "/r.worktrees/T1-add-login", Branch: "londok/T1-add-login", BaseRef: "main"}, nil
}

func (f *fakeTasks) CreateWorktree(_ context.Context, id domain.TaskID, base string) (domain.Worktree, error) {
	f.record(fmt.Sprintf("create-worktree %s", id))
	return domain.Worktree{}, nil
}

func (f *fakeTasks) Review(_ context.Context, id domain.TaskID) (app.WorktreeReview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.reviews[id]
	if !ok {
		return app.WorktreeReview{}, app.ErrNotFound
	}
	return r, nil
}

func (f *fakeTasks) RemoveWorktree(_ context.Context, id domain.TaskID, force, deleteBranch bool) (domain.Worktree, error) {
	f.record(fmt.Sprintf("remove-worktree %s force=%v", id, force))
	return domain.Worktree{}, nil
}

func (f *fakeTasks) Delete(_ context.Context, id domain.TaskID) error {
	f.record(fmt.Sprintf("delete %s", id))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = slices.DeleteFunc(f.list, func(t domain.Task) bool { return t.ID == id })
	return nil
}

func (f *fakeTasks) Diff(_ context.Context, id domain.TaskID) (app.WorktreeDiff, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.diffs[id]
	if !ok {
		return app.WorktreeDiff{}, app.ErrNotFound
	}
	return d, nil
}

func taskModel(t *testing.T, tasks *fakeTasks) *model {
	t.Helper()
	m := newTestModel(t, &fakeService{})
	m.tasks = tasks
	cmd := press(m, char('t'))
	_, follow := m.Update(cmd())
	runBatch(t, m, follow)
	if m.view != viewTasks {
		t.Fatal("t did not open the tasks view")
	}
	return m
}

func sampleTasks() []domain.Task {
	zero := 0
	return []domain.Task{
		{ID: 1, Project: "app", Workspace: "dev", Title: "Add login", State: domain.TaskInProgress, Assignee: "dev/claude",
			Description: "Use OAuth.\x1b[31m",
			Criteria: []domain.Criterion{
				{Text: "has tests", Checked: true},
				{Text: "suite passes", Process: "web", LastRun: &domain.CriterionRun{State: domain.StateExited, ExitCode: &zero, Detail: "exited with code 0"}},
				{Text: "reviewed"},
			}},
		{ID: 2, Project: "app", Title: "Fix typo", State: domain.TaskPending},
	}
}

func TestTasksView(t *testing.T) {
	tasks := &fakeTasks{list: sampleTasks()}
	m := taskModel(t, tasks)
	raw := m.render()
	view := ansi.Strip(raw)
	for _, want := range []string{"Tasks (2)", "T1   in_progress Add login", "T2", "Fix typo", "assigned to dev/claude",
		"Use OAuth.", "1. [x] has tests", "2. [✓] suite passes", "3. [ ] reviewed", "w work"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(raw, "Use OAuth.\x1b[31m") {
		t.Error("description escape codes reached the screen")
	}

	run(t, m, press(m, char('3'))) // toggles criterion 3 on
	run(t, m, press(m, char('1'))) // toggles criterion 1 off
	run(t, m, press(m, char('b')))
	run(t, m, press(m, char('v')))
	if got := tasks.called(); got != "criterion T1 3 true; criterion T1 1 false; state T1 blocked; verify T1 2" {
		t.Errorf("calls = %q", got)
	}
	if !m.messageIsErr || !strings.Contains(m.message, "1 of 1 criteria failed") {
		t.Errorf("verify failure not reported: %q", m.message)
	}
	if cmd := press(m, char('9')); cmd != nil || !strings.Contains(m.message, "no criterion 9") {
		t.Errorf("criterion 9: %q", m.message)
	}

	press(m, keyDown)
	if m.taskCursor != 1 {
		t.Fatal("cursor did not move")
	}
	// T2 has no assignee: w explains instead of starting anything.
	if cmd := press(m, char('w')); cmd != nil || m.confirm != nil || !strings.Contains(m.message, "no assigned agent") {
		t.Errorf("w on unassigned: %q", m.message)
	}
	press(m, char('t'))
	if m.view != viewWorkspaces {
		t.Error("t did not return to workspaces")
	}
}

func TestTaskConfirmations(t *testing.T) {
	tasks := &fakeTasks{list: sampleTasks(), unmet: true}
	m := taskModel(t, tasks)

	// Done with unmet criteria asks before forcing.
	run(t, m, press(m, char('d')))
	if m.confirm == nil || !strings.Contains(m.render(), "Complete T1 with unmet criteria?") {
		t.Fatalf("no unmet confirmation:\n%s", m.render())
	}
	run(t, m, press(m, char('y')))

	// Cancel asks first; n keeps the task.
	press(m, char('c'))
	if m.confirm == nil || !strings.Contains(m.render(), "Cancel T1?") {
		t.Fatal("no cancel confirmation")
	}
	if cmd := press(m, char('n')); cmd != nil || m.confirm != nil {
		t.Error("n should close the popup without action")
	}

	// Work shows the prompt before starting the agent.
	press(m, char('w'))
	view := m.render()
	for _, want := range []string{"Start dev/claude on T1?", "It will receive this prompt:", "Task T1: Add login", "Acceptance criteria:", "[y] Yes"} {
		if !strings.Contains(view, want) {
			t.Errorf("work popup missing %q:\n%s", want, view)
		}
	}
	run(t, m, press(m, char('y')))
	if got := tasks.called(); got != "complete T1 force=false; complete T1 force=true; work T1 80x36" {
		t.Errorf("calls = %q", got)
	}
	if !strings.Contains(m.message, "started dev/claude for T1") {
		t.Errorf("message = %q", m.message)
	}
}

func TestTasksUnavailable(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	m.taskErr = "database is locked"
	press(m, char('t'))
	if !strings.Contains(m.render(), "The task database is unavailable: database is locked") {
		t.Errorf("view:\n%s", m.render())
	}
	press(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.view != viewWorkspaces {
		t.Error("esc did not return")
	}
}

func TestTasksLoadError(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	m.Update(tasksLoadedMsg{err: errors.New("disk I/O error")})
	if !m.messageIsErr || m.message != "disk I/O error" {
		t.Errorf("message = %q", m.message)
	}
}

func TestTaskWorktree(t *testing.T) {
	tasks := &fakeTasks{list: sampleTasks()}
	m := taskModel(t, tasks)
	// The first load also loads the selected task's review: none yet.
	if !strings.Contains(ansi.Strip(m.render()), "no worktree · g create one") {
		t.Errorf("view:\n%s", m.render())
	}
	if cmd := press(m, char('x')); cmd != nil || !strings.Contains(m.message, "has no worktree") {
		t.Errorf("x without worktree: %q", m.message)
	}

	// g plans, shows the plan, and creates only after y.
	run(t, m, press(m, char('g')))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Create a worktree for T1?", "path:   /r.worktrees/T1-add-login", "branch: londok/T1-add-login (from main)"} {
		if !strings.Contains(view, want) {
			t.Errorf("popup missing %q:\n%s", want, view)
		}
	}
	tasks.reviews = map[domain.TaskID]app.WorktreeReview{1: {
		Worktree: domain.Worktree{TaskID: 1, Path: "/r.worktrees/T1-add-login", Branch: "londok/T1-add-login", BaseRef: "main", State: domain.WorktreeActive},
		Changes:  []domain.FileChange{{Code: " M", Path: "app.go"}}, CommitsAhead: 2,
	}}
	cmd := press(m, char('y'))
	msg := cmd()
	_, follow := m.Update(msg)
	runBatch(t, m, follow)
	view = ansi.Strip(m.render())
	for _, want := range []string{"branch londok/T1-add-login from main", "/r.worktrees/T1-add-login", "2 commits on the branch · 1 uncommitted changes"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q:\n%s", want, view)
		}
	}

	// Dirty worktrees are not removed from the TUI.
	if cmd := press(m, char('x')); cmd != nil || m.confirm != nil || !strings.Contains(m.message, "--force") {
		t.Errorf("x on dirty: %q", m.message)
	}
	// A clean one is, after confirmation, never forced.
	r := tasks.reviews[1]
	r.Changes = nil
	tasks.reviews[1] = r
	runBatch(t, m, press(m, char('r')))
	press(m, char('x'))
	if m.confirm == nil || !strings.Contains(m.render(), "Remove the worktree of T1?") {
		t.Fatalf("no remove confirmation:\n%s", m.render())
	}
	run(t, m, press(m, char('y')))
	if got := tasks.called(); got != "plan T1; create-worktree T1; remove-worktree T1 force=false" {
		t.Errorf("calls = %q", got)
	}
}

// runBatch runs a command, including every command of a batch, feeding the
// messages back into the model.
func runBatch(t *testing.T, m *model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			runBatch(t, m, c)
		}
	case nil:
	default:
		m.Update(msg)
	}
}

func TestTasksHideClosedAndDelete(t *testing.T) {
	list := append(sampleTasks(),
		domain.Task{ID: 3, Project: "app", Title: "Old work", State: domain.TaskCompleted},
		domain.Task{ID: 4, Project: "app", Title: "Mistake", State: domain.TaskCancelled})
	tasks := &fakeTasks{list: list}
	m := taskModel(t, tasks)
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "Tasks (2 · 2 closed hidden, a shows)") || strings.Contains(view, "Old work") {
		t.Errorf("closed tasks shown by default:\n%s", view)
	}
	press(m, keyDown) // T2
	press(m, char('a'))
	view = ansi.Strip(m.render())
	if !strings.Contains(view, "Tasks (4)") || !strings.Contains(view, "Old work") || m.taskCursor != 1 {
		t.Errorf("a did not show closed tasks, or lost the selection (%d):\n%s", m.taskCursor, view)
	}
	press(m, keyDown, keyDown) // T4
	press(m, char('D'))
	if m.confirm == nil || !strings.Contains(m.confirm.title, "Delete T4?") {
		t.Fatalf("no confirmation: %+v", m.confirm)
	}
	runBatch(t, m, press(m, char('y')))
	runBatch(t, m, m.loadTasks())
	if got := tasks.called(); got != "delete T4" {
		t.Errorf("calls = %q", got)
	}
	// Hiding again keeps the selection on an open task.
	press(m, char('a'))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "Tasks (2 · 1 closed hidden, a shows)") {
		t.Errorf("after delete and hiding:\n%s", view)
	}
}

func TestTaskDiff(t *testing.T) {
	tasks := &fakeTasks{list: sampleTasks(), diffs: map[domain.TaskID]app.WorktreeDiff{1: {
		Worktree:  domain.Worktree{Branch: "londok/T1-add-login", BaseCommit: "0123456789abcdef", Path: "/r.worktrees/T1", State: domain.WorktreeActive},
		Committed: "diff --git a/x b/x\n@@ -1 +1 @@\n-old\n+new\x1b[31m\n",
		Untracked: []string{"notes.md"},
		Truncated: true,
	}}}
	m := taskModel(t, tasks)
	runBatch(t, m, press(m, keyEnter))
	if m.popup == nil {
		t.Fatalf("enter did not open the diff: %q", m.message)
	}
	raw := m.render()
	view := ansi.Strip(raw)
	for _, want := range []string{"T1 diff · Add login", "Committed on londok/T1-add-login since 0123456789", "-old", "+new",
		"Not committed yet, in /r.worktrees/T1", "nothing", "New files not added yet", "+ notes.md", "longer than shown"} {
		if !strings.Contains(view, want) {
			t.Errorf("diff missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(raw, "new\x1b[31m") {
		t.Error("escape codes from the diff reached the screen")
	}
	press(m, keyEnter)
	if m.popup != nil {
		t.Error("enter did not close the diff")
	}
	// A task without a worktree says how to get one.
	press(m, keyDown)
	runBatch(t, m, press(m, keyEnter))
	if m.popup != nil || !strings.Contains(m.message, "T2 has no worktree") {
		t.Errorf("no worktree: popup=%v %q", m.popup != nil, m.message)
	}
}
