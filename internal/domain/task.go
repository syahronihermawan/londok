package domain

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// TaskID identifies a task. IDs are sequential and never reused; they are
// shown as "T<n>".
type TaskID int64

func (id TaskID) String() string { return "T" + strconv.FormatInt(int64(id), 10) }

// ParseTaskID accepts "T12", "t12", or "12".
func ParseTaskID(s string) (TaskID, error) {
	n, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimPrefix(s, "T"), "t"), 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid task id %q (expected T<number>)", s)
	}
	return TaskID(n), nil
}

// TaskState is the lifecycle state of a task. It is changed by the user,
// never inferred from process or agent state.
type TaskState string

const (
	TaskPending    TaskState = "pending"
	TaskAssigned   TaskState = "assigned"
	TaskInProgress TaskState = "in_progress"
	TaskBlocked    TaskState = "blocked"
	TaskCompleted  TaskState = "completed"
	TaskFailed     TaskState = "failed"
	TaskCancelled  TaskState = "cancelled"
)

var taskTransitions = map[TaskState][]TaskState{
	TaskPending:    {TaskAssigned, TaskInProgress, TaskCancelled},
	TaskAssigned:   {TaskPending, TaskInProgress, TaskBlocked, TaskCancelled},
	TaskInProgress: {TaskBlocked, TaskCompleted, TaskFailed, TaskCancelled},
	TaskBlocked:    {TaskInProgress, TaskFailed, TaskCancelled},
	// Finished work can be reopened if review finds a problem.
	TaskCompleted: {TaskInProgress},
	TaskFailed:    {TaskInProgress, TaskCancelled},
	TaskCancelled: {},
}

// CanTransitionTask reports whether a task may move from one state to another.
func CanTransitionTask(from, to TaskState) bool {
	for _, next := range taskTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

// Closed reports whether no more work is expected on the task.
func (s TaskState) Closed() bool {
	return s == TaskCompleted || s == TaskFailed || s == TaskCancelled
}

// ErrInvalidTransition is returned for a task state change that is not allowed.
var ErrInvalidTransition = errors.New("invalid task state change")

// Criterion is one validation criterion of a task: a check the user ticks,
// or a command (a configured process) whose result is recorded as evidence.
type Criterion struct {
	Text string
	// Process, if set, is a process of the task's workspace run to verify
	// the criterion. Its result is evidence, not a verdict.
	Process   string
	Checked   bool
	CheckedAt time.Time
	// LastRun is the latest run of Process, if any.
	LastRun *CriterionRun
}

// CriterionRun records one run of a criterion's process.
type CriterionRun struct {
	ProcessID ProcessID
	State     ProcessState
	ExitCode  *int
	// Detail explains the outcome, for example a timeout.
	Detail string
	At     time.Time
}

// Passed reports whether the run exited successfully.
func (r *CriterionRun) Passed() bool {
	return r != nil && r.State == StateExited && r.ExitCode != nil && *r.ExitCode == 0
}

// Task is a unit of work. It references configuration by name.
type Task struct {
	ID          TaskID
	Project     string
	Workspace   string // optional
	Title       string
	Description string
	State       TaskState
	// Assignee names an agent definition as "workspace/agent" in the
	// task's project. It is a reference only.
	Assignee string
	Criteria []Criterion
	// Version increases with every change, so concurrent writers (CLI and
	// TUI) cannot silently overwrite each other.
	Version     int
	CreatedAt   time.Time
	UpdatedAt   time.Time
	CompletedAt time.Time
}

// UnmetCriteria lists the criteria that are neither checked nor passed by
// their latest run, as 1-based positions.
func (t Task) UnmetCriteria() []int {
	var unmet []int
	for i, c := range t.Criteria {
		if !c.Checked && !c.LastRun.Passed() {
			unmet = append(unmet, i+1)
		}
	}
	return unmet
}

// TaskEventKind classifies task history entries.
type TaskEventKind string

const (
	TaskEventCreated            TaskEventKind = "created"
	TaskEventEdited             TaskEventKind = "edited"
	TaskEventAssigned           TaskEventKind = "assigned"
	TaskEventStateChanged       TaskEventKind = "state_changed"
	TaskEventCriterionChecked   TaskEventKind = "criterion_checked"
	TaskEventCriterionUnchecked TaskEventKind = "criterion_unchecked"
	TaskEventCriterionRun       TaskEventKind = "criterion_run"
	TaskEventAgentStarted       TaskEventKind = "agent_started"
)

// TaskEvent is one entry in a task's history.
type TaskEvent struct {
	TaskID TaskID
	At     time.Time
	Kind   TaskEventKind
	From   TaskState
	To     TaskState
	Note   string
}

// AgentSessionRecord is the durable record of an agent session.
type AgentSessionRecord struct {
	ProviderSessionID string
	AgentID           AgentID
	Provider          string
	Project           string
	Workspace         string
	Agent             string
	TaskID            TaskID // zero if not started for a task
	StartedAt         time.Time
	FinishedAt        time.Time
	State             AgentState
}
