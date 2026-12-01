package app

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// RunItem is one task in a run plan.
type RunItem struct {
	Task      domain.Task
	Readiness domain.Readiness
	Reason    string
	// Agent is the task's latest agent session in this Londok, if any.
	Agent *domain.AgentStatus
	// Warnings point out problems that do not stop the task, such as a
	// completed dependency whose branch is not merged.
	Warnings []string
}

// RunPlan is the state of every open task from orchestration's view.
type RunPlan struct {
	// Items are in dependency order.
	Items []RunItem
	// Running counts agent sessions running in this Londok, including
	// ones started by hand; all of them count against Max.
	Running int
	Max     int
}

// Count returns how many items have the given readiness.
func (p RunPlan) Count(r domain.Readiness) int {
	n := 0
	for _, it := range p.Items {
		if it.Readiness == r {
			n++
		}
	}
	return n
}

// Orchestrator starts agents on ready tasks, at most Max at a time, each in
// its task's worktree. It keeps no plan of its own: every Step recomputes
// readiness from the task database and the running sessions, so it is safe
// to stop and resume. It never changes a task's state except by starting
// work, never retries a failed start or session, and never merges.
type Orchestrator struct {
	tasks *TaskService
	ws    Runtime
	max   int

	mu       sync.Mutex // serializes Step
	errMu    sync.Mutex
	startErr map[domain.TaskID]string
	verified map[domain.AgentID]bool
	// verifying counts background criterion runs.
	verifying sync.WaitGroup
}

// NewOrchestrator returns an orchestrator allowing max concurrent agents.
func NewOrchestrator(tasks *TaskService, ws Runtime, max int) *Orchestrator {
	return &Orchestrator{tasks: tasks, ws: ws, max: max, startErr: map[domain.TaskID]string{}, verified: map[domain.AgentID]bool{}}
}

// ClearErrors forgets start failures so a new run tries those tasks again.
func (o *Orchestrator) ClearErrors() {
	o.errMu.Lock()
	defer o.errMu.Unlock()
	clear(o.startErr)
}

// Wait waits for background criterion runs.
func (o *Orchestrator) Wait() { o.verifying.Wait() }

// Plan assesses every open task, and closed tasks open ones depend on.
func (o *Orchestrator) Plan(ctx context.Context) (RunPlan, error) {
	all, err := o.tasks.Tasks(ctx, TaskFilter{})
	if err != nil {
		return RunPlan{}, err
	}
	deps, err := o.tasks.Dependencies(ctx)
	if err != nil {
		return RunPlan{}, err
	}
	byID := map[domain.TaskID]domain.Task{}
	for _, t := range all {
		byID[t.ID] = t
	}

	latest := map[domain.TaskID]domain.AgentStatus{}
	plan := RunPlan{Max: o.max}
	var agents []domain.AgentStatus
	if o.ws != nil { // nil when planning from the CLI, with no sessions
		agents = o.ws.Agents()
	}
	for _, a := range agents {
		if !a.State.Terminal() {
			plan.Running++
		}
		if a.TaskID == 0 {
			continue
		}
		if cur, ok := latest[a.TaskID]; !ok || a.StartedAt.After(cur.StartedAt) {
			latest[a.TaskID] = a
		}
	}

	var ids []domain.TaskID
	for _, t := range all {
		if !t.State.Closed() {
			ids = append(ids, t.ID)
		}
	}
	o.errMu.Lock()
	startErr := map[domain.TaskID]string{}
	for k, v := range o.startErr {
		startErr[k] = v
	}
	o.errMu.Unlock()

	for _, id := range deps.Order(ids) {
		t := byID[id]
		var depTasks []domain.Task
		var missing []domain.TaskID
		for _, d := range deps[id] {
			if dt, ok := byID[d]; ok {
				depTasks = append(depTasks, dt)
			} else {
				missing = append(missing, d)
			}
		}
		situation, agent, err := o.situation(ctx, t, latest)
		if err != nil {
			return RunPlan{}, err
		}
		situation.StartError = startErr[id]
		readiness, reason := domain.Assess(t, depTasks, missing, situation)
		item := RunItem{Task: t, Readiness: readiness, Reason: reason, Agent: agent}
		if readiness == domain.ReadyToStart {
			if _, active, err := o.tasks.ActiveWorktree(ctx, id); err != nil {
				return RunPlan{}, err
			} else if !active {
				if _, err := o.tasks.PlanWorktree(ctx, id, ""); err != nil {
					item.Readiness, item.Reason = domain.ReadyBlocked, "cannot create a worktree: "+err.Error()
				}
			}
			item.Warnings = o.mergeWarnings(ctx, t, depTasks)
		}
		plan.Items = append(plan.Items, item)
	}
	return plan, nil
}

// situation combines this Londok's sessions with the recorded ones, so a
// task whose session ended before a restart is not started again.
func (o *Orchestrator) situation(ctx context.Context, t domain.Task, latest map[domain.TaskID]domain.AgentStatus) (domain.TaskSituation, *domain.AgentStatus, error) {
	var s domain.TaskSituation
	if a, ok := latest[t.ID]; ok {
		agent := a
		if !a.State.Terminal() {
			s.Running = true
			return s, &agent, nil
		}
		s.SessionEnded = true
		s.SessionFailed = a.State == domain.AgentFailed
		return s, &agent, nil
	}
	sessions, err := o.tasks.Sessions(ctx, t.ID)
	if err != nil {
		return s, nil, err
	}
	for _, r := range sessions {
		// A recorded session that is not finished belonged to a Londok
		// that exited; it ended with it.
		s.SessionEnded = true
		s.SessionFailed = r.State == domain.AgentFailed
	}
	return s, nil, nil
}

func (o *Orchestrator) mergeWarnings(ctx context.Context, t domain.Task, deps []domain.Task) []string {
	var warnings []string
	for _, d := range deps {
		w, err := o.tasks.store.Worktree(ctx, d.ID)
		if err != nil {
			continue
		}
		if merged, ok := o.tasks.branchMerged(ctx, t, w); ok && !merged {
			warnings = append(warnings, fmt.Sprintf("%s's branch %s is not merged, so %s will not include its work", d.ID, w.Branch, t.ID))
		}
	}
	return warnings
}

// Step verifies the criteria of tasks whose sessions just ended, then starts
// agents on ready tasks while fewer than Max agents run. It returns the
// tasks it started.
func (o *Orchestrator) Step(ctx context.Context, size domain.TerminalSize) ([]domain.TaskID, error) {
	if o.ws == nil {
		return nil, fmt.Errorf("running agents is not available here")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	plan, err := o.Plan(ctx)
	if err != nil {
		return nil, err
	}
	o.verifyEnded(ctx, plan)

	var started []domain.TaskID
	free := o.max - plan.Running
	for _, it := range plan.Items {
		if free <= 0 {
			break
		}
		if it.Readiness != domain.ReadyToStart {
			continue
		}
		id := it.Task.ID
		if err := o.start(ctx, id, size); err != nil {
			o.errMu.Lock()
			o.startErr[id] = err.Error()
			o.errMu.Unlock()
			continue
		}
		started = append(started, id)
		free--
	}
	return started, nil
}

func (o *Orchestrator) start(ctx context.Context, id domain.TaskID, size domain.TerminalSize) error {
	if _, active, err := o.tasks.ActiveWorktree(ctx, id); err != nil {
		return err
	} else if !active {
		if _, err := o.tasks.CreateWorktree(ctx, id, ""); err != nil {
			return fmt.Errorf("create worktree: %w", err)
		}
	}
	_, err := o.tasks.Work(ctx, id, size)
	return err
}

// verifyEnded runs, once per session, the process criteria of a task whose
// agent session has ended. Results are evidence only. A criterion already
// run after the session ended is not run again: the daemon remembers ended
// sessions, so another orchestrator (a TUI opened later) sees them too.
func (o *Orchestrator) verifyEnded(ctx context.Context, plan RunPlan) {
	for _, it := range plan.Items {
		a := it.Agent
		if a == nil || !a.State.Terminal() || o.verified[a.ID] {
			continue
		}
		o.verified[a.ID] = true
		var criteria []int
		for i, c := range it.Task.Criteria {
			if c.Process != "" && !verifiedSince(c, a.FinishedAt) {
				criteria = append(criteria, i+1)
			}
		}
		if len(criteria) == 0 {
			continue
		}
		id := it.Task.ID
		vctx := context.WithoutCancel(ctx)
		o.verifying.Add(1)
		go func() {
			defer o.verifying.Done()
			for _, n := range criteria {
				_, _ = o.tasks.VerifyCriterion(vctx, id, n)
			}
		}()
	}
}

// verifiedSince reports whether a criterion's process ran after t.
func verifiedSince(c domain.Criterion, t time.Time) bool {
	return !t.IsZero() && c.LastRun != nil && c.LastRun.At.After(t)
}
