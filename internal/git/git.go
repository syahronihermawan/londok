// Package git runs the Git command line for Londok's worktree features.
//
// Every command runs as "git -C <dir> <args...>" from an argument list, never
// through a shell. Commands that only read use GIT_OPTIONAL_LOCKS=0 so they do
// not contend with Git commands the user runs at the same time. The package
// never commits, merges, pushes, resets, or cleans.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/syahronihermawan/londok/internal/domain"
)

// Git runs the git executable.
type Git struct {
	// Executable defaults to "git", looked up in PATH.
	Executable string
}

// Error is a failed git command, with its trimmed standard error.
type Error struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *Error) Error() string {
	msg := e.Stderr
	if msg == "" {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("git %s: %s", strings.Join(e.Args, " "), msg)
}

func (e *Error) Unwrap() error { return e.Err }

func (g Git) run(ctx context.Context, dir string, args ...string) (string, error) {
	exe := g.Executable
	if exe == "" {
		exe = "git"
	}
	cmd := exec.CommandContext(ctx, exe, append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), &Error{Args: args, Stderr: strings.TrimSpace(stderr.String()), Err: err}
	}
	return stdout.String(), nil
}

func (g Git) line(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := g.run(ctx, dir, args...)
	return strings.TrimSpace(out), err
}

// Version returns git's version string.
func (g Git) Version(ctx context.Context) (string, error) {
	return g.line(ctx, ".", "--version")
}

// RepoRoot returns the top-level directory of the repository containing dir.
func (g Git) RepoRoot(ctx context.Context, dir string) (string, error) {
	root, err := g.line(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not inside a Git repository: %w", dir, err)
	}
	return root, nil
}

// CurrentBranch returns the branch checked out in repo, or "" when HEAD is
// detached.
func (g Git) CurrentBranch(ctx context.Context, repo string) (string, error) {
	out, err := g.line(ctx, repo, "symbolic-ref", "--quiet", "--short", "HEAD")
	var gerr *Error
	if errors.As(err, &gerr) && out == "" && gerr.Stderr == "" {
		return "", nil // detached
	}
	return out, err
}

// ResolveCommit returns the commit ID ref refers to.
func (g Git) ResolveCommit(ctx context.Context, repo, ref string) (string, error) {
	return g.line(ctx, repo, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
}

// CheckBranchName reports whether name is a valid branch name.
func (g Git) CheckBranchName(ctx context.Context, name string) error {
	_, err := g.line(ctx, ".", "check-ref-format", "--branch", name)
	return err
}

// BranchExists reports whether a local branch exists.
func (g Git) BranchExists(ctx context.Context, repo, branch string) (bool, error) {
	_, err := g.run(ctx, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	var gerr *Error
	if errors.As(err, &gerr) {
		var exit *exec.ExitError
		if errors.As(gerr.Err, &exit) && exit.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
	return err == nil, err
}

// AddWorktree creates a worktree at path. With create, it creates branch from
// base; otherwise it checks out the existing branch.
func (g Git) AddWorktree(ctx context.Context, repo, path, branch, base string, create bool) error {
	args := []string{"worktree", "add"}
	if create {
		args = append(args, "-b", branch, path, base)
	} else {
		args = append(args, path, branch)
	}
	_, err := g.run(ctx, repo, args...)
	return err
}

// RemoveWorktree removes the worktree at path. Without force, git refuses if
// it has uncommitted or untracked changes.
func (g Git) RemoveWorktree(ctx context.Context, repo, path string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	_, err := g.run(ctx, repo, append(args, path)...)
	return err
}

// PruneWorktrees removes Git's records of worktrees whose directories no
// longer exist. It never touches existing directories.
func (g Git) PruneWorktrees(ctx context.Context, repo string) error {
	_, err := g.run(ctx, repo, "worktree", "prune")
	return err
}

// WorktreeBranches maps each worktree path of repo to its checked-out branch.
func (g Git) WorktreeBranches(ctx context.Context, repo string) (map[string]string, error) {
	out, err := g.run(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	branches := map[string]string{}
	var path string
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "branch refs/heads/"):
			branches[path] = strings.TrimPrefix(line, "branch refs/heads/")
		}
	}
	return branches, nil
}

// Changes lists a worktree's uncommitted and untracked changes.
func (g Git) Changes(ctx context.Context, worktree string) ([]domain.FileChange, error) {
	out, err := g.run(ctx, worktree, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var changes []domain.FileChange
	entries := strings.Split(out, "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		c := domain.FileChange{Code: e[:2], Path: e[3:]}
		if c.Code[0] == 'R' || c.Code[0] == 'C' {
			i++ // the next entry is the original path
		}
		changes = append(changes, c)
	}
	return changes, nil
}

// CommitsAhead counts the commits on branch that are not on base.
func (g Git) CommitsAhead(ctx context.Context, repo, base, branch string) (int, error) {
	out, err := g.line(ctx, repo, "rev-list", "--count", base+".."+branch)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}

// DiffStat summarizes the committed changes on branch since it left base.
func (g Git) DiffStat(ctx context.Context, repo, base, branch string) (string, error) {
	return g.line(ctx, repo, "diff", "--stat", base+"..."+branch)
}

// diffFlags keep a diff plain and make sure showing one runs nothing
// configured in the repository, such as an external diff or a textconv
// filter.
var diffFlags = []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--patch"}

// Diff returns the patch of the committed changes on branch since it left
// base, at most limit bytes; truncated reports that there was more.
func (g Git) Diff(ctx context.Context, repo, base, branch string, limit int) (patch string, truncated bool, err error) {
	return g.limited(ctx, repo, limit, append(slices.Clone(diffFlags), base+"..."+branch, "--")...)
}

// WorktreeDiff returns the patch of a worktree's uncommitted changes to
// tracked files, staged or not, at most limit bytes.
func (g Git) WorktreeDiff(ctx context.Context, worktree string, limit int) (patch string, truncated bool, err error) {
	return g.limited(ctx, worktree, limit, append(slices.Clone(diffFlags), "HEAD", "--")...)
}

// limited runs git keeping at most limit bytes of its output.
func (g Git) limited(ctx context.Context, dir string, limit int, args ...string) (string, bool, error) {
	exe := g.Executable
	if exe == "" {
		exe = "git"
	}
	cmd := exec.CommandContext(ctx, exe, append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0", "GIT_PAGER=cat")
	out := &capped{limit: limit}
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = out, &stderr
	if err := cmd.Run(); err != nil {
		return "", false, &Error{Args: args, Stderr: strings.TrimSpace(stderr.String()), Err: err}
	}
	return out.buf.String(), out.truncated, nil
}

// capped keeps the first limit bytes written to it and discards the rest,
// so a large diff costs no more memory than its limit.
type capped struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.limit - c.buf.Len(); room < len(p) {
		c.buf.Write(p[:max(room, 0)])
		c.truncated = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

// DeleteMergedBranch deletes a branch only if it is fully merged; git refuses
// otherwise.
func (g Git) DeleteMergedBranch(ctx context.Context, repo, branch string) error {
	_, err := g.run(ctx, repo, "branch", "-d", branch)
	return err
}

// IsAncestor reports whether commit a is contained in b, for example
// whether a branch has been merged into another.
func (g Git) IsAncestor(ctx context.Context, repo, a, b string) (bool, error) {
	_, err := g.run(ctx, repo, "merge-base", "--is-ancestor", "--end-of-options", a, b)
	var gerr *Error
	if errors.As(err, &gerr) {
		var exit *exec.ExitError
		if errors.As(gerr.Err, &exit) && exit.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
