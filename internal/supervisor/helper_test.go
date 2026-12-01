package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// The test binary doubles as the helper process: when helperEnv is set, it
// behaves as the requested helper instead of running tests.
const helperEnv = "LONDOK_SUPERVISOR_HELPER"

func TestMain(m *testing.M) {
	if mode := os.Getenv(helperEnv); mode != "" {
		runHelper(mode, os.Args[1:])
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runHelper(mode string, args []string) {
	switch mode {
	case "exit": // print to both streams, exit with args[0]
		fmt.Println("out line")
		fmt.Fprintln(os.Stderr, "err line")
		code, _ := strconv.Atoi(args[0])
		os.Exit(code)
	case "sleep":
		fmt.Println("ready")
		sleepForever()
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("ready")
		sleepForever()
	case "ignore-hup": // like a process started with nohup
		signal.Ignore(syscall.SIGHUP)
		fmt.Println("ready")
		sleepForever()
	case "spawn": // args: pidfile, "wait"|"exit", optional grandchild mode (default "sleep")
		self, _ := os.Executable()
		childMode := "sleep"
		if len(args) > 2 {
			childMode = args[2]
		}
		child := exec.Command(self)
		child.Env = append(os.Environ(), helperEnv+"="+childMode)
		child.Stdout = os.Stdout // the grandchild keeps the output pipe open
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if err := os.WriteFile(args[0], []byte(strconv.Itoa(child.Process.Pid)), 0o600); err != nil {
			os.Exit(2)
		}
		fmt.Println("spawned")
		if args[1] == "wait" {
			sleepForever()
		}
	case "flood": // print args[0] numbered lines
		n, _ := strconv.Atoi(args[0])
		for i := range n {
			fmt.Printf("line %d\n", i)
		}
	case "longline": // print args[0] bytes without a newline
		n, _ := strconv.Atoi(args[0])
		os.Stdout.WriteString(strings.Repeat("x", n))
	case "tty": // report the terminal, echo input lines, report resizes
		w, h, _ := term.GetSize(os.Stdin.Fd())
		fmt.Printf("tty=%v size=%dx%d\n", term.IsTerminal(os.Stdin.Fd()), w, h)
		go reportResizes("winch")
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			line := scanner.Text()
			if code, ok := strings.CutPrefix(line, "exit "); ok {
				n, _ := strconv.Atoi(code)
				os.Exit(n)
			}
			fmt.Println("got: " + line)
		}
		sleepForever()
	case "fullscreen": // enable alternate screen and bracketed paste, redraw on resize
		fmt.Print("\x1b[?1049h\x1b[?2004hscreen\r\n")
		reportResizes("redraw")
	case "screen": // draw without newlines, ask for the cursor position, show the reply, report resizes
		old, _ := term.MakeRaw(os.Stdin.Fd())
		fmt.Print("\x1b[2J\x1b[3;5Hdrawn\x1b[6n")
		var reply []byte
		b := make([]byte, 1)
		for len(reply) < 16 {
			if n, err := os.Stdin.Read(b); n == 0 || err != nil {
				break
			}
			reply = append(reply, b[0])
			if b[0] == 'R' {
				break
			}
		}
		term.Restore(os.Stdin.Fd(), old)
		fmt.Printf("\x1b[?1h\x1b[?2004h\x1b[>1u\x1b[?1002h\x1b[?1006h\x1b[1;1Hreply=%s\x1b[5;1H", strings.Trim(string(reply), "\x1b[R"))
		reportResizes("winch")
	case "raw-sleep": // put the terminal in raw mode, like a full-screen program, and never read
		term.MakeRaw(os.Stdin.Fd())
		fmt.Print("raw\r\n")
		sleepForever()
	case "termenv": // report the terminal variables
		fmt.Printf("TERM=%s COLORTERM=%s\n", os.Getenv("TERM"), os.Getenv("COLORTERM"))
		sleepForever()
	case "env":
		wd, _ := os.Getwd()
		fmt.Println("var=" + os.Getenv("DD_TEST_VAR"))
		fmt.Println("dir=" + wd)
		fmt.Println("pwd=" + os.Getenv("PWD"))
	default:
		fmt.Fprintln(os.Stderr, "unknown helper mode", mode)
		os.Exit(2)
	}
}

func reportResizes(label string) {
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, syscall.SIGWINCH)
	for range ch {
		w, h, _ := term.GetSize(os.Stdin.Fd())
		fmt.Printf("%s %dx%d\r\n", label, w, h)
	}
}

func sleepForever() {
	for {
		time.Sleep(time.Hour)
	}
}

// testOptions uses short timeouts so tests run quickly.
func testOptions(t *testing.T) Options {
	return Options{
		LogDir:    t.TempDir(),
		StopGrace: 500 * time.Millisecond,
		KillWait:  3 * time.Second,
		WaitDelay: 300 * time.Millisecond,
	}
}

func newSupervisor(t *testing.T, opts Options) *Supervisor {
	t.Helper()
	s := New(opts)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Errorf("Shutdown: %v", err)
		}
	})
	return s
}

func helperSpec(t *testing.T, name, mode string, args ...string) app.LaunchSpec {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return app.LaunchSpec{
		Project:    "proj",
		Workspace:  "ws",
		Process:    name,
		Mode:       domain.ModeManaged,
		Executable: exe,
		Args:       args,
		Dir:        t.TempDir(),
		Env:        map[string]string{helperEnv: mode},
	}
}

func mustStart(t *testing.T, s *Supervisor, spec app.LaunchSpec) domain.ProcessID {
	t.Helper()
	id, err := s.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("Start(%s): %v", spec.Process, err)
	}
	return id
}

// waitFor polls until cond is true or the deadline passes.
func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitFinished(t *testing.T, s *Supervisor, id domain.ProcessID) domain.ProcessStatus {
	t.Helper()
	var st domain.ProcessStatus
	waitFor(t, string(id)+" to finish", 10*time.Second, func() bool {
		var err error
		st, err = s.Status(id)
		return err == nil && st.State.Terminal()
	})
	return st
}

func waitOutput(t *testing.T, s *Supervisor, id domain.ProcessID, text string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%s to print %q", id, text), 10*time.Second, func() bool {
		lines, _ := s.Logs(id, -1)
		for _, l := range lines {
			if strings.Contains(l.Text, text) {
				return true
			}
		}
		return false
	})
}

// readPID reads the grandchild PID written by the "spawn" helper and makes
// sure the grandchild is killed if the test leaves it running. It only
// signals the PID while it still runs this test binary, so an unrelated
// process that reused the PID is never touched.
func readPID(t *testing.T, path string) int {
	t.Helper()
	var data []byte
	waitFor(t, "pid file", 10*time.Second, func() bool {
		var err error
		data, err = os.ReadFile(path)
		return err == nil && len(data) > 0
	})
	pid, err := strconv.Atoi(string(data))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if isOurHelper(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return pid
}

func isOurHelper(pid int) bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	first, _, _ := bytes.Cut(cmdline, []byte{0})
	return string(first) == exe
}

func processGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func pidFile(t *testing.T) string {
	return filepath.Join(t.TempDir(), "grandchild.pid")
}
