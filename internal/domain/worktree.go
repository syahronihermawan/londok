package domain

import (
	"fmt"
	"strings"
	"time"
)

// WorktreeState is the state of a task's Git worktree.
type WorktreeState string

const (
	// WorktreeActive: the worktree exists.
	WorktreeActive WorktreeState = "active"
	// WorktreeRemoved: DevDock removed the worktree. Its branch is kept.
	WorktreeRemoved WorktreeState = "removed"
)

// Worktree is an isolated Git working directory for a task, on its own
// branch. DevDock creates and removes worktrees but never commits, merges,
// or pushes.
type Worktree struct {
	TaskID  TaskID
	Project string
	// Repo is the root of the repository the worktree belongs to.
	Repo string
	// Path is the worktree's root directory.
	Path string
	// ProjectDir is where the project's root is inside the worktree: Path
	// itself, or a subdirectory when the project is part of a larger
	// repository.
	ProjectDir string
	Branch     string
	// BaseRef is what the branch was created from, as the user named it
	// (usually the branch checked out at the time); BaseCommit is the
	// commit it resolved to.
	BaseRef    string
	BaseCommit string
	State      WorktreeState
	CreatedAt  time.Time
	RemovedAt  time.Time
}

// FileChange is one entry of a worktree's uncommitted changes, with Git's
// two-letter status code (for example " M" or "??").
type FileChange struct {
	Code string
	Path string
}

// maxSlug bounds the title part of worktree branch and directory names.
const maxSlug = 40

// Slug turns a title into a short, lowercase ASCII name made of letters,
// digits, and single dashes.
func Slug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= maxSlug {
			break
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > maxSlug {
		s = strings.TrimRight(s[:maxSlug], "-")
	}
	if s == "" {
		s = "task"
	}
	return s
}

// WorktreeName is the directory and branch suffix for a task: "T12-add-login".
func WorktreeName(id TaskID, title string) string {
	return fmt.Sprintf("%s-%s", id, Slug(title))
}

// WorktreeBranch is the branch DevDock creates for a task's worktree.
func WorktreeBranch(id TaskID, title string) string {
	return "devdock/" + WorktreeName(id, title)
}
