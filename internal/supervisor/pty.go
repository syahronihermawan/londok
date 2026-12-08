package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/x/vt"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/terminal"
)

const (
	// rawOutputBytes is how much raw PTY output is kept for replay.
	rawOutputBytes = 256 << 10
	// replayBytes is how much of it is replayed on attach to a program that
	// is not using the alternate screen.
	replayBytes = 16 << 10
	// redrawDelay separates the two resizes used to make a full-screen
	// program redraw after attach, so it sees two distinct SIGWINCHs.
	redrawDelay = 50 * time.Millisecond
	// scrollbackLines is how many lines that scrolled off an interactive
	// run's screen are kept, for scrolling back in the TUI. The emulator
	// keeps every cell with its style: about 7 KB per line of typical
	// output, 25 KB for a full 200-column line (measured), so 500 lines cost
	// about 4-13 MB per run that uses the main screen.
	scrollbackLines = 500
	// inputTimeout bounds WriteTerminal when the program does not read.
	inputTimeout = 200 * time.Millisecond
)

// ptyEnv describes the terminal interactive programs run in: Londok's
// emulator (x/vt), whatever terminal the daemon was started from. tmux does
// the same for its panes.
var ptyEnv = map[string]string{"TERM": "xterm-256color", "COLORTERM": "truecolor"}

// ptyState is the terminal side of an interactive run. Its fields are
// guarded by mu, except master, which is set once before any goroutine uses
// it, screen, which is guarded by screenMu, and attached. mu is never held
// while holding screenMu: the emulator's writes can wait for answer.
type ptyState struct {
	master *os.File
	// screen emulates the terminal, so the screen and its scrollback can be
	// shown without a client attached. Its replies are read by answer
	// without screenMu, which the emulator allows.
	screenMu sync.Mutex
	screen   *vt.Emulator
	attached atomic.Bool
	// input serializes WriteTerminal, which sets a write deadline.
	input sync.Mutex

	mu      sync.Mutex
	raw     []byte // recent raw output, at most rawOutputBytes
	modes   *terminal.ModeTracker
	session *ptySession
	ended   bool                // the reader has stopped
	size    domain.TerminalSize // the size last set
}

func newPTYState(size domain.TerminalSize) *ptyState {
	if !size.Valid() {
		size = domain.DefaultTerminalSize
	}
	screen := vt.NewEmulator(size.Cols, size.Rows)
	screen.SetScrollbackSize(scrollbackLines)
	return &ptyState{screen: screen, modes: terminal.NewModeTracker(), size: size}
}

// answer sends the emulator's replies to the program's terminal queries
// (cursor position, modes) while no client is attached; an attached
// client's terminal answers instead. Replies must always be read, since the
// emulator waits until they are. It returns once readPTY closes the pipe.
func (t *ptyState) answer() {
	buf := make([]byte, 1024)
	for {
		n, err := t.screen.Read(buf)
		if n > 0 && !t.attached.Load() {
			_, _ = t.master.Write(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

// resize changes the terminal size seen by the program and the emulator.
func (t *ptyState) resize(size domain.TerminalSize) error {
	if err := setSize(t.master, size); err != nil {
		return err
	}
	t.screenMu.Lock()
	t.screen.Resize(size.Cols, size.Rows)
	t.screenMu.Unlock()
	t.mu.Lock()
	t.size = size
	t.mu.Unlock()
	return nil
}

// readPTY copies PTY output to the raw buffer, the mode tracker, the screen,
// the line log, and the attached session, until the PTY reports EOF or EIO
// (all processes holding the terminal have exited) or the master is closed.
func (s *Supervisor) readPTY(p *proc, lines *lineWriter, done chan<- struct{}) {
	defer close(done)
	t := p.term
	buf := make([]byte, 32<<10)
	for {
		n, err := t.master.Read(buf)
		if n > 0 {
			chunk := slices.Clone(buf[:n])
			t.mu.Lock()
			t.raw = appendBounded(t.raw, chunk, rawOutputBytes)
			t.modes.Feed(chunk)
			sess := t.session
			t.mu.Unlock()
			t.screenMu.Lock()
			_, _ = t.screen.Write(chunk)
			t.screenMu.Unlock()
			lines.Write(chunk)
			if sess != nil {
				sess.deliver(chunk)
			}
		}
		if err != nil {
			break
		}
	}
	// Ends answer. The emulator itself stays readable for Screen. Closing
	// the pipe rather than the emulator keeps answer's Read race-free.
	if c, ok := t.screen.InputPipe().(io.Closer); ok {
		_ = c.Close()
	}
	lines.Flush()
	t.mu.Lock()
	t.ended = true
	sess := t.session
	t.mu.Unlock()
	if sess != nil {
		sess.endOutput()
	}
}

// appendBounded appends p to buf, keeping only the last limit bytes.
func appendBounded(buf, p []byte, limit int) []byte {
	buf = append(buf, p...)
	if len(buf) > 2*limit {
		buf = append(buf[:0:0], buf[len(buf)-limit:]...)
	}
	return buf
}

// replay returns the tail of raw output to show on attach, starting at a
// line boundary so it does not begin inside an escape sequence.
func replay(raw []byte) []byte {
	if len(raw) > replayBytes {
		raw = raw[len(raw)-replayBytes:]
		if i := bytes.IndexByte(raw, '\n'); i >= 0 {
			raw = raw[i+1:]
		}
	}
	return slices.Clone(raw)
}

// Attach connects to a running interactive process.
func (s *Supervisor) Attach(ctx context.Context, id domain.ProcessID, size domain.TerminalSize) (app.TerminalSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	p, ok := s.procs[id]
	switch {
	case !ok:
		s.mu.Unlock()
		return nil, fmt.Errorf("attach %s: %w", id, app.ErrNotFound)
	case p.term == nil:
		s.mu.Unlock()
		return nil, fmt.Errorf("attach %s: %w", id, app.ErrNotInteractive)
	case p.status.State != domain.StateRunning:
		s.mu.Unlock()
		return nil, fmt.Errorf("attach %s: %w", id, app.ErrNotRunning)
	}
	s.mu.Unlock()

	t := p.term
	t.mu.Lock()
	switch {
	case t.ended:
		t.mu.Unlock()
		return nil, fmt.Errorf("attach %s: %w", id, app.ErrNotRunning)
	case t.session != nil:
		t.mu.Unlock()
		return nil, fmt.Errorf("attach %s: %w", id, app.ErrAlreadyAttached)
	}
	// Taking the snapshot and registering the session under one lock means
	// every chunk of output is either in the snapshot or delivered later.
	alt := t.modes.AltScreen()
	initial := t.modes.RestoreSequence()
	if !alt {
		initial = append(initial, replay(t.raw)...)
	}
	sess := &ptySession{s: s, p: p, initial: initial, out: make(chan []byte, 64), closed: make(chan struct{})}
	t.session = sess
	t.attached.Store(true)
	t.mu.Unlock()

	s.mu.Lock()
	p.status.Attached = true
	s.publishLocked(p)
	s.mu.Unlock()

	if size.Valid() {
		if alt && size.Rows > 1 {
			// Make a full-screen program redraw: without a terminal emulator
			// Londok cannot repaint its screen itself.
			_ = t.resize(domain.TerminalSize{Cols: size.Cols, Rows: size.Rows - 1})
			time.AfterFunc(redrawDelay, func() { _ = t.resize(size) })
		} else {
			_ = t.resize(size)
		}
	}
	return sess, nil
}

// term returns the terminal of an interactive run.
func (s *Supervisor) term(op string, id domain.ProcessID) (*ptyState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.procs[id]
	switch {
	case !ok:
		return nil, fmt.Errorf("%s %s: %w", op, id, app.ErrNotFound)
	case p.term == nil:
		return nil, fmt.Errorf("%s %s: %w", op, id, app.ErrNotInteractive)
	}
	return p.term, nil
}

// Screen returns what an interactive run's terminal shows, scrolled back
// scroll lines into its scrollback (clamped to what there is).
func (s *Supervisor) Screen(id domain.ProcessID, scroll int) (app.TerminalScreen, error) {
	t, err := s.term("screen", id)
	if err != nil {
		return app.TerminalScreen{}, err
	}
	t.screenMu.Lock()
	scr := t.snapshot(scroll)
	t.screenMu.Unlock()
	t.mu.Lock()
	scr.Input = app.TerminalInputModes{CursorKeys: t.modes.CursorKeys(), BracketedPaste: t.modes.BracketedPaste(), KittyFlags: t.modes.KittyFlags(),
		Mouse: t.modes.MouseTracking(), MouseSGR: t.modes.MouseSGR(), MouseDrag: t.modes.MouseDrag()}
	t.mu.Unlock()
	return scr, nil
}

// snapshot reads the screen, scrolled back into the scrollback. The
// alternate screen has no scrollback. The caller holds screenMu.
func (t *ptyState) snapshot(scroll int) app.TerminalScreen {
	e := t.screen
	rows := strings.Split(e.Render(), "\n")
	scr := app.TerminalScreen{CursorVisible: !e.CursorHidden(), AltScreen: e.IsAltScreen()}
	if !scr.AltScreen {
		scr.ScrollbackLen = e.ScrollbackLen()
	}
	scr.Scroll = max(0, min(scroll, scr.ScrollbackLen))
	pos := e.CursorPosition()
	scr.CursorX, scr.CursorY = pos.X, pos.Y+scr.Scroll
	if scr.Scroll == 0 {
		scr.Rows = rows
		return scr
	}
	// Row r shows screen row r-Scroll, or a scrollback line above the screen.
	sb := e.Scrollback()
	scr.Rows = make([]string, len(rows))
	for r := range scr.Rows {
		if i := r - scr.Scroll; i >= 0 {
			scr.Rows[r] = rows[i]
		} else {
			scr.Rows[r] = sb.Line(scr.ScrollbackLen + i).Render()
		}
	}
	return scr
}

// WriteTerminal sends input to an interactive run that no client is
// attached to. A program that does not read its input (stopped, or busy)
// fills the terminal's input buffer; the write then fails after
// inputTimeout instead of blocking the caller.
func (s *Supervisor) WriteTerminal(id domain.ProcessID, p []byte) error {
	t, err := s.term("write", id)
	if err != nil {
		return err
	}
	t.mu.Lock()
	ended, attached := t.ended, t.session != nil
	t.mu.Unlock()
	switch {
	case ended:
		return fmt.Errorf("write %s: %w", id, app.ErrNotRunning)
	case attached:
		return fmt.Errorf("write %s: %w", id, app.ErrAlreadyAttached)
	}
	t.input.Lock()
	defer t.input.Unlock()
	_ = t.master.SetWriteDeadline(time.Now().Add(inputTimeout))
	_, err = t.master.Write(p)
	_ = t.master.SetWriteDeadline(time.Time{})
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		return fmt.Errorf("write %s: the program is not reading its input", id)
	case err != nil:
		return fmt.Errorf("write %s: %w", id, err)
	}
	return nil
}

// ResizeTerminal changes the terminal size of an interactive run that no
// client is attached to.
func (s *Supervisor) ResizeTerminal(id domain.ProcessID, size domain.TerminalSize) error {
	if !size.Valid() {
		return fmt.Errorf("resize %s: invalid terminal size %dx%d", id, size.Cols, size.Rows)
	}
	t, err := s.term("resize", id)
	if err != nil {
		return err
	}
	t.mu.Lock()
	ended, attached, same := t.ended, t.session != nil, t.size == size
	t.mu.Unlock()
	switch {
	case ended:
		return fmt.Errorf("resize %s: %w", id, app.ErrNotRunning)
	case attached:
		return fmt.Errorf("resize %s: %w", id, app.ErrAlreadyAttached)
	case same:
		return nil
	}
	if err := t.resize(size); err != nil {
		return fmt.Errorf("resize %s: %w", id, err)
	}
	return nil
}

// ptySession implements app.TerminalSession.
type ptySession struct {
	s       *Supervisor
	p       *proc
	initial []byte
	// out is closed by the reader goroutine when output ends; it is the only
	// sender, so it never sends on a closed channel.
	out       chan []byte
	closed    chan struct{}
	closeOnce sync.Once
}

func (ss *ptySession) Initial() []byte       { return ss.initial }
func (ss *ptySession) Output() <-chan []byte { return ss.out }

// deliver blocks until the client takes the chunk or detaches.
func (ss *ptySession) deliver(chunk []byte) {
	select {
	case ss.out <- chunk:
	case <-ss.closed:
	}
}

func (ss *ptySession) endOutput() { close(ss.out) }

func (ss *ptySession) Write(b []byte) (int, error) {
	select {
	case <-ss.closed:
		return 0, app.ErrDetached
	default:
	}
	return ss.p.term.master.Write(b)
}

func (ss *ptySession) Resize(size domain.TerminalSize) error {
	select {
	case <-ss.closed:
		return app.ErrDetached
	default:
	}
	if !size.Valid() {
		return fmt.Errorf("invalid terminal size %dx%d", size.Cols, size.Rows)
	}
	return ss.p.term.resize(size)
}

// Close detaches. The process keeps running.
func (ss *ptySession) Close() error {
	ss.closeOnce.Do(func() {
		close(ss.closed)
		t := ss.p.term
		t.mu.Lock()
		if t.session == ss {
			t.session = nil
			t.attached.Store(false)
		}
		t.mu.Unlock()
		ss.s.mu.Lock()
		ss.p.status.Attached = false
		ss.s.publishLocked(ss.p)
		ss.s.mu.Unlock()
	})
	return nil
}
