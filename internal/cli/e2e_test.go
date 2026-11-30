package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/charmbracelet/x/vt"
	"github.com/creack/pty"
)

// The test binary can run as the devdock CLI itself (mainEnv) so the TUI can
// be driven end to end through a real PTY.
const mainEnv = "DEVDOCK_CLI_MAIN"

func runMain() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := Execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// runTTYHelper echoes input lines and reports its terminal, like a tiny shell.
func runTTYHelper() {
	w, h, _ := term.GetSize(os.Stdin.Fd())
	fmt.Printf("tty=%v size=%dx%d\n", term.IsTerminal(os.Stdin.Fd()), w, h)
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := scanner.Text()
		if code, ok := strings.CutPrefix(line, "exit "); ok {
			n, _ := strconv.Atoi(code)
			os.Exit(n)
		}
		fmt.Println("got: " + line)
	}
	os.Exit(0)
}

// screen is a terminal emulator fed with the TUI's output, so tests can
// assert on what a user would see. The emulator is test-only.
type screen struct {
	mu  sync.Mutex
	emu *vt.Emulator
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emu.Write(p)
}

func (s *screen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emu.String()
}

type tuiSession struct {
	t      *testing.T
	cmd    *exec.Cmd
	pty    *os.File
	screen *screen
	// exited is closed when the process has exited; exitErr is then set.
	exited  chan struct{}
	exitErr error
}

func startTUI(t *testing.T, cfg string, cols, rows int) *tuiSession {
	t.Helper()
	return startTUIIn(t, cfg, "", cols, rows)
}

// startTUIIn starts the TUI in directory dir ("" for the current one).
func startTUIIn(t *testing.T, cfg, dir string, cols, rows int) *tuiSession {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "--config", cfg)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), mainEnv+"=1", "TERM=xterm-256color")
	// Never touch the developer's own state or task database: unless the
	// test chose locations, use temporary ones.
	for _, v := range []string{"XDG_STATE_HOME", "XDG_DATA_HOME"} {
		if os.Getenv(v) == "" || !strings.HasPrefix(os.Getenv(v), os.TempDir()) {
			cmd.Env = append(cmd.Env, v+"="+t.TempDir())
		}
	}
	blocking, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		t.Fatal(err)
	}
	// As in the supervisor: with a blocking descriptor, Close would not take
	// effect while the reader below is blocked, so the terminal could never
	// be hung up.
	fd, err := syscall.Dup(int(blocking.Fd()))
	blocking.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	master := os.NewFile(uintptr(fd), "/dev/ptmx")
	s := &tuiSession{t: t, cmd: cmd, pty: master, screen: &screen{emu: vt.NewEmulator(cols, rows)}, exited: make(chan struct{})}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := master.Read(buf)
			s.screen.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	// Answer the TUI's terminal queries as a real terminal would.
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := s.screen.emu.Read(buf)
			if n > 0 {
				master.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		s.exitErr = cmd.Wait()
		close(s.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-s.exited:
		default:
			cmd.Process.Kill()
			<-s.exited
		}
		// The emulator is not closed: vt.Emulator.Close races with a
		// concurrent Read, and the reply goroutine ends with the test binary.
		master.Close()
	})
	return s
}

func (s *tuiSession) send(keys string) {
	s.t.Helper()
	if _, err := s.pty.WriteString(keys); err != nil {
		s.t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
}

// waitFor waits until the screen shows every text.
func (s *tuiSession) waitFor(texts ...string) string {
	s.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		screen := s.screen.text()
		missing := ""
		for _, text := range texts {
			if !strings.Contains(screen, text) {
				missing = text
				break
			}
		}
		if missing == "" {
			return screen
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("screen never showed %q:\n%s", missing, screen)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

var pidPattern = regexp.MustCompile(`web · run \d+ · pid (\d+)`)

func TestTUIEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("stty"); err != nil {
		t.Skip("needs a Unix PTY environment")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	src := fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %[1]s
    workspaces:
      - name: dev
        processes:
          - name: web
            mode: managed
            executable: %[2]s
            env: {%[3]s: serve}
          - name: shell
            mode: interactive
            executable: %[2]s
            env: {%[3]s: tty}
            auto_start: false
`, dir, exe, helperEnv)
	if err := os.WriteFile(cfg, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))

	s := startTUI(t, cfg, 100, 30)
	s.waitFor("Workspaces", "app", "dev", "web", "shell", "not started")

	// Start the workspace: only web has auto_start.
	s.send("s")
	screen := s.waitFor("started app/dev (1 processes)", "ready")
	m := pidPattern.FindStringSubmatch(screen)
	if m == nil {
		t.Fatalf("no pid for web on screen:\n%s", screen)
	}
	webPID, _ := strconv.Atoi(m[1])

	// Start the interactive process, then attach to it.
	s.send("\t")
	s.send("\x1b[B")
	s.send("\r")
	// It starts at the main pane's size, and the pane shows its screen.
	s.waitFor("started shell", "enter: type", "tty=true size=66x25")

	// Type into it from the pane: every key goes to the program; Ctrl-]
	// leaves, and q is DevDock's again afterwards.
	s.send("\r")
	s.waitFor("TYPING · shell", "typing into shell")
	s.send("hello\r")
	s.waitFor("got: hello")
	s.send("q\r")
	s.waitFor("got: q", "TYPING · shell")
	s.send("\x1d")
	s.waitFor("enter start/type")

	// Attach with the whole terminal.
	s.send("a")
	s.waitFor("[devdock] attached; press Ctrl-] to detach", "got: hello")
	s.send("again\r")
	s.waitFor("got: again")

	// Detach: back to the TUI, the process keeps running, and the pane
	// shows what it printed while attached.
	s.send("\x1d")
	s.waitFor("detached from shell; it is still running", "Workspaces", "got: again")
	screen = s.waitFor("shell")
	if !strings.Contains(screen, "shell  running") || !strings.Contains(screen, "tty") {
		t.Errorf("process list missing:\n%s", screen)
	}

	// Paste many lines into it, then scroll back through its scrollback to
	// its first line, and return to the bottom.
	s.send("\r")
	s.waitFor("TYPING · shell")
	var pasted strings.Builder
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&pasted, "l%d\n", i)
	}
	s.send("\x1b[200~" + pasted.String() + "\x1b[201~")
	s.waitFor("got: l40")
	s.send("\x1d")
	s.waitFor("enter start/type")
	s.send("\x1b[H") // home
	s.waitFor("· scrolled ", "tty=true size=66x25")
	s.send("G")
	s.waitFor("got: l40")

	// p sends one line without typing mode.
	s.send("p")
	s.waitFor("shell> ", "enter send · ctrl+j new line")
	s.send("hi\r")
	s.waitFor("sent to shell", "got: hi")

	// Reattach: recent output is replayed (the banner has scrolled off
	// behind it).
	s.send("a")
	s.waitFor("got: hi")
	s.send("exit 0\r")
	s.waitFor("shell exited", "Workspaces")

	// Quit with web still running: choose to stop everything.
	s.send("q")
	s.waitFor("Quit DevDock?", "web", "[enter] Leave running and quit", "[s] Stop all and quit")
	s.send("s")
	select {
	case <-s.exited:
		if s.exitErr != nil {
			t.Fatalf("devdock exited with %v\n%s", s.exitErr, s.screen.text())
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}
	s.screen.mu.Lock()
	alt, hidden := s.screen.emu.IsAltScreen(), s.screen.emu.CursorHidden()
	s.screen.mu.Unlock()
	if alt || hidden {
		t.Errorf("terminal not restored: alt screen %v, cursor hidden %v", alt, hidden)
	}
	if !errors.Is(syscall.Kill(webPID, 0), syscall.ESRCH) {
		t.Errorf("web (pid %d) still running after quit", webPID)
	}
}

// Closing the terminal leaves the processes to the daemon, as quitting with
// "leave running" does; opening DevDock again shows them, and stopping the
// daemon stops them.
func TestTUILeavesProcessesRunningOnHangup(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"})
	s := startTUI(t, cfg, 100, 30)
	s.waitFor("Workspaces")
	s.send("s")
	screen := s.waitFor("started app/dev")
	m := pidPattern.FindStringSubmatch(screen)
	if m == nil {
		t.Fatalf("no pid on screen:\n%s", screen)
	}
	webPID, _ := strconv.Atoi(m[1])

	s.pty.Close()
	select {
	case <-s.exited:
	case <-time.After(20 * time.Second):
		t.Fatal("devdock did not exit after hangup")
	}
	if err := syscall.Kill(webPID, 0); err != nil {
		t.Fatalf("web (pid %d) did not keep running: %v", webPID, err)
	}

	again := startTUI(t, cfg, 100, 30)
	again.waitFor("web", fmt.Sprintf("pid %d", webPID))
	again.send("q")
	again.waitFor("Quit DevDock?")
	again.send("\r")
	<-again.exited

	if code, out, errOut := run(t, "--config", cfg, "daemon", "stop", "--yes"); code != 0 || !strings.Contains(out, "Stopped the DevDock daemon") {
		t.Fatalf("daemon stop: %d\n%s%s", code, out, errOut)
	}
	if !errors.Is(syscall.Kill(webPID, 0), syscall.ESRCH) {
		t.Errorf("web (pid %d) still running after the daemon stopped", webPID)
	}
}

// The Workbench: two cells show a managed process and an interactive one at
// once, typing goes to the focused cell, and the layout comes back when the
// TUI is opened again (ADR-027).
func TestTUIWorkbenchEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("stty"); err != nil {
		t.Skip("needs a Unix PTY environment")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	src := fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %[1]s
    workspaces:
      - name: dev
        processes:
          - name: web
            mode: managed
            executable: %[2]s
            env: {%[3]s: serve}
          - name: shell
            mode: interactive
            executable: %[2]s
            env: {%[3]s: tty}
`, dir, exe, helperEnv)
	if err := os.WriteFile(cfg, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { run(t, "--config", cfg, "daemon", "stop", "--yes") })

	s := startTUI(t, cfg, 120, 36)
	s.waitFor("Workspaces", "web", "shell")
	s.send("s")
	s.waitFor("started app/dev (2 processes)", "ready")

	// Side by side: web in the first cell, shell in the second.
	s.send("\t")
	s.send("L")
	s.waitFor("layout: side by side")
	s.send("]")
	s.send("\x1b[B")
	s.waitFor("ready", "tty=true")

	// Typing goes to the focused cell; the other keeps showing web.
	s.send("\r")
	s.waitFor("TYPING · shell")
	s.send("hello\r")
	s.waitFor("got: hello", "ready")
	s.send("\x1d")
	time.Sleep(500 * time.Millisecond) // Ctrl-] waits for a second press

	// Leave both running; the layout is saved and comes back.
	s.send("q")
	s.waitFor("Quit DevDock?")
	s.send("\r")
	select {
	case <-s.exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("devdock did not exit:\n%s", s.screen.text())
	}
	again := startTUI(t, cfg, 120, 36)
	again.waitFor("ready", "got: hello")
	if screen := again.screen.text(); !strings.Contains(screen, "╮╭─ web · run 1") || !strings.Contains(screen, "╮╭─ shell · run 1") {
		t.Errorf("the two cells did not come back side by side:\n%s", screen)
	}
	again.send("q")
	again.waitFor("Quit DevDock?")
	again.send("s")
	<-again.exited
}
