package terminal

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/muesli/cancelreader"

	"github.com/syahronihermawan/londok/internal/domain"
)

const (
	// DoubleTapWindow is how long Attach waits after the detach key for a
	// second press, which sends the key to the program instead of detaching.
	// The TUI's typing mode uses the same window.
	DoubleTapWindow = 300 * time.Millisecond
	// flushDelay is how long an incomplete escape sequence in the input is
	// held before being sent on as typed.
	flushDelay = 50 * time.Millisecond
)

// Session is the part of an attached terminal session Attach uses.
type Session interface {
	Initial() []byte
	Output() <-chan []byte
	Write(p []byte) (int, error)
	Resize(size domain.TerminalSize) error
	Close() error
}

// Result says why Attach returned.
type Result int

const (
	// Detached: the user pressed the detach key; the program keeps running.
	Detached Result = iota
	// Exited: the program's output ended, normally because it exited.
	Exited
)

// Attach connects the user's terminal to sess until the user detaches or the
// program's output ends. If in is a terminal it is put in raw mode, and
// window-size changes are forwarded, for the duration of the call. Terminal
// modes the program enabled are reset before returning, and sess is closed.
//
// Reads from in are cancelled before Attach returns, so no keystroke meant
// for the caller is consumed afterwards.
func Attach(ctx context.Context, in *os.File, out io.Writer, sess Session) (Result, error) {
	cfg := attachConfig{in: in, out: out, sess: sess, doubleTap: DoubleTapWindow, flushDelay: flushDelay}
	if term.IsTerminal(in.Fd()) {
		state, err := term.MakeRaw(in.Fd())
		if err != nil {
			sess.Close()
			return Detached, err
		}
		defer term.Restore(in.Fd(), state)
		resize, stop := notifyResize()
		defer stop()
		cfg.resize = resize
		cfg.size = func() (domain.TerminalSize, bool) {
			w, h, err := term.GetSize(in.Fd())
			return domain.TerminalSize{Cols: w, Rows: h}, err == nil
		}
	}
	return attach(ctx, cfg)
}

type attachConfig struct {
	in         *os.File
	out        io.Writer
	sess       Session
	doubleTap  time.Duration
	flushDelay time.Duration
	resize     <-chan os.Signal
	size       func() (domain.TerminalSize, bool)
}

func attach(ctx context.Context, cfg attachConfig) (result Result, err error) {
	sess, out := cfg.sess, cfg.out
	tracker := NewModeTracker()
	defer func() {
		_, _ = out.Write(tracker.ResetSequence())
		sess.Close()
	}()

	initial := sess.Initial()
	tracker.Feed(initial)
	if _, err := out.Write(initial); err != nil {
		return Detached, err
	}

	reader, err := cancelreader.NewReader(cfg.in)
	if err != nil {
		return Detached, err
	}
	input := make(chan []byte)
	inputDone := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(inputDone)
		buf := make([]byte, 4096)
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				select {
				case input <- append([]byte(nil), buf[:n]...):
				case <-stop:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	defer func() {
		close(stop)
		reader.Cancel()
		<-inputDone
		reader.Close()
	}()

	var scanner DetachScanner
	var armed, flush <-chan time.Time
	for {
		select {
		case chunk, ok := <-sess.Output():
			if !ok {
				return Exited, nil
			}
			tracker.Feed(chunk)
			if _, err := out.Write(chunk); err != nil {
				return Detached, err
			}

		case data := <-input:
			for _, ev := range scanner.Scan(data) {
				switch {
				case ev.Detach && armed != nil:
					// Second press: the program gets the key.
					armed = nil
					_, _ = sess.Write([]byte{DetachByte})
				case ev.Detach:
					armed = time.After(cfg.doubleTap)
				case armed != nil:
					// Another key after a single press: detach now.
					return Detached, nil
				default:
					_, _ = sess.Write(ev.Data)
				}
			}
			if len(scanner.pending) > 0 {
				flush = time.After(cfg.flushDelay)
			}

		case <-flush:
			flush = nil
			if p := scanner.Flush(); len(p) > 0 && armed == nil {
				_, _ = sess.Write(p)
			}

		case <-armed:
			return Detached, nil

		case <-cfg.resize:
			if size, ok := cfg.size(); ok && size.Valid() {
				_ = sess.Resize(size)
			}

		case <-inputDone:
			// The input was closed; nothing more can be typed.
			return Detached, errors.New("terminal input closed")

		case <-ctx.Done():
			return Detached, ctx.Err()
		}
	}
}
