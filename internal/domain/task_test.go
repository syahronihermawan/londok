package domain

import "testing"

func TestParseTaskID(t *testing.T) {
	for in, want := range map[string]TaskID{"T12": 12, "t3": 3, "7": 7} {
		got, err := ParseTaskID(in)
		if err != nil || got != want {
			t.Errorf("ParseTaskID(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "T", "T0", "T-1", "X1", "T1a"} {
		if _, err := ParseTaskID(in); err == nil {
			t.Errorf("ParseTaskID(%q) succeeded", in)
		}
	}
	if TaskID(42).String() != "T42" {
		t.Error("String")
	}
}

func TestTaskTransitions(t *testing.T) {
	allowed := [][2]TaskState{
		{TaskPending, TaskAssigned}, {TaskPending, TaskInProgress}, {TaskPending, TaskCancelled},
		{TaskAssigned, TaskInProgress}, {TaskAssigned, TaskBlocked}, {TaskAssigned, TaskPending}, {TaskAssigned, TaskCancelled},
		{TaskInProgress, TaskCompleted}, {TaskInProgress, TaskFailed}, {TaskInProgress, TaskBlocked}, {TaskInProgress, TaskCancelled},
		{TaskBlocked, TaskInProgress}, {TaskBlocked, TaskFailed}, {TaskBlocked, TaskCancelled},
		{TaskCompleted, TaskInProgress}, {TaskFailed, TaskInProgress}, {TaskFailed, TaskCancelled},
	}
	all := []TaskState{TaskPending, TaskAssigned, TaskInProgress, TaskBlocked, TaskCompleted, TaskFailed, TaskCancelled}
	ok := map[[2]TaskState]bool{}
	for _, a := range allowed {
		ok[a] = true
	}
	for _, from := range all {
		for _, to := range all {
			if got := CanTransitionTask(from, to); got != ok[[2]TaskState{from, to}] {
				t.Errorf("CanTransitionTask(%s, %s) = %v", from, to, got)
			}
		}
	}
	// Completing directly from pending skips the work: not allowed.
	if CanTransitionTask(TaskPending, TaskCompleted) {
		t.Error("pending -> completed allowed")
	}
}

func TestUnmetCriteria(t *testing.T) {
	zero, one := 0, 1
	task := Task{Criteria: []Criterion{
		{Text: "checked", Checked: true},
		{Text: "unchecked"},
		{Text: "passed", Process: "tests", LastRun: &CriterionRun{State: StateExited, ExitCode: &zero}},
		{Text: "failed run", Process: "tests", LastRun: &CriterionRun{State: StateFailed, ExitCode: &one}},
		{Text: "never run", Process: "tests"},
	}}
	got := task.UnmetCriteria()
	if len(got) != 3 || got[0] != 2 || got[1] != 4 || got[2] != 5 {
		t.Errorf("UnmetCriteria = %v, want [2 4 5]", got)
	}
}
