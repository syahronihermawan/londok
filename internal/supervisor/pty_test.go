package supervisor

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

func interactiveSpec(t *testing.T, name, mode string, size domain.TerminalSize, args ...string) app.LaunchSpec {
	spec := helperSpec(t, name, mode, args...)
	spec.Mode = domain.ModeInteractive
	spec.TerminalSize = size
	return spec
}

// collector accumulates a session's output.
type collector struct {
	sess app.TerminalSession
	buf  strings.Builder
}

// waitFor reads output until it contains text, failing after a deadline.
func (c *collector) waitFor(t *testing.T, text string) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for !strings.Contains(c.buf.String(), text) {
		select {
		case chunk, ok := <-c.sess.Output():
			if !ok {
				t.Fatalf("output ended before %q; got %q", text, c.buf.String())
			}
			c.buf.Write(chunk)
		case <-timeout:
			t.Fatalf("timed out waiting for %q; got %q", text, c.buf.String())
		}
	}
}

// waitClosed reads until the output channel is closed.
func (c *collector) waitClosed(t *testing.T) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case chunk, ok := <-c.sess.Output():
			if !ok {
				return
			}
			c.buf.Write(chunk)
		case <-timeout:
			t.Fatalf("output not closed; got %q", c.buf.String())
		}
	}
}

func mustAttach(t *testing.T, s *Supervisor, id domain.ProcessID, size domain.TerminalSize) *collector {
	t.Helper()
	sess, err := s.Attach(context.Background(), id, size)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	return &collector{sess: sess}
}

func TestInteractiveProcessHasTerminal(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "tty", domain.TerminalSize{Cols: 100, Rows: 30}))
	waitOutput(t, s, id, "tty=true size=100x30")
	st, _ := s.Status(id)
	if st.Mode != domain.ModeInteractive || st.State != domain.StateRunning || st.LogPath == "" {
		t.Errorf("status = %+v", st)
	}
}

func TestInteractiveDefaultSize(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "tty", domain.TerminalSize{}))
	waitOutput(t, s, id, "tty=true size=80x24")
}

// waitScreen waits until the screen satisfies ok.
func waitScreen(t *testing.T, s *Supervisor, id domain.ProcessID, what string, ok func([]string) bool) []string {
	t.Helper()
	var rows []string
	waitFor(t, what, 10*time.Second, func() bool {
		scr, err := s.Screen(id, 0)
		rows = scr.Rows
		return err == nil && ok(rows)
	})
	return rows
}

func screenHas(row int, text string) func([]string) bool {
	return func(rows []string) bool { return row < len(rows) && strings.Contains(ansi.Strip(rows[row]), text) }
}

// The screen shows what the program drew, including text written without
// newlines, and the emulator answers the program's queries while no client
// is attached.
func TestScreen(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "screen", domain.TerminalSize{Cols: 40, Rows: 10}))
	rows := waitScreen(t, s, id, "the cursor position reply", screenHas(0, "reply=3;10"))
	if len(rows) != 10 || ansi.StringWidth(rows[0]) != 40 {
		t.Errorf("screen is %d rows, the first %d wide; want 10 rows of 40", len(rows), ansi.StringWidth(rows[0]))
	}
	if got := ansi.Strip(rows[2]); !strings.HasPrefix(got, "    drawn") {
		t.Errorf("row 3 = %q", got)
	}
	scr, _ := s.Screen(id, 0)
	if scr.CursorX != 0 || scr.CursorY != 4 || !scr.CursorVisible {
		t.Errorf("cursor at %d,%d visible=%v; want 0,4 visible", scr.CursorX, scr.CursorY, scr.CursorVisible)
	}
	if want := (app.TerminalInputModes{CursorKeys: true, BracketedPaste: true, KittyFlags: 1, Mouse: true, MouseSGR: true, MouseDrag: true}); scr.Input != want {
		t.Errorf("input modes = %+v, want %+v", scr.Input, want)
	}

	if err := s.ResizeTerminal(id, domain.TerminalSize{Cols: 50, Rows: 12}); err != nil {
		t.Fatal(err)
	}
	rows = waitScreen(t, s, id, "the resize", screenHas(4, "winch 50x12"))
	if len(rows) != 12 || ansi.StringWidth(rows[0]) != 50 {
		t.Errorf("after resize: %d rows, the first %d wide", len(rows), ansi.StringWidth(rows[0]))
	}
	if err := s.ResizeTerminal(id, domain.TerminalSize{}); err == nil {
		t.Error("ResizeTerminal accepted an invalid size")
	}

	c := mustAttach(t, s, id, domain.TerminalSize{Cols: 60, Rows: 20})
	if err := s.ResizeTerminal(id, domain.TerminalSize{Cols: 30, Rows: 10}); !errors.Is(err, app.ErrAlreadyAttached) {
		t.Errorf("ResizeTerminal while attached = %v, want ErrAlreadyAttached", err)
	}
	// The emulator follows the attached terminal's size.
	waitScreen(t, s, id, "the attached size", func(rows []string) bool { return len(rows) == 20 })
	c.sess.Close()

	if err := s.Stop(context.Background(), id, app.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.ResizeTerminal(id, domain.TerminalSize{Cols: 30, Rows: 10}); !errors.Is(err, app.ErrNotRunning) {
		t.Errorf("ResizeTerminal after exit = %v, want ErrNotRunning", err)
	}
	if scr, err := s.Screen(id, 0); err != nil || !screenHas(0, "reply=")(scr.Rows) {
		t.Errorf("Screen after exit = %q, %v; want the last screen", scr.Rows, err)
	}
}

// Lines that scrolled off the screen are kept, and the screen can be read
// scrolled back into them; the alternate screen has no scrollback.
func TestScreenScrollback(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "flood", domain.TerminalSize{Cols: 40, Rows: 10}, "100"))
	waitScreen(t, s, id, "the last line", screenHas(8, "line 99"))
	row := func(scr app.TerminalScreen, i int) string { return strings.TrimSpace(ansi.Strip(scr.Rows[i])) }

	scr, _ := s.Screen(id, 0)
	if scr.ScrollbackLen != 91 || scr.Scroll != 0 || scr.AltScreen || row(scr, 0) != "line 91" {
		t.Errorf("not scrolled: scrollback %d, scroll %d, alt %v, first row %q", scr.ScrollbackLen, scr.Scroll, scr.AltScreen, row(scr, 0))
	}
	scr, _ = s.Screen(id, 5)
	if scr.Scroll != 5 || len(scr.Rows) != 10 || row(scr, 0) != "line 86" || row(scr, 5) != "line 91" {
		t.Errorf("scrolled 5: scroll %d, %d rows, rows 0 and 5: %q, %q", scr.Scroll, len(scr.Rows), row(scr, 0), row(scr, 5))
	}
	scr, _ = s.Screen(id, 1000)
	if scr.Scroll != 91 || row(scr, 0) != "line 0" {
		t.Errorf("scrolled to the top: scroll %d, first row %q", scr.Scroll, row(scr, 0))
	}
	if scr, _ = s.Screen(id, -3); scr.Scroll != 0 {
		t.Errorf("negative scroll = %d", scr.Scroll)
	}

	full := mustStart(t, s, interactiveSpec(t, "editor", "fullscreen", domain.TerminalSize{Cols: 40, Rows: 10}))
	waitScreen(t, s, full, "the full-screen program", screenHas(0, "screen"))
	if scr, _ := s.Screen(full, 5); !scr.AltScreen || scr.ScrollbackLen != 0 || scr.Scroll != 0 {
		t.Errorf("alternate screen: alt %v, scrollback %d, scroll %d", scr.AltScreen, scr.ScrollbackLen, scr.Scroll)
	}
}

func TestScreenErrors(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, helperSpec(t, "web", "sleep"))
	if _, err := s.Screen(id, 0); !errors.Is(err, app.ErrNotInteractive) {
		t.Errorf("Screen of a managed process = %v", err)
	}
	if err := s.ResizeTerminal(id, domain.TerminalSize{Cols: 80, Rows: 24}); !errors.Is(err, app.ErrNotInteractive) {
		t.Errorf("ResizeTerminal of a managed process = %v", err)
	}
	if _, err := s.Screen("app/dev/none#1", 0); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("Screen of an unknown process = %v", err)
	}
}

// Typing into a program that no client is attached to.
func TestWriteTerminal(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "tty", domain.TerminalSize{Cols: 80, Rows: 24}))
	waitOutput(t, s, id, "tty=true")
	if err := s.WriteTerminal(id, []byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	waitOutput(t, s, id, "got: hello")

	c := mustAttach(t, s, id, domain.TerminalSize{Cols: 80, Rows: 24})
	if err := s.WriteTerminal(id, []byte("x")); !errors.Is(err, app.ErrAlreadyAttached) {
		t.Errorf("WriteTerminal while attached = %v, want ErrAlreadyAttached", err)
	}
	c.sess.Close()

	if err := s.Stop(context.Background(), id, app.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTerminal(id, []byte("x")); !errors.Is(err, app.ErrNotRunning) {
		t.Errorf("WriteTerminal after exit = %v, want ErrNotRunning", err)
	}
	web := mustStart(t, s, helperSpec(t, "web", "sleep"))
	if err := s.WriteTerminal(web, []byte("x")); !errors.Is(err, app.ErrNotInteractive) {
		t.Errorf("WriteTerminal to a managed process = %v, want ErrNotInteractive", err)
	}
}

// A program that does not read its input makes typing fail, not hang.
func TestWriteTerminalNotReading(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "raw-sleep", domain.TerminalSize{Cols: 80, Rows: 24}))
	waitOutput(t, s, id, "raw")
	start := time.Now()
	var err error
	for i := 0; i < 1024 && err == nil; i++ {
		err = s.WriteTerminal(id, []byte(strings.Repeat("x", 1024)))
	}
	if err == nil || !strings.Contains(err.Error(), "not reading") {
		t.Fatalf("WriteTerminal = %v, want an error saying the program is not reading", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestAttachDetachReattach(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "tty", domain.TerminalSize{Cols: 80, Rows: 24}))
	waitOutput(t, s, id, "tty=true size=80x24")

	c := mustAttach(t, s, id, domain.TerminalSize{Cols: 120, Rows: 40})
	if !strings.Contains(string(c.sess.Initial()), "tty=true") {
		t.Errorf("Initial should replay recent output, got %q", c.sess.Initial())
	}
	c.waitFor(t, "winch 120x40")
	if st, _ := s.Status(id); !st.Attached {
		t.Error("status not attached")
	}
	if _, err := s.Attach(context.Background(), id, domain.TerminalSize{}); !errors.Is(err, app.ErrAlreadyAttached) {
		t.Errorf("second Attach = %v, want ErrAlreadyAttached", err)
	}

	if _, err := c.sess.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	c.waitFor(t, "got: hello")
	if err := c.sess.Resize(domain.TerminalSize{Cols: 90, Rows: 20}); err != nil {
		t.Fatal(err)
	}
	c.waitFor(t, "winch 90x20")

	if err := c.sess.Close(); err != nil {
		t.Fatal(err)
	}
	c.sess.Close() // idempotent
	if _, err := c.sess.Write([]byte("x")); !errors.Is(err, app.ErrDetached) {
		t.Errorf("Write after Close = %v, want ErrDetached", err)
	}
	st, _ := s.Status(id)
	if st.Attached || st.State != domain.StateRunning {
		t.Fatalf("after detach: %+v, want running and not attached", st)
	}

	// Output produced while detached is kept and replayed on reattach.
	again := mustAttach(t, s, id, domain.TerminalSize{Cols: 90, Rows: 20})
	if !strings.Contains(string(again.sess.Initial()), "got: hello") {
		t.Errorf("reattach Initial = %q, want replay", again.sess.Initial())
	}
	again.sess.Write([]byte("again\n"))
	again.waitFor(t, "got: again")
	again.sess.Close()
}

func TestAttachErrors(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	managed := mustStart(t, s, helperSpec(t, "web", "sleep"))
	if _, err := s.Attach(context.Background(), managed, domain.TerminalSize{}); !errors.Is(err, app.ErrNotInteractive) {
		t.Errorf("Attach(managed) = %v, want ErrNotInteractive", err)
	}
	if _, err := s.Attach(context.Background(), "proj/ws/none#1", domain.TerminalSize{}); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("Attach(unknown) = %v, want ErrNotFound", err)
	}
	done := mustStart(t, s, interactiveSpec(t, "short", "exit", domain.TerminalSize{}))
	waitFinished(t, s, done)
	if _, err := s.Attach(context.Background(), done, domain.TerminalSize{}); !errors.Is(err, app.ErrNotRunning) {
		t.Errorf("Attach(finished) = %v, want ErrNotRunning", err)
	}
}

func TestAttachFullScreenProgram(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "editor", "fullscreen", domain.TerminalSize{Cols: 80, Rows: 24}))
	waitOutput(t, s, id, "screen")

	c := mustAttach(t, s, id, domain.TerminalSize{Cols: 80, Rows: 24})
	initial := string(c.sess.Initial())
	if initial != "\x1b[?1049h\x1b[?2004h" {
		t.Errorf("Initial = %q, want only the mode restore (no replay into the alternate screen)", initial)
	}
	// The size is nudged so the program redraws, then restored.
	c.waitFor(t, "redraw 80x23")
	c.waitFor(t, "redraw 80x24")
	c.sess.Close()
}

func TestInteractiveStop(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "tty", domain.TerminalSize{}))
	waitOutput(t, s, id, "tty=true")
	c := mustAttach(t, s, id, domain.TerminalSize{})

	if err := s.Stop(context.Background(), id, app.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	c.waitClosed(t)
	st, _ := s.Status(id)
	if st.State != domain.StateExited || st.Signal != "hangup" {
		t.Errorf("status = %+v, want exited by SIGHUP", st)
	}
}

func TestInteractiveExitWhileAttached(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "tty", domain.TerminalSize{}))
	waitOutput(t, s, id, "tty=true")
	c := mustAttach(t, s, id, domain.TerminalSize{})
	c.sess.Write([]byte("exit 4\n"))
	c.waitClosed(t)
	st := waitFinished(t, s, id)
	if st.State != domain.StateFailed || st.ExitCode == nil || *st.ExitCode != 4 {
		t.Errorf("status = %+v, want failed with code 4", st)
	}
	if lines, _ := s.Logs(id, -1); len(lines) == 0 || !strings.Contains(lines[0].Text, "tty=true") {
		t.Errorf("logs = %+v", lines)
	}
}

func TestInteractiveNoLeaks(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("needs /proc/self/fd")
	}
	goroutines := countGoroutines()
	fds := countFDs(t)

	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "tty", domain.TerminalSize{}))
	waitOutput(t, s, id, "tty=true")
	c := mustAttach(t, s, id, domain.TerminalSize{})
	c.sess.Write([]byte("hi\n"))
	c.waitFor(t, "got: hi")
	c.sess.Close()
	short := mustStart(t, s, interactiveSpec(t, "short", "exit", domain.TerminalSize{}))
	waitFinished(t, s, short)
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "goroutines to return to baseline", 5*time.Second, func() bool {
		return countGoroutines() <= goroutines
	})
	if got := countFDs(t); got > fds {
		t.Errorf("open file descriptors: %d before, %d after", fds, got)
	}
}

// TestPTYReaderStopsWhenDescendantHoldsTerminal covers a leader that exits
// while a descendant keeps the terminal open: the run must still finish (the
// master is closed after WaitDelay) and the descendant must be cleaned up.
// It resizes first, so the race detector also checks resizing against the
// master being closed.
func TestPTYReaderStopsWhenDescendantHoldsTerminal(t *testing.T) {
	s := newSupervisor(t, testOptions(t))
	pids := pidFile(t)
	// The grandchild ignores SIGHUP, so it survives the leader's exit and
	// keeps the terminal open.
	spec := helperSpec(t, "parent", "spawn", pids, "wait", "ignore-hup")
	spec.Mode = domain.ModeInteractive
	id := mustStart(t, s, spec)
	grandchild := readPID(t, pids)
	waitOutput(t, s, id, "spawned")

	c := mustAttach(t, s, id, domain.TerminalSize{Cols: 100, Rows: 30})
	if err := c.sess.Resize(domain.TerminalSize{Cols: 90, Rows: 20}); err != nil {
		t.Fatal(err)
	}
	c.sess.Close()

	st, _ := s.Status(id)
	if err := syscall.Kill(st.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	st = waitFinished(t, s, id)
	if st.Signal != "killed" {
		t.Errorf("status = %+v", st)
	}
	waitFor(t, "grandchild to be cleaned up", 5*time.Second, func() bool { return processGone(grandchild) })
}

// Interactive programs are told the terminal they talk to is Londok's
// emulator, an xterm with 24-bit color, unless their definition says
// otherwise; managed processes keep the environment.
func TestInteractiveTerminalEnvironment(t *testing.T) {
	t.Setenv("TERM", "tmux-256color")
	t.Setenv("COLORTERM", "")
	s := newSupervisor(t, testOptions(t))
	id := mustStart(t, s, interactiveSpec(t, "shell", "termenv", domain.TerminalSize{Cols: 80, Rows: 24}))
	waitOutput(t, s, id, "TERM=xterm-256color COLORTERM=truecolor")

	own := interactiveSpec(t, "own", "termenv", domain.TerminalSize{Cols: 80, Rows: 24})
	own.Env["TERM"] = "screen-256color"
	waitOutput(t, s, mustStart(t, s, own), "TERM=screen-256color COLORTERM=truecolor")

	waitOutput(t, s, mustStart(t, s, helperSpec(t, "web", "termenv")), "TERM=tmux-256color COLORTERM=")
}
