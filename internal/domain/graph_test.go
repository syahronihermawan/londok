package domain

import (
	"slices"
	"testing"
)

func TestWouldCycle(t *testing.T) {
	d := Dependencies{2: {1}, 3: {2}} // 3 -> 2 -> 1
	for _, tt := range []struct {
		task, other TaskID
		want        bool
	}{
		{1, 3, true},  // 1 -> 3 closes the loop
		{1, 1, true},  // self
		{4, 3, false}, // new leaf
		{3, 1, false}, // redundant but acyclic
		{2, 3, true},
	} {
		if got := d.WouldCycle(tt.task, tt.other); got != tt.want {
			t.Errorf("WouldCycle(%v, %v) = %v", tt.task, tt.other, got)
		}
	}
}

func TestOrder(t *testing.T) {
	d := Dependencies{1: {3}, 2: {1}, 4: {9}}
	got := d.Order([]TaskID{4, 2, 1, 3})
	if want := []TaskID{3, 1, 2, 4}; !slices.Equal(got, want) {
		t.Errorf("Order = %v, want %v", got, want)
	}
	// Corrupt cyclic data does not loop forever.
	cyclic := Dependencies{1: {2}, 2: {1}}
	if got := cyclic.Order([]TaskID{1, 2}); len(got) != 2 {
		t.Errorf("cyclic Order = %v", got)
	}
}

func TestAssess(t *testing.T) {
	task := func(id TaskID, s TaskState) Task { return Task{ID: id, State: s, Assignee: "dev/claude"} }
	done, open, failed := task(1, TaskCompleted), task(2, TaskAssigned), task(3, TaskCancelled)
	unassigned := Task{ID: 9, State: TaskPending}
	tests := []struct {
		name   string
		t      Task
		deps   []Task
		miss   []TaskID
		s      TaskSituation
		want   Readiness
		reason string
	}{
		{"ready, no deps", task(9, TaskAssigned), nil, nil, TaskSituation{}, ReadyToStart, ""},
		{"ready, deps completed", task(9, TaskPending), []Task{done}, nil, TaskSituation{}, ReadyToStart, ""},
		{"waiting", task(9, TaskAssigned), []Task{done, open}, nil, TaskSituation{}, ReadyWaiting, "waiting for T2"},
		{"dependency cancelled", task(9, TaskAssigned), []Task{open, failed}, nil, TaskSituation{}, ReadyBlocked, "dependency T3 failed or was cancelled"},
		{"missing dependency", task(9, TaskAssigned), nil, []TaskID{7}, TaskSituation{}, ReadyBlocked, "depends on unknown T7"},
		{"blocked", task(9, TaskBlocked), nil, nil, TaskSituation{}, ReadyBlocked, "the task is blocked"},
		{"unassigned", unassigned, nil, nil, TaskSituation{}, ReadyUnassigned, "no agent assigned"},
		{"running", task(9, TaskInProgress), nil, nil, TaskSituation{Running: true}, ReadyRunning, ""},
		{"session ended", task(9, TaskInProgress), nil, nil, TaskSituation{SessionEnded: true}, ReadyNeedsReview, "the agent session ended; review the work"},
		{"session failed", task(9, TaskInProgress), nil, nil, TaskSituation{SessionEnded: true, SessionFailed: true}, ReadyNeedsAttention, "the agent session failed"},
		{"start error", task(9, TaskAssigned), nil, nil, TaskSituation{StartError: "no claude"}, ReadyNeedsAttention, "no claude"},
		{"manual in progress", task(9, TaskInProgress), nil, nil, TaskSituation{}, ReadyInProgress, "in progress without an agent session"},
		{"closed", task(9, TaskCompleted), nil, nil, TaskSituation{Running: true}, ReadyClosed, "completed"},
	}
	for _, tt := range tests {
		got, reason := Assess(tt.t, tt.deps, tt.miss, tt.s)
		if got != tt.want || reason != tt.reason {
			t.Errorf("%s: Assess = %s %q, want %s %q", tt.name, got, reason, tt.want, tt.reason)
		}
	}
}
