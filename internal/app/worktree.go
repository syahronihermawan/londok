package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/syahronihermawan/londok/internal/domain"
)

// Git is the Git functionality worktrees need. Implementations never commit,
// merge, push, reset, or clean.
type Git interface {
	RepoRoot(ctx context.Context, dir string) (string, error)
	CurrentBranch(ctx context.Context, repo string) (string, error)
	ResolveCommit(ctx context.Context, repo, ref string) (string, error)
	CheckBranchName(ctx context.Context, name string) error
	BranchExists(ctx context.Context, repo, branch string) (bool, error)
	AddWorktree(ctx context.Context, repo, path, branch, base string, create bool) error
	RemoveWorktree(ctx context.Context, repo, path string, force bool) error
	PruneWorktrees(ctx context.Context, repo string) error
	WorktreeBranches(ctx context.Context, repo string) (map[string]string, error)
	Changes(ctx context.Context, worktree string) ([]domain.FileChange, error)
	CommitsAhead(ctx context.Context, repo, base, branch string) (int, error)
	DiffStat(ctx context.Context, repo, base, branch string) (string, error)
	Diff(ctx context.Context, repo, base, branch string, limit int) (string, bool, error)
	WorktreeDiff(ctx context.Context, worktree string, limit int) (string, bool, error)
	DeleteMergedBranch(ctx context.Context, repo, branch string) error
	IsAncestor(ctx context.Context, repo, a, b string) (bool, error)
}

// Task history entries for worktrees.
const (
	TaskEventWorktreeCreated domain.TaskEventKind = "worktree_created"
	TaskEventWorktreeRemoved domain.TaskEventKind = "worktree_removed"
)

// WorktreePlan describes the worktree Londok would create for a task.
type WorktreePlan struct {
	Repo       string
	Path       string
	ProjectDir string
	Branch     string
	// ReuseBranch is set when the branch exists from an earlier worktree
	// and will be checked out instead of created.
	ReuseBranch bool
	BaseRef     string
	BaseCommit  string
}

// WorktreeReview summarizes a task's worktree for review. Londok never
// merges; MergeCommands are for the user to run.
type WorktreeReview struct {
	Worktree domain.Worktree
	// Missing is set when the worktree's directory no longer exists.
	Missing       bool
	Changes       []domain.FileChange
	CommitsAhead  int
	DiffStat      string
	MergeCommands []string
}

// DirtyWorktreeError is returned when removing a worktree with uncommitted
// or untracked changes without force.
type DirtyWorktreeError struct {
	Task    domain.TaskID
	Changes []domain.FileChange
}

func (e *DirtyWorktreeError) Error() string {
	return fmt.Sprintf("the worktree of %s has %d uncommitted or untracked changes; commit them, or remove with --force to discard them", e.Task, len(e.Changes))
}

func (s *TaskService) requireGit() error {
	if s.git == nil {
		return errors.New("Git support is not available here")
	}
	return nil
}

// ActiveWorktree returns a task's worktree if it has an active one.
func (s *TaskService) ActiveWorktree(ctx context.Context, id domain.TaskID) (domain.Worktree, bool, error) {
	w, err := s.store.Worktree(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return domain.Worktree{}, false, nil
	}
	if err != nil {
		return domain.Worktree{}, false, err
	}
	return w, w.State == domain.WorktreeActive, nil
}

// PlanWorktree works out where a task's worktree and branch would go,
// without changing anything. base defaults to the branch checked out in the
// project's repository.
func (s *TaskService) PlanWorktree(ctx context.Context, id domain.TaskID, base string) (WorktreePlan, error) {
	if err := s.requireGit(); err != nil {
		return WorktreePlan{}, err
	}
	t, err := s.store.Task(ctx, id)
	if err != nil {
		return WorktreePlan{}, err
	}
	if t.State.Closed() {
		return WorktreePlan{}, fmt.Errorf("%s is %s", t.ID, t.State)
	}
	if _, active, err := s.ActiveWorktree(ctx, id); err != nil {
		return WorktreePlan{}, err
	} else if active {
		return WorktreePlan{}, fmt.Errorf("%s already has a worktree", t.ID)
	}
	project, err := s.project(t.Project)
	if err != nil {
		return WorktreePlan{}, err
	}
	root, err := filepath.EvalSymlinks(project.RootPath)
	if err != nil {
		return WorktreePlan{}, fmt.Errorf("project %s: %w", project.Name, err)
	}
	repo, err := s.git.RepoRoot(ctx, root)
	if err != nil {
		return WorktreePlan{}, err
	}
	rel, err := filepath.Rel(repo, root)
	if err != nil || strings.HasPrefix(rel, "..") {
		return WorktreePlan{}, fmt.Errorf("project %s is not inside repository %s", project.Name, repo)
	}

	if base == "" {
		if base, err = s.git.CurrentBranch(ctx, repo); err != nil {
			return WorktreePlan{}, err
		}
		if base == "" {
			base = "HEAD" // detached: use the checked-out commit
		}
	}
	commit, err := s.git.ResolveCommit(ctx, repo, base)
	if err != nil {
		return WorktreePlan{}, fmt.Errorf("base %q: %w", base, err)
	}

	name := domain.WorktreeName(t.ID, t.Title)
	branch := domain.WorktreeBranch(t.ID, t.Title)
	if err := s.git.CheckBranchName(ctx, branch); err != nil {
		return WorktreePlan{}, fmt.Errorf("branch name %q: %w", branch, err)
	}
	path := filepath.Join(filepath.Dir(repo), filepath.Base(repo)+".worktrees", name)
	if _, err := os.Lstat(path); err == nil {
		return WorktreePlan{}, fmt.Errorf("%s already exists; move or remove it first", path)
	}
	reuse, err := s.git.BranchExists(ctx, repo, branch)
	if err != nil {
		return WorktreePlan{}, err
	}
	if reuse {
		checkedOut, err := s.git.WorktreeBranches(ctx, repo)
		if err != nil {
			return WorktreePlan{}, err
		}
		for p, b := range checkedOut {
			if b == branch {
				return WorktreePlan{}, fmt.Errorf("branch %s is already checked out at %s", branch, p)
			}
		}
	}
	return WorktreePlan{
		Repo: repo, Path: path, ProjectDir: filepath.Join(path, rel), Branch: branch,
		ReuseBranch: reuse, BaseRef: base, BaseCommit: commit,
	}, nil
}

// CreateWorktree creates the task's worktree as planned. If the task's
// branch exists from an earlier worktree, it is checked out again, so work
// on it continues.
func (s *TaskService) CreateWorktree(ctx context.Context, id domain.TaskID, base string) (domain.Worktree, error) {
	plan, err := s.PlanWorktree(ctx, id, base)
	if err != nil {
		return domain.Worktree{}, err
	}
	t, err := s.store.Task(ctx, id)
	if err != nil {
		return domain.Worktree{}, err
	}
	if err := os.MkdirAll(filepath.Dir(plan.Path), 0o755); err != nil {
		return domain.Worktree{}, fmt.Errorf("create worktree directory: %w", err)
	}
	if err := s.git.AddWorktree(ctx, plan.Repo, plan.Path, plan.Branch, plan.BaseCommit, !plan.ReuseBranch); err != nil {
		return domain.Worktree{}, err
	}
	w := domain.Worktree{
		TaskID: id, Project: t.Project, Repo: plan.Repo, Path: plan.Path, ProjectDir: plan.ProjectDir,
		Branch: plan.Branch, BaseRef: plan.BaseRef, BaseCommit: plan.BaseCommit,
		State: domain.WorktreeActive, CreatedAt: s.now(),
	}
	note := fmt.Sprintf("%s on %s from %s", w.Path, w.Branch, w.BaseRef)
	if plan.ReuseBranch {
		note = fmt.Sprintf("%s on existing branch %s", w.Path, w.Branch)
	}
	ev := domain.TaskEvent{TaskID: id, At: w.CreatedAt, Kind: TaskEventWorktreeCreated, Note: note}
	if err := s.store.SaveWorktree(ctx, w, ev); err != nil {
		return domain.Worktree{}, fmt.Errorf("worktree created at %s but not recorded: %w", w.Path, err)
	}
	return w, nil
}

// Review summarizes a task's worktree: uncommitted changes, commits ahead of
// the base, and the diff since the base. It changes nothing.
func (s *TaskService) Review(ctx context.Context, id domain.TaskID) (WorktreeReview, error) {
	if err := s.requireGit(); err != nil {
		return WorktreeReview{}, err
	}
	w, err := s.store.Worktree(ctx, id)
	if err != nil {
		return WorktreeReview{}, err
	}
	r := WorktreeReview{Worktree: w}
	if w.State == domain.WorktreeActive {
		if _, err := os.Stat(w.Path); os.IsNotExist(err) {
			r.Missing = true
		} else if r.Changes, err = s.git.Changes(ctx, w.Path); err != nil {
			return WorktreeReview{}, err
		}
	}
	if r.CommitsAhead, err = s.git.CommitsAhead(ctx, w.Repo, w.BaseCommit, w.Branch); err != nil {
		return WorktreeReview{}, err
	}
	if r.DiffStat, err = s.git.DiffStat(ctx, w.Repo, w.BaseCommit, w.Branch); err != nil {
		return WorktreeReview{}, err
	}
	if r.CommitsAhead > 0 {
		if w.BaseRef != "HEAD" && !strings.HasPrefix(w.BaseRef, "-") {
			r.MergeCommands = append(r.MergeCommands, fmt.Sprintf("git -C %s switch %s", shellWord(w.Repo), shellWord(w.BaseRef)))
		}
		r.MergeCommands = append(r.MergeCommands, fmt.Sprintf("git -C %s merge --no-ff %s", shellWord(w.Repo), shellWord(w.Branch)))
	}
	return r, nil
}

// maxDiff bounds the diff of a task shown at once.
const maxDiff = 512 << 10

// WorktreeDiff is a task's changes, for reading: what its branch committed
// since it left the base, and, while its worktree is there, what is not
// committed yet.
type WorktreeDiff struct {
	Worktree    domain.Worktree
	Committed   string
	Uncommitted string
	// Untracked are new files not added yet; diffs do not show them.
	Untracked []string
	// Missing is set when the worktree's directory no longer exists.
	Missing bool
	// Truncated is set when the diff was longer than shown.
	Truncated bool
}

// Diff returns a task's changes. It changes nothing.
func (s *TaskService) Diff(ctx context.Context, id domain.TaskID) (WorktreeDiff, error) {
	if err := s.requireGit(); err != nil {
		return WorktreeDiff{}, err
	}
	w, err := s.store.Worktree(ctx, id)
	if err != nil {
		return WorktreeDiff{}, err
	}
	d := WorktreeDiff{Worktree: w}
	var cut bool
	if d.Committed, cut, err = s.git.Diff(ctx, w.Repo, w.BaseCommit, w.Branch, maxDiff); err != nil {
		return WorktreeDiff{}, err
	}
	d.Truncated = cut
	if w.State != domain.WorktreeActive {
		return d, nil
	}
	if _, err := os.Stat(w.Path); os.IsNotExist(err) {
		d.Missing = true
		return d, nil
	}
	if d.Uncommitted, cut, err = s.git.WorktreeDiff(ctx, w.Path, max(maxDiff-len(d.Committed), 0)); err != nil {
		return WorktreeDiff{}, err
	}
	d.Truncated = d.Truncated || cut
	changes, err := s.git.Changes(ctx, w.Path)
	if err != nil {
		return WorktreeDiff{}, err
	}
	for _, c := range changes {
		if c.Code == "??" {
			d.Untracked = append(d.Untracked, c.Path)
		}
	}
	return d, nil
}

// shellWord quotes s for display in a copyable shell command.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// RemoveWorktree removes a task's worktree. Uncommitted or untracked changes
// make it fail with a *DirtyWorktreeError unless force is set, which discards
// them. The branch is kept; with deleteBranch it is deleted only if fully
// merged. A worktree whose directory was deleted by hand is cleaned out of
// Git's records.
func (s *TaskService) RemoveWorktree(ctx context.Context, id domain.TaskID, force, deleteBranch bool) (domain.Worktree, error) {
	if err := s.requireGit(); err != nil {
		return domain.Worktree{}, err
	}
	w, active, err := s.ActiveWorktree(ctx, id)
	if err != nil {
		return domain.Worktree{}, err
	}
	if !active {
		return domain.Worktree{}, fmt.Errorf("%s has no worktree", id)
	}
	note := w.Path
	if _, statErr := os.Stat(w.Path); os.IsNotExist(statErr) {
		if err := s.git.PruneWorktrees(ctx, w.Repo); err != nil {
			return domain.Worktree{}, err
		}
		note += " (directory was already gone)"
	} else {
		changes, err := s.git.Changes(ctx, w.Path)
		if err != nil {
			return domain.Worktree{}, err
		}
		if len(changes) > 0 && !force {
			return domain.Worktree{}, &DirtyWorktreeError{Task: id, Changes: changes}
		}
		if err := s.git.RemoveWorktree(ctx, w.Repo, w.Path, force && len(changes) > 0); err != nil {
			return domain.Worktree{}, err
		}
		if len(changes) > 0 {
			note += fmt.Sprintf(" (forced: %d uncommitted changes discarded)", len(changes))
		}
	}
	var branchErr error
	if deleteBranch {
		if branchErr = s.git.DeleteMergedBranch(ctx, w.Repo, w.Branch); branchErr == nil {
			note += "; branch " + w.Branch + " deleted"
		}
	}
	w.State, w.RemovedAt = domain.WorktreeRemoved, s.now()
	ev := domain.TaskEvent{TaskID: id, At: w.RemovedAt, Kind: TaskEventWorktreeRemoved, Note: note}
	if err := s.store.SaveWorktree(ctx, w, ev); err != nil {
		return domain.Worktree{}, err
	}
	if branchErr != nil {
		return w, fmt.Errorf("worktree removed, but branch %s was kept: %w", w.Branch, branchErr)
	}
	return w, nil
}

// runDir maps a configured working directory into a task's worktree, if the
// task has one; otherwise it returns "" (run where configured). Directories
// outside the project cannot be mapped.
func (s *TaskService) runDir(ctx context.Context, t domain.Task, configured string) (string, error) {
	if s.git == nil {
		return "", nil
	}
	w, active, err := s.ActiveWorktree(ctx, t.ID)
	if err != nil || !active {
		return "", err
	}
	project, err := s.project(t.Project)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(project.RootPath, configured)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("%s is outside project %s, so it cannot run in the worktree of %s", configured, project.Name, t.ID)
	}
	return filepath.Join(w.ProjectDir, rel), nil
}

func (s *TaskService) project(name string) (domain.Project, error) {
	for _, p := range s.projects.all() {
		if p.Name == name {
			return p, nil
		}
	}
	return domain.Project{}, fmt.Errorf("project %q: %w", name, ErrNotFound)
}
