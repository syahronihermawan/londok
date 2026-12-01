package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/syahronihermawan/londok/internal/domain"
)

const (
	// DefaultCriterionTimeout bounds one criterion process run.
	DefaultCriterionTimeout = 10 * time.Minute
	maxTitle                = 200
	maxDescription          = 16 << 10
	// MaxPrompt bounds the initial prompt sent to an agent; a single
	// command-line argument is limited to 128 KiB on Linux.
	MaxPrompt = 32 << 10
	// conflictRetries bounds retries after a concurrent change.
	conflictRetries = 3
)

// ErrConflict means a task changed between reading and saving it.
var ErrConflict = errors.New("task was changed concurrently")

// ErrDependencyCycle means a dependency would make tasks wait on each other.
var ErrDependencyCycle = errors.New("dependency cycle")

// TaskFilter selects tasks. Zero values select everything.
type TaskFilter struct {
	Project string
	States  []domain.TaskState
}

// TaskStore persists tasks, their history, and agent session records.
type TaskStore interface {
	// CreateTask stores a new task, assigning its ID, and records its
	// creation event.
	CreateTask(ctx context.Context, t domain.Task) (domain.Task, error)
	Task(ctx context.Context, id domain.TaskID) (domain.Task, error)
	Tasks(ctx context.Context, f TaskFilter) ([]domain.Task, error)
	// UpdateTask saves t and appends events in one transaction, provided the
	// stored version still equals t.Version; otherwise it returns
	// ErrConflict. It returns the task with its new version.
	UpdateTask(ctx context.Context, t domain.Task, events ...domain.TaskEvent) (domain.Task, error)
	TaskEvents(ctx context.Context, id domain.TaskID) ([]domain.TaskEvent, error)
	AgentSessionStore
	AgentSessions(ctx context.Context, task domain.TaskID) ([]domain.AgentSessionRecord, error)
	// SaveWorktree inserts or replaces a task's worktree record and appends
	// events, in one transaction.
	SaveWorktree(ctx context.Context, w domain.Worktree, events ...domain.TaskEvent) error
	// Worktree returns a task's latest worktree record, or ErrNotFound.
	Worktree(ctx context.Context, id domain.TaskID) (domain.Worktree, error)
	Dependencies(ctx context.Context) (domain.Dependencies, error)
	// SetDependency adds or removes "task depends on on" and appends events
	// atomically; adding returns ErrDependencyCycle for a cycle.
	SetDependency(ctx context.Context, task, on domain.TaskID, add bool, events ...domain.TaskEvent) error
	// DeleteTask removes a task with its criteria, history, and its own
	// dependencies, provided its stored version still equals version and it
	// has no agent session, no worktree record, and no dependents; otherwise
	// it returns ErrConflict (or ErrNotFound).
	DeleteTask(ctx context.Context, id domain.TaskID, version int) error
}

// AgentSessionStore records agent sessions durably.
type AgentSessionStore interface {
	// SaveAgentSession inserts or updates the record with the same
	// provider session ID.
	SaveAgentSession(ctx context.Context, rec domain.AgentSessionRecord) error
}

// TaskOptions configures a TaskService. Zero values select defaults.
type TaskOptions struct {
	CriterionTimeout time.Duration
	Now              func() time.Time
	// Git enables worktrees; nil disables them.
	Git Git
}

// TaskService manages tasks. Task state changes only through these
// methods, on the user's request; process and agent outcomes are recorded
// as evidence but never change a task's state by themselves.
type TaskService struct {
	store    TaskStore
	projects projectList
	// ws runs criterion processes and agents; nil disables both.
	ws               Runtime
	criterionTimeout time.Duration
	now              func() time.Time
	git              Git
}

// NewTaskService returns a service over store for the configured projects.
func NewTaskService(store TaskStore, projects []domain.Project, ws Runtime, opts TaskOptions) *TaskService {
	s := &TaskService{store: store, projects: projectList{list: projects}, ws: ws, criterionTimeout: opts.CriterionTimeout, now: opts.Now, git: opts.Git}
	if s.criterionTimeout <= 0 {
		s.criterionTimeout = DefaultCriterionTimeout
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s
}

// NewTask describes a task to create.
type NewTask struct {
	Project     string
	Workspace   string
	Title       string
	Description string
	Criteria    []domain.Criterion
}

// TaskEdit changes a task's text. Nil fields are left unchanged.
type TaskEdit struct {
	Title       *string
	Description *string
	AddCriteria []domain.Criterion
}

// UnmetCriteriaError is returned when completing a task whose criteria are
// not all met, unless the completion is forced.
type UnmetCriteriaError struct {
	Task  domain.TaskID
	Unmet []int
}

func (e *UnmetCriteriaError) Error() string {
	nums := make([]string, len(e.Unmet))
	for i, n := range e.Unmet {
		nums[i] = fmt.Sprint(n)
	}
	return fmt.Sprintf("%s has unmet criteria (%s): check them, verify them, or complete anyway", e.Task, strings.Join(nums, ", "))
}

// AddTask creates a pending task after validating its references.
func (s *TaskService) AddTask(ctx context.Context, n NewTask) (domain.Task, error) {
	n.Title = strings.TrimSpace(n.Title)
	if err := validateTitle(n.Title); err != nil {
		return domain.Task{}, err
	}
	if err := validateDescription(n.Description); err != nil {
		return domain.Task{}, err
	}
	ws, err := s.lookup(n.Project, n.Workspace)
	if err != nil {
		return domain.Task{}, err
	}
	for _, c := range n.Criteria {
		if err := validateCriterion(c, ws, n.Workspace); err != nil {
			return domain.Task{}, err
		}
	}
	now := s.now()
	return s.store.CreateTask(ctx, domain.Task{
		Project:     n.Project,
		Workspace:   n.Workspace,
		Title:       n.Title,
		Description: n.Description,
		Criteria:    n.Criteria,
		State:       domain.TaskPending,
		CreatedAt:   now,
		UpdatedAt:   now,
	})
}

// Task returns one task.
func (s *TaskService) Task(ctx context.Context, id domain.TaskID) (domain.Task, error) {
	return s.store.Task(ctx, id)
}

// Tasks lists tasks in ID order.
func (s *TaskService) Tasks(ctx context.Context, f TaskFilter) ([]domain.Task, error) {
	return s.store.Tasks(ctx, f)
}

// History returns a task's events, oldest first.
func (s *TaskService) History(ctx context.Context, id domain.TaskID) ([]domain.TaskEvent, error) {
	return s.store.TaskEvents(ctx, id)
}

// Sessions returns the agent sessions started for a task.
func (s *TaskService) Sessions(ctx context.Context, id domain.TaskID) ([]domain.AgentSessionRecord, error) {
	return s.store.AgentSessions(ctx, id)
}

// ProjectKnown reports whether a task's project is still configured.
func (s *TaskService) ProjectKnown(project string) bool {
	_, err := s.lookup(project, "")
	return err == nil
}

// EditTask changes a task's title, description, or criteria.
func (s *TaskService) EditTask(ctx context.Context, id domain.TaskID, e TaskEdit) (domain.Task, error) {
	return s.update(ctx, id, func(t *domain.Task) ([]domain.TaskEvent, error) {
		var changed []string
		if e.Title != nil {
			title := strings.TrimSpace(*e.Title)
			if err := validateTitle(title); err != nil {
				return nil, err
			}
			t.Title = title
			changed = append(changed, "title")
		}
		if e.Description != nil {
			if err := validateDescription(*e.Description); err != nil {
				return nil, err
			}
			t.Description = *e.Description
			changed = append(changed, "description")
		}
		if len(e.AddCriteria) > 0 {
			ws, err := s.lookup(t.Project, t.Workspace)
			if err != nil {
				return nil, err
			}
			for _, c := range e.AddCriteria {
				if err := validateCriterion(c, ws, t.Workspace); err != nil {
					return nil, err
				}
			}
			t.Criteria = append(t.Criteria, e.AddCriteria...)
			changed = append(changed, fmt.Sprintf("%d criteria added", len(e.AddCriteria)))
		}
		if len(changed) == 0 {
			return nil, errors.New("nothing to change")
		}
		return []domain.TaskEvent{{Kind: domain.TaskEventEdited, Note: strings.Join(changed, ", ")}}, nil
	})
}

// Assign sets the agent ("workspace/agent") a task is meant for; an empty
// assignee unassigns it. A pending task becomes assigned and an assigned
// task without an assignee becomes pending again.
func (s *TaskService) Assign(ctx context.Context, id domain.TaskID, assignee string) (domain.Task, error) {
	return s.update(ctx, id, func(t *domain.Task) ([]domain.TaskEvent, error) {
		if t.State.Closed() {
			return nil, fmt.Errorf("%s is %s", t.ID, t.State)
		}
		if assignee != "" {
			if _, _, err := s.agentFor(t.Project, assignee); err != nil {
				return nil, err
			}
		}
		t.Assignee = assignee
		events := []domain.TaskEvent{{Kind: domain.TaskEventAssigned, Note: assigneeNote(assignee)}}
		switch {
		case assignee != "" && t.State == domain.TaskPending:
			events = append(events, stateEvent(t, domain.TaskAssigned, ""))
		case assignee == "" && t.State == domain.TaskAssigned:
			events = append(events, stateEvent(t, domain.TaskPending, ""))
		}
		return events, nil
	})
}

func assigneeNote(a string) string {
	if a == "" {
		return "unassigned"
	}
	return a
}

// SetState changes a task's state. Completion goes through Complete, which
// checks the task's criteria.
func (s *TaskService) SetState(ctx context.Context, id domain.TaskID, to domain.TaskState, note string) (domain.Task, error) {
	if to == domain.TaskCompleted {
		return domain.Task{}, errors.New("use Complete to complete a task")
	}
	return s.update(ctx, id, func(t *domain.Task) ([]domain.TaskEvent, error) {
		if !domain.CanTransitionTask(t.State, to) {
			return nil, fmt.Errorf("%s: %s -> %s: %w", t.ID, t.State, to, domain.ErrInvalidTransition)
		}
		ev := stateEvent(t, to, note)
		if to == domain.TaskInProgress {
			t.CompletedAt = time.Time{} // reopened
		}
		return []domain.TaskEvent{ev}, nil
	})
}

// TaskInUseError explains why a task cannot be deleted.
type TaskInUseError struct {
	Task    domain.TaskID
	Reasons []string
}

func (e *TaskInUseError) Error() string {
	return fmt.Sprintf("%s cannot be deleted: %s; cancel it instead", e.Task, strings.Join(e.Reasons, ", "))
}

// Delete removes a task created by mistake. Only a task that nothing refers
// to can go: no agent ever worked on it, it never had a worktree, no task
// depends on it, and it is not in progress. Anything else is a
// *TaskInUseError; such tasks are cancelled instead, which keeps their
// history.
func (s *TaskService) Delete(ctx context.Context, id domain.TaskID) error {
	t, err := s.store.Task(ctx, id)
	if err != nil {
		return err
	}
	var reasons []string
	if t.State == domain.TaskInProgress {
		reasons = append(reasons, "it is in progress")
	}
	sessions, err := s.store.AgentSessions(ctx, id)
	if err != nil {
		return err
	}
	if len(sessions) > 0 {
		reasons = append(reasons, fmt.Sprintf("agents worked on it (%d sessions)", len(sessions)))
	}
	if _, err := s.store.Worktree(ctx, id); err == nil {
		reasons = append(reasons, "it has a worktree record")
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	deps, err := s.store.Dependencies(ctx)
	if err != nil {
		return err
	}
	var dependents []domain.TaskID
	for task, on := range deps {
		if slices.Contains(on, id) {
			dependents = append(dependents, task)
		}
	}
	if len(dependents) > 0 {
		slices.Sort(dependents)
		reasons = append(reasons, joinIDs(dependents)+" depend on it")
	}
	if len(reasons) > 0 {
		return &TaskInUseError{Task: id, Reasons: reasons}
	}
	return s.store.DeleteTask(ctx, id, t.Version)
}

// Complete marks a task completed. Unless force is set, every criterion must
// be checked or passed by its latest run; otherwise an *UnmetCriteriaError
// is returned and nothing changes.
func (s *TaskService) Complete(ctx context.Context, id domain.TaskID, note string, force bool) (domain.Task, error) {
	return s.update(ctx, id, func(t *domain.Task) ([]domain.TaskEvent, error) {
		if !domain.CanTransitionTask(t.State, domain.TaskCompleted) {
			return nil, fmt.Errorf("%s: %s -> completed: %w", t.ID, t.State, domain.ErrInvalidTransition)
		}
		unmet := t.UnmetCriteria()
		if len(unmet) > 0 && !force {
			return nil, &UnmetCriteriaError{Task: t.ID, Unmet: unmet}
		}
		if len(unmet) > 0 {
			note = strings.TrimSpace(note + fmt.Sprintf(" (completed with %d unmet criteria)", len(unmet)))
		}
		ev := stateEvent(t, domain.TaskCompleted, note)
		t.CompletedAt = s.now()
		return []domain.TaskEvent{ev}, nil
	})
}

// SetCriterion checks or unchecks criterion n (1-based).
func (s *TaskService) SetCriterion(ctx context.Context, id domain.TaskID, n int, checked bool) (domain.Task, error) {
	return s.update(ctx, id, func(t *domain.Task) ([]domain.TaskEvent, error) {
		c, err := criterion(t, n)
		if err != nil {
			return nil, err
		}
		c.Checked = checked
		kind := domain.TaskEventCriterionUnchecked
		c.CheckedAt = time.Time{}
		if checked {
			kind = domain.TaskEventCriterionChecked
			c.CheckedAt = s.now()
		}
		return []domain.TaskEvent{{Kind: kind, Note: fmt.Sprintf("%d. %s", n, c.Text)}}, nil
	})
}

// VerifyCriterion runs criterion n's process, waits for it to finish (up to
// the criterion timeout), and records the result as evidence.
func (s *TaskService) VerifyCriterion(ctx context.Context, id domain.TaskID, n int) (domain.CriterionRun, error) {
	if s.ws == nil {
		return domain.CriterionRun{}, errors.New("running criteria is not available here")
	}
	t, err := s.store.Task(ctx, id)
	if err != nil {
		return domain.CriterionRun{}, err
	}
	c, err := criterion(&t, n)
	if err != nil {
		return domain.CriterionRun{}, err
	}
	if c.Process == "" {
		return domain.CriterionRun{}, fmt.Errorf("criterion %d has no process to run", n)
	}
	def, err := s.processDef(t, c.Process)
	if err != nil {
		return domain.CriterionRun{}, err
	}
	dir, err := s.runDir(ctx, t, def.WorkingDir)
	if err != nil {
		return domain.CriterionRun{}, err
	}
	pid, err := s.ws.StartProcess(ctx, t.Project, t.Workspace, c.Process, StartOptions{WorkDir: dir})
	if err != nil {
		return domain.CriterionRun{}, err
	}
	run := s.waitProcess(ctx, pid)
	_, err = s.update(ctx, id, func(t *domain.Task) ([]domain.TaskEvent, error) {
		c, err := criterion(t, n)
		if err != nil {
			return nil, err
		}
		c.LastRun = &run
		result := "failed"
		if run.Passed() {
			result = "passed"
		}
		note := fmt.Sprintf("%d. %s: %s (%s)", n, c.Process, result, run.Detail)
		return []domain.TaskEvent{{Kind: domain.TaskEventCriterionRun, Note: note}}, nil
	})
	return run, err
}

// waitProcess waits for a run to finish, stopping it after the criterion
// timeout or when ctx ends.
func (s *TaskService) waitProcess(ctx context.Context, pid domain.ProcessID) domain.CriterionRun {
	deadline := time.Now().Add(s.criterionTimeout)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	detail := ""
	for {
		st, err := s.ws.Status(pid)
		if err != nil {
			return domain.CriterionRun{ProcessID: pid, State: domain.StateUnknown, Detail: err.Error(), At: s.now()}
		}
		if st.State.Terminal() {
			if detail == "" {
				detail = DescribeExit(st)
			}
			return domain.CriterionRun{ProcessID: pid, State: st.State, ExitCode: st.ExitCode, Detail: detail, At: s.now()}
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			detail = "cancelled"
			_ = s.ws.StopProcess(context.WithoutCancel(ctx), pid, StopOptions{})
			continue
		}
		if detail == "" && time.Now().After(deadline) {
			detail = fmt.Sprintf("timed out after %s", s.criterionTimeout)
			_ = s.ws.StopProcess(context.WithoutCancel(ctx), pid, StopOptions{})
		}
	}
}

// Task history entries for dependencies.
const (
	TaskEventDependencyAdded   domain.TaskEventKind = "dependency_added"
	TaskEventDependencyRemoved domain.TaskEventKind = "dependency_removed"
)

// Depend records that task depends on on. Cycles are refused.
func (s *TaskService) Depend(ctx context.Context, task, on domain.TaskID) error {
	return s.setDependency(ctx, task, on, true)
}

// Undepend removes a dependency.
func (s *TaskService) Undepend(ctx context.Context, task, on domain.TaskID) error {
	return s.setDependency(ctx, task, on, false)
}

func (s *TaskService) setDependency(ctx context.Context, task, on domain.TaskID, add bool) error {
	t, err := s.store.Task(ctx, task)
	if err != nil {
		return err
	}
	other, err := s.store.Task(ctx, on)
	if err != nil {
		return err
	}
	if add && t.Project != other.Project {
		return fmt.Errorf("%s and %s belong to different projects", t.ID, other.ID)
	}
	kind := TaskEventDependencyRemoved
	if add {
		kind = TaskEventDependencyAdded
	}
	ev := domain.TaskEvent{TaskID: task, At: s.now(), Kind: kind, Note: other.ID.String() + ": " + other.Title}
	return s.store.SetDependency(ctx, task, on, add, ev)
}

// Dependencies returns every task dependency.
func (s *TaskService) Dependencies(ctx context.Context) (domain.Dependencies, error) {
	return s.store.Dependencies(ctx)
}

// handoffNote tells an agent which completed tasks its task builds on, and
// whether their branches are already in the code it starts from.
func (s *TaskService) handoffNote(ctx context.Context, t domain.Task) (string, error) {
	deps, err := s.store.Dependencies(ctx)
	if err != nil {
		return "", err
	}
	if len(deps[t.ID]) == 0 {
		return "", nil
	}
	var b strings.Builder
	b.WriteString("\n\nThis task builds on:\n")
	for _, id := range deps[t.ID] {
		d, err := s.store.Task(ctx, id)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "- %s: %s (%s)", d.ID, d.Title, d.State)
		if w, err := s.store.Worktree(ctx, id); err == nil {
			fmt.Fprintf(&b, ", branch %s", w.Branch)
			if merged, ok := s.branchMerged(ctx, t, w); ok && !merged {
				b.WriteString(", not merged into the code this task starts from")
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// branchMerged reports whether a dependency's branch is contained in what
// t works on: its worktree's base, or the repository's checked-out commit.
// ok is false when that cannot be determined.
func (s *TaskService) branchMerged(ctx context.Context, t domain.Task, dep domain.Worktree) (merged, ok bool) {
	if s.git == nil {
		return false, false
	}
	target := "HEAD"
	if w, active, err := s.ActiveWorktree(ctx, t.ID); err == nil && active {
		target = w.BaseCommit
	}
	merged, err := s.git.IsAncestor(ctx, dep.Repo, dep.Branch, target)
	return merged, err == nil
}

// WorkPrompt is the initial prompt sent to an agent working on a task.
func WorkPrompt(t domain.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Task %s: %s\n", t.ID, t.Title)
	if d := strings.TrimSpace(t.Description); d != "" {
		b.WriteString("\n" + d + "\n")
	}
	if len(t.Criteria) > 0 {
		b.WriteString("\nAcceptance criteria:\n")
		for _, c := range t.Criteria {
			if c.Process != "" {
				fmt.Fprintf(&b, "- %s (verified by running %q)\n", c.Text, c.Process)
			} else {
				fmt.Fprintf(&b, "- %s\n", c.Text)
			}
		}
	}
	b.WriteString("\nWhen you are done, summarize what you changed. The user will review the work and decide whether the task is complete.")
	return b.String()
}

// worktreeNote tells an agent it works on an isolated branch.
func worktreeNote(w domain.Worktree) string {
	return fmt.Sprintf("\n\nYou are working in a separate Git worktree on branch %s. Commit your changes to this branch when you are done; do not merge or push.", w.Branch)
}

// processDef returns a process definition of the task's workspace.
func (s *TaskService) processDef(t domain.Task, name string) (domain.ProcessDefinition, error) {
	ws, err := s.lookup(t.Project, t.Workspace)
	if err != nil {
		return domain.ProcessDefinition{}, err
	}
	if ws != nil {
		for _, def := range ws.Processes {
			if def.Name == name {
				return def, nil
			}
		}
	}
	return domain.ProcessDefinition{}, fmt.Errorf("process %q in %s/%s: %w", name, t.Project, t.Workspace, ErrNotFound)
}

// Work starts the task's assigned agent with the task as its first prompt
// and marks the task in progress. The session is interactive and keeps the
// agent's configured permission mode; the user stays in control of it.
func (s *TaskService) Work(ctx context.Context, id domain.TaskID, size domain.TerminalSize) (domain.AgentID, error) {
	if s.ws == nil {
		return "", errors.New("starting agents is not available here")
	}
	t, err := s.store.Task(ctx, id)
	if err != nil {
		return "", err
	}
	if t.Assignee == "" {
		return "", fmt.Errorf("%s has no assigned agent", t.ID)
	}
	if t.State.Closed() {
		return "", fmt.Errorf("%s is %s", t.ID, t.State)
	}
	workspace, agent, err := s.agentFor(t.Project, t.Assignee)
	if err != nil {
		return "", err
	}
	ws, err := s.lookup(t.Project, workspace)
	if err != nil {
		return "", err
	}
	def, _ := ws.Agent(agent)
	dir, err := s.runDir(ctx, t, def.WorkingDir)
	if err != nil {
		return "", err
	}
	handoff, err := s.handoffNote(ctx, t)
	if err != nil {
		return "", err
	}
	prompt := WorkPrompt(t) + handoff
	if def.Mode == domain.ModeHeadless {
		prompt += "\n\nYou run without a person to approve actions: anything not allowed in advance is denied. If you are blocked, say exactly what you need."
	}
	if w, active, err := s.ActiveWorktree(ctx, t.ID); err != nil {
		return "", err
	} else if active {
		prompt += worktreeNote(w)
	}
	if len(prompt) > MaxPrompt {
		return "", fmt.Errorf("%s is too long to send as a prompt (%d bytes, limit %d)", t.ID, len(prompt), MaxPrompt)
	}
	aid, err := s.ws.StartAgent(ctx, t.Project, workspace, agent, StartOptions{TerminalSize: size, Prompt: prompt, TaskID: t.ID, WorkDir: dir})
	if err != nil {
		return "", err
	}
	_, err = s.update(ctx, id, func(t *domain.Task) ([]domain.TaskEvent, error) {
		events := []domain.TaskEvent{{Kind: domain.TaskEventAgentStarted, Note: string(aid)}}
		if t.State == domain.TaskPending || t.State == domain.TaskAssigned || t.State == domain.TaskBlocked || t.State == domain.TaskFailed {
			events = append(events, stateEvent(t, domain.TaskInProgress, "agent started"))
		}
		return events, nil
	})
	return aid, err
}

// AssignedAgent returns the definition of a task's assigned agent.
func (s *TaskService) AssignedAgent(ctx context.Context, id domain.TaskID) (domain.AgentDefinition, error) {
	t, err := s.store.Task(ctx, id)
	if err != nil {
		return domain.AgentDefinition{}, err
	}
	if t.Assignee == "" {
		return domain.AgentDefinition{}, fmt.Errorf("%s has no assigned agent", t.ID)
	}
	workspace, agent, err := s.agentFor(t.Project, t.Assignee)
	if err != nil {
		return domain.AgentDefinition{}, err
	}
	ws, err := s.lookup(t.Project, workspace)
	if err != nil {
		return domain.AgentDefinition{}, err
	}
	def, _ := ws.Agent(agent)
	return def, nil
}

// update loads a task, applies f, and saves it with f's events, retrying a
// few times if another writer changed the task in between.
func (s *TaskService) update(ctx context.Context, id domain.TaskID, f func(*domain.Task) ([]domain.TaskEvent, error)) (domain.Task, error) {
	for attempt := 0; ; attempt++ {
		t, err := s.store.Task(ctx, id)
		if err != nil {
			return domain.Task{}, err
		}
		events, err := f(&t)
		if err != nil {
			return domain.Task{}, err
		}
		now := s.now()
		t.UpdatedAt = now
		for i := range events {
			events[i].TaskID, events[i].At = t.ID, now
		}
		saved, err := s.store.UpdateTask(ctx, t, events...)
		if errors.Is(err, ErrConflict) && attempt < conflictRetries {
			continue
		}
		return saved, err
	}
}

// stateEvent moves t to state to and returns the matching event.
func stateEvent(t *domain.Task, to domain.TaskState, note string) domain.TaskEvent {
	ev := domain.TaskEvent{Kind: domain.TaskEventStateChanged, From: t.State, To: to, Note: note}
	t.State = to
	return ev
}

func criterion(t *domain.Task, n int) (*domain.Criterion, error) {
	if n < 1 || n > len(t.Criteria) {
		return nil, fmt.Errorf("%s has no criterion %d (it has %d)", t.ID, n, len(t.Criteria))
	}
	return &t.Criteria[n-1], nil
}

// SetProjects replaces the configured projects.
func (s *TaskService) SetProjects(projects []domain.Project) { s.projects.set(projects) }

func (s *TaskService) lookup(project, workspace string) (*domain.Workspace, error) {
	for _, p := range s.projects.all() {
		if p.Name != project {
			continue
		}
		if workspace == "" {
			return nil, nil
		}
		if ws, ok := p.Workspace(workspace); ok {
			return &ws, nil
		}
		return nil, fmt.Errorf("workspace %q in project %q: %w", workspace, project, ErrNotFound)
	}
	return nil, fmt.Errorf("project %q: %w", project, ErrNotFound)
}

// agentFor resolves an assignee "workspace/agent" in a project.
func (s *TaskService) agentFor(project, assignee string) (string, string, error) {
	workspace, agent, ok := strings.Cut(assignee, "/")
	if !ok || workspace == "" || agent == "" {
		return "", "", fmt.Errorf("invalid assignee %q (expected workspace/agent)", assignee)
	}
	ws, err := s.lookup(project, workspace)
	if err != nil {
		return "", "", err
	}
	if _, ok := ws.Agent(agent); !ok {
		return "", "", fmt.Errorf("agent %q in %s/%s: %w", agent, project, workspace, ErrNotFound)
	}
	return workspace, agent, nil
}

func validateTitle(title string) error {
	switch {
	case title == "":
		return errors.New("title is required")
	case strings.ContainsAny(title, "\n\r"):
		return errors.New("title must be a single line")
	case utf8.RuneCountInString(title) > maxTitle:
		return fmt.Errorf("title is longer than %d characters", maxTitle)
	}
	return nil
}

func validateDescription(d string) error {
	if len(d) > maxDescription {
		return fmt.Errorf("description is longer than %d bytes", maxDescription)
	}
	if strings.ContainsRune(d, 0) {
		return errors.New("description must not contain NUL bytes")
	}
	return nil
}

func validateCriterion(c domain.Criterion, ws *domain.Workspace, workspace string) error {
	if strings.TrimSpace(c.Text) == "" {
		return errors.New("criterion text is required")
	}
	if c.Process == "" {
		return nil
	}
	if ws == nil {
		return fmt.Errorf("criterion %q runs %q: the task needs a workspace", c.Text, c.Process)
	}
	for _, def := range ws.Processes {
		if def.Name == c.Process {
			if def.Mode != domain.ModeManaged {
				return fmt.Errorf("criterion %q: process %q must be managed, not %s", c.Text, c.Process, def.Mode)
			}
			return nil
		}
	}
	return fmt.Errorf("criterion %q: process %q in workspace %q: %w", c.Text, c.Process, workspace, ErrNotFound)
}
