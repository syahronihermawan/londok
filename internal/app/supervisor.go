// Package app implements Londok's use cases. The CLI and TUI call into this
// package; it depends on the domain and on ports it defines, never on OS
// process, PTY, or storage implementations directly.
package app

import (
	"context"
	"errors"

	"github.com/syahronihermawan/londok/internal/domain"
)

// Errors returned by Supervisor implementations, matched with errors.Is.
var (
	ErrNotFound        = errors.New("not found")
	ErrAlreadyRunning  = errors.New("already running")
	ErrClosed          = errors.New("supervisor is shut down")
	ErrNotRunning      = errors.New("not running")
	ErrNotInteractive  = errors.New("not an interactive process")
	ErrAlreadyAttached = errors.New("already attached")
	ErrDetached        = errors.New("session detached")
)

// LaunchSpec is everything a supervisor needs to start one process. Paths are
// absolute and the executable is already resolved.
type LaunchSpec struct {
	Project    string
	Workspace  string
	Process    string
	Mode       domain.Mode
	Executable string
	Args       []string
	Dir        string
	// Env holds overrides applied on top of Londok's environment.
	Env map[string]string
	// TerminalSize is the initial PTY size for interactive processes.
	// Invalid sizes select domain.DefaultTerminalSize.
	TerminalSize domain.TerminalSize
}

// StopOptions controls how a process is stopped.
type StopOptions struct {
	// Force kills the process group immediately instead of asking it to
	// terminate first.
	Force bool
}

// Subscription delivers supervisor events until it is closed or the
// supervisor shuts down, after which Events is closed.
type Subscription interface {
	Events() <-chan domain.ProcessEvent
	Close()
}

// TerminalSession is an attachment to an interactive process's terminal.
// Closing it detaches; the process keeps running.
type TerminalSession interface {
	// Initial returns bytes to write to the user's terminal first: sequences
	// restoring the program's terminal modes, and recent output when the
	// program is not using the alternate screen.
	Initial() []byte
	// Output delivers program output. It is closed when the program's output
	// ends. While attached, a slow reader slows the program down, as a real
	// terminal would.
	Output() <-chan []byte
	// Write sends input to the program.
	Write(p []byte) (int, error)
	// Resize changes the terminal size seen by the program.
	Resize(size domain.TerminalSize) error
	// Close detaches. It is idempotent.
	Close() error
}

// TerminalScreen is what an interactive process's terminal shows, and how
// it expects input.
type TerminalScreen struct {
	// Rows holds one string per row, with colors and text attributes (SGR
	// sequences) kept.
	Rows []string
	// CursorX and CursorY are the cursor's cell, from the top left.
	CursorX, CursorY int
	CursorVisible    bool
	Input            TerminalInputModes
	// AltScreen is set while the program uses the alternate screen, which
	// has no scrollback. ScrollbackLen is how many lines can be scrolled
	// back; Scroll is how far Rows are, after clamping.
	AltScreen             bool
	ScrollbackLen, Scroll int
}

// TerminalInputModes are the modes a program set that change how keys
// typed into it are encoded.
type TerminalInputModes struct {
	// CursorKeys is application cursor keys mode.
	CursorKeys     bool
	BracketedPaste bool
	// KittyFlags are the kitty keyboard protocol flags in effect.
	KittyFlags int
	// Mouse is set when the program asked for mouse events; MouseSGR when
	// in the SGR encoding; MouseDrag when it also wants motion while a
	// button is held.
	Mouse, MouseSGR, MouseDrag bool
}

// Supervisor owns OS processes. Everything crossing this boundary is plain
// data addressed by ProcessID; OS handles never leave the implementation, so
// it can later move behind a socket.
type Supervisor interface {
	// Start launches a process. Only one run of a definition may be active.
	Start(ctx context.Context, spec LaunchSpec) (domain.ProcessID, error)
	// Stop asks a process to stop and waits until it has, escalating to a
	// kill after a grace period. Stopping a finished process is not an error.
	Stop(ctx context.Context, id domain.ProcessID, opts StopOptions) error
	Status(id domain.ProcessID) (domain.ProcessStatus, error)
	// List returns all known runs in start order.
	List() []domain.ProcessStatus
	// Logs returns up to maxLines of the most recent output of a run.
	Logs(id domain.ProcessID, maxLines int) ([]domain.LogLine, error)
	// Attach connects to a running interactive process. Only one session may
	// be attached to a process at a time.
	Attach(ctx context.Context, id domain.ProcessID, size domain.TerminalSize) (TerminalSession, error)
	// Screen returns what an interactive process's terminal shows, scrolled
	// back scroll lines into its scrollback.
	Screen(id domain.ProcessID, scroll int) (TerminalScreen, error)
	// WriteTerminal sends input to an interactive process, as if typed. It
	// fails rather than waits when the program does not read its input, and
	// returns ErrAlreadyAttached while a session is attached.
	WriteTerminal(id domain.ProcessID, p []byte) error
	// ResizeTerminal changes the terminal size of an interactive process.
	// While a session is attached, the session decides the size and this
	// returns ErrAlreadyAttached.
	ResizeTerminal(id domain.ProcessID, size domain.TerminalSize) error
	// Subscribe delivers events published after the call. buffer bounds the
	// queue; a subscriber that falls behind receives an EventLagged.
	Subscribe(buffer int) Subscription
	// Shutdown stops every running process and releases resources. Start
	// fails afterwards.
	Shutdown(ctx context.Context) error
}
