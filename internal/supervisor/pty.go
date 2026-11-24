package supervisor

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
	"github.com/helloEmsah/devdock/internal/terminal"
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
)

// ptyState is the terminal side of an interactive run. Its fields are
// guarded by mu, except master, which is set once before any goroutine uses it.
type ptyState struct {
	master *os.File

	mu      sync.Mutex
	raw     []byte // recent raw output, at most rawOutputBytes
	modes   *terminal.ModeTracker
	session *ptySession
	ended   bool // the reader has stopped
}

// readPTY copies PTY output to the raw buffer, the mode tracker, the line
// log, and the attached session, until the PTY reports EOF or EIO (all
// processes holding the terminal have exited) or the master is closed.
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
			lines.Write(chunk)
			if sess != nil {
				sess.deliver(chunk)
			}
		}
		if err != nil {
			break
		}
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
	t.mu.Unlock()

	s.mu.Lock()
	p.status.Attached = true
	s.publishLocked(p)
	s.mu.Unlock()

	if size.Valid() {
		if alt && size.Rows > 1 {
			// Make a full-screen program redraw: without a terminal emulator
			// DevDock cannot repaint its screen itself.
			_ = setSize(t.master, domain.TerminalSize{Cols: size.Cols, Rows: size.Rows - 1})
			time.AfterFunc(redrawDelay, func() { _ = setSize(t.master, size) })
		} else {
			_ = setSize(t.master, size)
		}
	}
	return sess, nil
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
	return setSize(ss.p.term.master, size)
}

// Close detaches. The process keeps running.
func (ss *ptySession) Close() error {
	ss.closeOnce.Do(func() {
		close(ss.closed)
		t := ss.p.term
		t.mu.Lock()
		if t.session == ss {
			t.session = nil
		}
		t.mu.Unlock()
		ss.s.mu.Lock()
		ss.p.status.Attached = false
		ss.s.publishLocked(ss.p)
		ss.s.mu.Unlock()
	})
	return nil
}
