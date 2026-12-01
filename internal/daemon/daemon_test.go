package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/supervisor"
)

const helperEnv = "LONDOK_DAEMON_TEST_HELPER"

// TestMain lets the test binary act as the processes the daemon runs.
func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "":
		os.Exit(m.Run())
	case "serve": // print, then wait to be stopped
		fmt.Println("ready")
		for {
			time.Sleep(time.Hour)
		}
	case "echo": // answer each line typed into the terminal
		fmt.Println("hello")
		s := bufio.NewScanner(os.Stdin)
		for s.Scan() {
			fmt.Println("got: " + s.Text())
		}
	}
	os.Exit(0)
}

type fixture struct {
	t      *testing.T
	path   string
	ws     *app.WorkspaceService
	server *Server
	cancel context.CancelFunc
	done   chan error
	stops  int
}

func def(name string, mode domain.Mode, helper string) domain.ProcessDefinition {
	exe, _ := os.Executable()
	return domain.ProcessDefinition{Name: name, Executable: exe, WorkingDir: os.TempDir(), Mode: mode,
		Env: map[string]string{helperEnv: helper}}
}

func startServer(t *testing.T) *fixture {
	t.Helper()
	web := def("web", domain.ModeManaged, "serve")
	web.AutoStart = true
	db := def("db", domain.ModeManaged, "serve")
	db.Ready = domain.ReadyCheck{Log: "never printed", Timeout: time.Minute}
	api := def("api", domain.ModeManaged, "serve")
	api.DependsOn = []string{"db"}
	projects := []domain.Project{{Name: "app", RootPath: os.TempDir(), Workspaces: []domain.Workspace{{Name: "dev",
		Processes: []domain.ProcessDefinition{web, def("shell", domain.ModeInteractive, "echo"), db, api}}}}}
	sup := supervisor.New(supervisor.Options{LogDir: t.TempDir(), StopGrace: 500 * time.Millisecond, WaitDelay: 300 * time.Millisecond})
	ws := app.NewWorkspaceService(projects, sup, app.Options{StartupGrace: 50 * time.Millisecond})

	// Unix socket paths are short; t.TempDir() can be too long.
	dir, err := os.MkdirTemp("", "dd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fixture{t: t, path: SocketPath(filepath.Join(dir, "londok"), "/cfg.yaml"), ws: ws, done: make(chan error, 1)}
	l, err := Listen(f.path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	f.server = &Server{WS: ws, Version: "test", Config: "/cfg.yaml",
		Reload: func() error { return nil }, Stop: func() { f.stops++; cancel() }}
	go func() { f.done <- f.server.Serve(ctx, l); l.Close() }()
	t.Cleanup(func() {
		cancel()
		<-f.done
		sctx, c := context.WithTimeout(context.Background(), 20*time.Second)
		defer c()
		ws.Shutdown(sctx)
	})
	return f
}

func (f *fixture) dial() *Client {
	f.t.Helper()
	c, err := Dial(f.path, "test")
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { c.Close() })
	return c
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func screenText(c *Client, id domain.ProcessID) string {
	scr, err := c.Screen(id, 0)
	if err != nil {
		return ""
	}
	return ansi.Strip(strings.Join(scr.Rows, "\n"))
}

// A client does everything the TUI does, through the daemon.
func TestClientCalls(t *testing.T) {
	f := startServer(t)
	c := f.dial()
	ctx := context.Background()
	sub := c.Subscribe(256)
	defer sub.Close()

	res, err := c.StartWorkspace(ctx, "app", "dev", app.StartOptions{SkipInteractive: true})
	if err != nil || len(res.Started) != 1 || len(res.Skipped) != 3 {
		t.Fatalf("StartWorkspace = %+v, %v", res, err)
	}
	web := res.Started[0]
	waitUntil(t, "web's output", func() bool {
		lines, _ := c.Logs(web, 10)
		return len(lines) > 0 && lines[0].Text == "ready"
	})
	if st, err := c.Status(web); err != nil || st.State != domain.StateRunning {
		t.Errorf("Status = %+v, %v", st, err)
	}
	if st, ok := c.LatestRun("app", "dev", "web"); !ok || st.ID != web {
		t.Errorf("LatestRun = %v, %v", st.ID, ok)
	}
	if len(c.Processes()) != 1 || c.Runtime()["app/dev/web"].Readiness == "" || len(c.Agents()) != 0 {
		t.Errorf("Processes %d, Runtime %v, Agents %v", len(c.Processes()), c.Runtime(), c.Agents())
	}
	timeout := time.After(10 * time.Second)
	for seen := false; !seen; {
		select {
		case ev := <-sub.Events():
			seen = ev.Type == domain.EventOutput && ev.Line.Text == "ready"
		case <-timeout:
			t.Fatal("no output event")
		}
	}

	// An interactive process: its screen, typing, resizing.
	shell, err := c.StartProcess(ctx, "app", "dev", "shell", app.StartOptions{TerminalSize: domain.TerminalSize{Cols: 40, Rows: 10}})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the shell's greeting", func() bool { return strings.Contains(screenText(c, shell), "hello") })
	if err := c.WriteTerminal(shell, []byte("hi\r")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the typed line", func() bool { return strings.Contains(screenText(c, shell), "got: hi") })
	if err := c.ResizeTerminal(shell, domain.TerminalSize{Cols: 50, Rows: 12}); err != nil {
		t.Fatal(err)
	}
	if scr, _ := c.Screen(shell, 0); len(scr.Rows) != 12 {
		t.Errorf("after resize the screen has %d rows", len(scr.Rows))
	}

	// Errors keep what callers test for.
	if _, err := c.StartProcess(ctx, "app", "dev", "nope", app.StartOptions{}); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("unknown process: %v", err)
	}
	var deps *app.DependenciesError
	if _, err := c.StartProcess(ctx, "app", "dev", "api", app.StartOptions{}); !errors.As(err, &deps) || deps.Missing[0] != "db" {
		t.Errorf("missing dependency: %v", err)
	}
	if err := c.WriteTerminal(web, []byte("x")); !errors.Is(err, app.ErrNotInteractive) {
		t.Errorf("typing into a managed process: %v", err)
	}

	// Cancelling a call cancels it in the daemon: api waits for db, which
	// never becomes ready.
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.StartProcess(cctx, "app", "dev", "api", app.StartOptions{WithDependencies: true}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled start: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("cancelled start took %v", d)
	}

	if err := c.StopAll(ctx, app.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "everything to stop", func() bool {
		for _, st := range c.Processes() {
			if !st.State.Terminal() {
				return false
			}
		}
		return true
	})
}

// Attach carries terminal bytes both ways; closing detaches.
func TestClientAttach(t *testing.T) {
	f := startServer(t)
	c := f.dial()
	shell, err := c.StartProcess(context.Background(), "app", "dev", "shell", app.StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the greeting", func() bool { return strings.Contains(screenText(c, shell), "hello") })
	sess, err := c.Attach(context.Background(), shell, domain.TerminalSize{Cols: 60, Rows: 20})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(sess.Initial()), "hello") {
		t.Errorf("Initial = %q", sess.Initial())
	}
	if _, err := c.Attach(context.Background(), shell, domain.TerminalSize{}); !errors.Is(err, app.ErrAlreadyAttached) {
		t.Errorf("second attach: %v", err)
	}
	if err := c.WriteTerminal(shell, []byte("x")); !errors.Is(err, app.ErrAlreadyAttached) {
		t.Errorf("typing while attached: %v", err)
	}
	sess.Write([]byte("there\r"))
	sess.Resize(domain.TerminalSize{Cols: 70, Rows: 20})
	var out strings.Builder
	timeout := time.After(10 * time.Second)
	for !strings.Contains(out.String(), "got: there") {
		select {
		case chunk := <-sess.Output():
			out.Write(chunk)
		case <-timeout:
			t.Fatalf("no echo: %q", out.String())
		}
	}
	sess.Close()
	if _, err := sess.Write([]byte("x")); !errors.Is(err, app.ErrDetached) {
		t.Errorf("write after detach: %v", err)
	}
	waitUntil(t, "the session to end", func() bool { st, _ := c.Status(shell); return !st.Attached })
	if st, _ := c.Status(shell); st.State != domain.StateRunning {
		t.Errorf("detach stopped the process: %s", st.State)
	}
}

func TestDaemonLifecycle(t *testing.T) {
	f := startServer(t)
	if _, err := Listen(f.path); !errors.Is(err, ErrRunning) {
		t.Errorf("second daemon: %v", err)
	}

	// A client of another protocol is refused with advice.
	conn, err := net.Dial("unix", f.path)
	if err != nil {
		t.Fatal(err)
	}
	json.NewEncoder(conn).Encode(hello{Protocol: 99, Version: "future", Kind: kindControl})
	var w welcome
	readLine(bufio.NewReader(conn), &w)
	conn.Close()
	if w.Error == nil || !strings.Contains(w.Error.Message, "londok daemon restart") {
		t.Errorf("protocol mismatch: %+v", w.Error)
	}

	c := f.dial()
	if in, err := c.Info(); err != nil || in.Clients != 1 || in.Version != "test" || in.PID != os.Getpid() {
		t.Errorf("Info = %+v, %v", in, err)
	}
	if f.server.Idle() != 0 {
		t.Error("idle with a client connected")
	}
	if err := c.StopDaemon(); err != nil {
		t.Fatal(err)
	}
	<-f.done
	f.done <- nil // for the cleanup
	if f.stops != 1 {
		t.Errorf("Stop called %d times", f.stops)
	}
	waitUntil(t, "the client to notice", func() bool { _, err := c.Info(); return errors.Is(err, ErrLost) })
	if f.server.Idle() == 0 {
		t.Error("not idle with no client and no process")
	}
	if _, err := Dial(f.path, "test"); !errors.Is(err, ErrNoDaemon) {
		t.Errorf("Dial after stop: %v", err)
	}
}
