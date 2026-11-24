package domain

import (
	"fmt"
	"slices"
	"strings"
)

// Dependencies maps a task to the tasks it depends on.
type Dependencies map[TaskID][]TaskID

// WouldCycle reports whether making task depend on other would create a
// dependency cycle (including a task depending on itself).
func (d Dependencies) WouldCycle(task, other TaskID) bool {
	if task == other {
		return true
	}
	// A cycle appears if task is already reachable from other.
	seen := map[TaskID]bool{}
	stack := []TaskID{other}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == task {
			return true
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		stack = append(stack, d[cur]...)
	}
	return false
}

// Order returns ids so that every task comes after the tasks it depends on;
// ties keep ID order. Dependencies outside ids are ignored.
func (d Dependencies) Order(ids []TaskID) []TaskID {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	in := map[TaskID]bool{}
	for _, id := range sorted {
		in[id] = true
	}
	done := map[TaskID]bool{}
	var out []TaskID
	var visit func(TaskID, map[TaskID]bool)
	visit = func(id TaskID, path map[TaskID]bool) {
		if done[id] || path[id] {
			return // path guards against cycles in corrupt data
		}
		path[id] = true
		deps := slices.Clone(d[id])
		slices.Sort(deps)
		for _, dep := range deps {
			if in[dep] {
				visit(dep, path)
			}
		}
		delete(path, id)
		done[id] = true
		out = append(out, id)
	}
	for _, id := range sorted {
		visit(id, map[TaskID]bool{})
	}
	return out
}

// Readiness says whether orchestration may start an agent on a task.
type Readiness string

const (
	// ReadyToStart: every condition holds; an agent may start.
	ReadyToStart Readiness = "ready"
	// ReadyRunning: an agent session for the task is running.
	ReadyRunning Readiness = "running"
	// ReadyWaiting: a dependency is not completed yet.
	ReadyWaiting Readiness = "waiting"
	// ReadyBlocked: the task cannot proceed without the user (blocked,
	// or a dependency failed or was cancelled).
	ReadyBlocked Readiness = "blocked"
	// ReadyUnassigned: the task has no agent.
	ReadyUnassigned Readiness = "unassigned"
	// ReadyNeedsReview: an agent session for the task has ended; the user
	// reviews the work. Orchestration never restarts it.
	ReadyNeedsReview Readiness = "needs_review"
	// ReadyNeedsAttention: starting or running an agent failed; the user
	// decides what to do. Orchestration never retries.
	ReadyNeedsAttention Readiness = "needs_attention"
	// ReadyInProgress: the task is in progress without a DevDock agent
	// session, for example because the user works on it directly.
	ReadyInProgress Readiness = "in_progress"
	// ReadyClosed: completed, failed, or cancelled.
	ReadyClosed Readiness = "closed"
)

// TaskSituation is what orchestration knows about a task besides the task
// itself.
type TaskSituation struct {
	// Running is set while an agent session for the task runs.
	Running bool
	// SessionEnded is set once an agent session for the task has ended.
	SessionEnded bool
	// SessionFailed is set if the latest ended session failed.
	SessionFailed bool
	// StartError is a failure to start the task's agent.
	StartError string
}

// Assess decides a task's readiness and explains it. deps holds the tasks
// t depends on; a missing dependency blocks the task.
func Assess(t Task, deps []Task, missing []TaskID, s TaskSituation) (Readiness, string) {
	switch {
	case t.State.Closed():
		return ReadyClosed, string(t.State)
	case s.Running:
		return ReadyRunning, ""
	case s.StartError != "":
		return ReadyNeedsAttention, s.StartError
	case s.SessionFailed:
		return ReadyNeedsAttention, "the agent session failed"
	case s.SessionEnded:
		return ReadyNeedsReview, "the agent session ended; review the work"
	case t.State == TaskBlocked:
		return ReadyBlocked, "the task is blocked"
	}
	if len(missing) > 0 {
		return ReadyBlocked, "depends on unknown " + joinIDs(missing)
	}
	var stuck, waiting []TaskID
	for _, d := range deps {
		switch d.State {
		case TaskCompleted:
		case TaskFailed, TaskCancelled:
			stuck = append(stuck, d.ID)
		default:
			waiting = append(waiting, d.ID)
		}
	}
	switch {
	case len(stuck) > 0:
		return ReadyBlocked, fmt.Sprintf("dependency %s failed or was cancelled", joinIDs(stuck))
	case len(waiting) > 0:
		return ReadyWaiting, "waiting for " + joinIDs(waiting)
	case t.State == TaskInProgress:
		return ReadyInProgress, "in progress without an agent session"
	case t.Assignee == "":
		return ReadyUnassigned, "no agent assigned"
	}
	return ReadyToStart, ""
}

func joinIDs(ids []TaskID) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = id.String()
	}
	return strings.Join(s, ", ")
}
