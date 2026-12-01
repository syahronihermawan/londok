package terminal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

type fakeSession struct {
	initial []byte
	out     chan []byte

	mu      sync.Mutex
	written bytes.Buffer
	sizes   []domain.TerminalSize
	closed  bool
}

func newFakeSession(initial string) *fakeSession {
	return &fakeSession{initial: []byte(initial), out: make(chan []byte)}
}

func (f *fakeSession) Initial() []byte       { return f.initial }
func (f *fakeSession) Output() <-chan []byte { return f.out }

func (f *fakeSession) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.written.Write(p)
}

func (f *fakeSession) Resize(s domain.TerminalSize) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sizes = append(f.sizes, s)
	return nil
}

func (f *fakeSession) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func (f *fakeSession) input() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.written.String()
}

type attachRun struct {
	stdin  *os.File // write end: what the user types
	reader *os.File // read end given to attach
	out    bytes.Buffer
	sess   *fakeSession
	resize chan os.Signal
	done   chan struct{}
	result Result
	err    error
}

func startAttach(t *testing.T, ctx context.Context, sess *fakeSession) *attachRun {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	a := &attachRun{stdin: w, reader: r, sess: sess, resize: make(chan os.Signal, 1), done: make(chan struct{})}
	cfg := attachConfig{
		in: r, out: &a.out, sess: sess,
		doubleTap: 100 * time.Millisecond, flushDelay: 20 * time.Millisecond,
		resize: a.resize,
		size:   func() (domain.TerminalSize, bool) { return domain.TerminalSize{Cols: 132, Rows: 43}, true },
	}
	go func() {
		defer close(a.done)
		a.result, a.err = attach(ctx, cfg)
	}()
	return a
}

func (a *attachRun) wait(t *testing.T) {
	t.Helper()
	select {
	case <-a.done:
	case <-time.After(5 * time.Second):
		t.Fatal("attach did not return")
	}
}

func (a *attachRun) type_(t *testing.T, s string) {
	t.Helper()
	if _, err := a.stdin.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAttachForwardsAndExits(t *testing.T) {
	sess := newFakeSession("\x1b[?1049hrestored")
	a := startAttach(t, context.Background(), sess)

	sess.out <- []byte("output \x1b[?2004h")
	a.type_(t, "ls\r")
	waitUntil(t, "input forwarded", func() bool { return sess.input() == "ls\r" })
	a.resize <- os.Signal(nil)
	waitUntil(t, "resize forwarded", func() bool {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return len(sess.sizes) == 1 && sess.sizes[0] == domain.TerminalSize{Cols: 132, Rows: 43}
	})
	close(sess.out)
	a.wait(t)

	if a.result != Exited || a.err != nil {
		t.Fatalf("result = %v, %v; want Exited", a.result, a.err)
	}
	want := "\x1b[?1049hrestoredoutput \x1b[?2004h" + "\x1b[?2004l\x1b[0m\x1b[?1049l"
	if got := a.out.String(); got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if !sess.closed {
		t.Error("session not closed")
	}
}

func TestAttachDetachKey(t *testing.T) {
	sess := newFakeSession("")
	a := startAttach(t, context.Background(), sess)
	a.type_(t, "abc\x1d")
	a.wait(t)
	if a.result != Detached || a.err != nil {
		t.Fatalf("result = %v, %v; want Detached", a.result, a.err)
	}
	if got := sess.input(); got != "abc" {
		t.Errorf("forwarded %q; the detach key must not reach the program", got)
	}
	if !sess.closed {
		t.Error("session not closed")
	}

	// The cancelled reader must not consume input typed after detaching.
	a.type_(t, "z")
	buf := make([]byte, 1)
	if _, err := a.reader.Read(buf); err != nil || buf[0] != 'z' {
		t.Errorf("next read = %q, %v; want z", buf, err)
	}
}

func TestAttachDoubleDetachKeySendsKey(t *testing.T) {
	sess := newFakeSession("")
	a := startAttach(t, context.Background(), sess)
	a.type_(t, "\x1d")
	a.type_(t, "\x1d")
	a.type_(t, "x")
	waitUntil(t, "literal key forwarded", func() bool { return sess.input() == "\x1dx" })
	select {
	case <-a.done:
		t.Fatal("detached after double press")
	case <-time.After(200 * time.Millisecond):
	}
	close(sess.out)
	a.wait(t)
	if a.result != Exited {
		t.Errorf("result = %v, want Exited", a.result)
	}
}

func TestAttachDetachThenOtherKey(t *testing.T) {
	sess := newFakeSession("")
	a := startAttach(t, context.Background(), sess)
	a.type_(t, "\x1dq")
	a.wait(t)
	if a.result != Detached || sess.input() != "" {
		t.Errorf("result = %v, input = %q; want Detached with nothing forwarded", a.result, sess.input())
	}
}

func TestAttachKittyDetachKey(t *testing.T) {
	sess := newFakeSession("")
	a := startAttach(t, context.Background(), sess)
	a.type_(t, "\x1b[93;5u")
	a.wait(t)
	if a.result != Detached || sess.input() != "" {
		t.Errorf("result = %v, input = %q", a.result, sess.input())
	}
}

func TestAttachFlushesIncompleteEscape(t *testing.T) {
	sess := newFakeSession("")
	a := startAttach(t, context.Background(), sess)
	a.type_(t, "\x1b[")
	waitUntil(t, "held escape flushed", func() bool { return sess.input() == "\x1b[" })
	close(sess.out)
	a.wait(t)
}

func TestAttachContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	sess := newFakeSession("")
	a := startAttach(t, ctx, sess)
	cancel()
	a.wait(t)
	if !errors.Is(a.err, context.Canceled) || !sess.closed {
		t.Errorf("err = %v, closed = %v", a.err, sess.closed)
	}
}

func TestAttachInputClosed(t *testing.T) {
	sess := newFakeSession("")
	a := startAttach(t, context.Background(), sess)
	a.stdin.Close()
	a.wait(t)
	if a.result != Detached || a.err == nil || !strings.Contains(a.err.Error(), "input closed") {
		t.Errorf("result = %v, err = %v", a.result, a.err)
	}
}

func TestAttachWithNonTerminal(t *testing.T) {
	// Attach must work when its input is not a terminal (no raw mode).
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	sess := newFakeSession("hi")
	done := make(chan struct{})
	var out bytes.Buffer
	go func() {
		defer close(done)
		Attach(context.Background(), r, &out, sess)
	}()
	close(sess.out)
	<-done
	if !strings.HasPrefix(out.String(), "hi") {
		t.Errorf("output = %q", out.String())
	}
}
