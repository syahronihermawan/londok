package cli

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helloEmsah/devdock/internal/daemon"
)

// The test binary doubles as the processes started by `workspace start`.
const helperEnv = "DEVDOCK_CLI_HELPER"

func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "claude":
		runFakeClaude()
	case "opencode":
		runFakeOpencode()
	}
	// Helpers are started by devdock and inherit mainEnv, so check them first.
	switch os.Getenv(helperEnv) {
	case "":
		if os.Getenv(mainEnv) != "" {
			runMain()
		}
		os.Exit(runTests(m))
	case "tty":
		runTTYHelper()
	case "olddaemon":
		runOldDaemon()
	case "serve":
		fmt.Println("ready")
		for {
			time.Sleep(time.Hour)
		}
	case "once":
		fmt.Println("done")
		os.Exit(0)
	case "listen": // open LISTEN_PORT after a moment, like a database
		time.Sleep(200 * time.Millisecond)
		l, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("LISTEN_PORT"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer l.Close()
		fmt.Println("accepting connections")
		for {
			time.Sleep(time.Hour)
		}
	case "crash-once": // fail on the first run only, using a marker file
		if _, err := os.Stat(os.Getenv("MARKER")); err != nil {
			os.WriteFile(os.Getenv("MARKER"), nil, 0o600)
			fmt.Println("crashing")
			os.Exit(3)
		}
		fmt.Println("ready")
		for {
			time.Sleep(time.Hour)
		}
	case "fail":
		fmt.Fprintln(os.Stderr, "boom")
		os.Exit(1)
	case "pwd": // record the working directory
		wd, _ := os.Getwd()
		os.WriteFile(os.Getenv("PWD_OUT"), []byte(wd), 0o600)
		os.Exit(0)
	}
	os.Exit(2)
}

// runTests runs the tests with DevDock's config, state, and data locations
// pointed at a temporary directory, so no test can read or write the
// developer's own files. Tests that need specific locations set them.
func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "devdock-cli-test-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR"} {
		os.Setenv(v, filepath.Join(dir, v))
	}
	os.Unsetenv("DEVDOCK_CONFIG")
	// Commands start the DevDock daemon by running this executable: it then
	// runs DevDock (mainEnv), and exits soon once nothing runs. Daemons
	// still running at the end are stopped.
	os.Setenv(mainEnv, "1")
	os.Setenv("DEVDOCK_DAEMON_IDLE", "2s")
	defer stopTestDaemons(filepath.Join(dir, "XDG_RUNTIME_DIR", "devdock"))
	// Git commands must not use the developer's Git configuration.
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "Test", "GIT_AUTHOR_EMAIL": "test@example.com",
		"GIT_COMMITTER_NAME": "Test", "GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		os.Setenv(k, v)
	}
	return m.Run()
}

// syncBuffer is a bytes.Buffer safe for the concurrent writes and reads that
// happen while a workspace is running.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type helperProc struct {
	name, mode, extra string
}

// writeWorkspaceConfig writes a config with one workspace "app/dev" whose
// processes run this test binary in the given helper modes.
func writeWorkspaceConfig(t *testing.T, procs ...helperProc) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	var b strings.Builder
	fmt.Fprintf(&b, "version: 1\nprojects:\n  - name: app\n    path: %s\n    workspaces:\n      - name: dev\n        processes:\n", dir)
	for _, p := range procs {
		fmt.Fprintf(&b, "          - name: %s\n            mode: managed\n            executable: %s\n            env: {%s: %s}\n%s",
			p.name, exe, helperEnv, p.mode, p.extra)
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	return path
}

type runResult struct {
	code        int
	out, errOut string
}

// startWorkspace runs `workspace start app dev` and cancels it, as Ctrl-C
// would, once stdout contains every string in waitFor and, unless
// duringStartup, the workspace has finished starting. With no waitFor the
// command must finish on its own.
func startWorkspace(t *testing.T, cfg string, waitFor ...string) runResult {
	return runWorkspaceStart(t, cfg, false, waitFor...)
}

func runWorkspaceStart(t *testing.T, cfg string, duringStartup bool, waitFor ...string) runResult {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errOut syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- Execute(ctx, []string{"--config", cfg, "workspace", "start", "app", "dev"}, &out, &errOut)
	}()

	if len(waitFor) > 0 {
		deadline := time.Now().Add(10 * time.Second)
		for !containsAll(out.String(), waitFor) || (!duringStartup && !strings.Contains(errOut.String(), "press Ctrl-C to stop")) {
			select {
			case code := <-done:
				t.Fatalf("command exited early with %d\nstdout:\n%s\nstderr:\n%s", code, out.String(), errOut.String())
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %q\nstdout:\n%s", waitFor, out.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}

	select {
	case code := <-done:
		return runResult{code, out.String(), errOut.String()}
	case <-time.After(30 * time.Second):
		t.Fatalf("command did not exit\nstdout:\n%s", out.String())
		return runResult{}
	}
}

func containsAll(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Count(s, sub) == 0 {
			return false
		}
	}
	return true
}

func TestWorkspaceStartAndInterrupt(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"}, helperProc{name: "api-server", mode: "serve"})
	res := startWorkspace(t, cfg, "web        | ready", "api-server | ready")

	if res.code != ExitOK {
		t.Fatalf("code = %d, want 0\nstdout:\n%s\nstderr:\n%s", res.code, res.out, res.errOut)
	}
	for _, want := range []string{
		"devdock    | web: running (pid ",
		"devdock    | web: stopping",
		"devdock    | web: exited (terminated by signal: terminated)",
		"devdock    | api-server: exited",
	} {
		if !strings.Contains(res.out, want) {
			t.Errorf("stdout missing %q:\n%s", want, res.out)
		}
	}
	if !strings.Contains(res.errOut, "press Ctrl-C to stop") || !strings.Contains(res.errOut, "devdock: stopping") {
		t.Errorf("stderr:\n%s", res.errOut)
	}
	// Stopped in reverse start order.
	if strings.Index(res.out, "api-server: stopping") > strings.Index(res.out, "web: stopping") {
		t.Errorf("api-server should stop before web:\n%s", res.out)
	}

	logs, _ := filepath.Glob(filepath.Join(os.Getenv("XDG_STATE_HOME"), "devdock", "logs", "app", "dev", "web", "*.log"))
	if len(logs) != 1 {
		t.Fatalf("log files = %v, want 1", logs)
	}
	if data, _ := os.ReadFile(logs[0]); !strings.Contains(string(data), "stdout ready") {
		t.Errorf("log file content:\n%s", data)
	}
}

func TestWorkspaceStartInterruptedDuringStartup(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"})
	// "ready" appears well within the one-second startup grace period.
	res := runWorkspaceStart(t, cfg, true, "web     | ready")
	if res.code != ExitFailure {
		t.Fatalf("code = %d, want 1\nstderr:\n%s", res.code, res.errOut)
	}
	for _, want := range []string{"start of app/dev interrupted: context canceled", "app/dev/web#1: stopped"} {
		if !strings.Contains(res.errOut, want) {
			t.Errorf("stderr missing %q:\n%s", want, res.errOut)
		}
	}
}

func TestWorkspaceStartOneShotFinishes(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "job", mode: "once"})
	res := startWorkspace(t, cfg)
	if res.code != ExitOK || !strings.Contains(res.out, "job     | done") || !strings.Contains(res.out, "job: exited (exited with code 0)") {
		t.Fatalf("code=%d\nstdout:\n%s\nstderr:\n%s", res.code, res.out, res.errOut)
	}
}

func TestWorkspaceStartRollsBack(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"}, helperProc{name: "broken", mode: "fail"})
	res := startWorkspace(t, cfg)
	if res.code != ExitFailure {
		t.Fatalf("code = %d, want 1\nstderr:\n%s", res.code, res.errOut)
	}
	for _, want := range []string{"start of app/dev failed", "broken: exited with code 1", "app/dev/web#1: stopped"} {
		if !strings.Contains(res.errOut, want) {
			t.Errorf("stderr missing %q:\n%s", want, res.errOut)
		}
	}
	if !strings.Contains(res.out, "broken  | boom") {
		t.Errorf("stdout missing process output:\n%s", res.out)
	}
}

func TestWorkspaceStartNothingToStart(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "job", mode: "once", extra: "            auto_start: false\n"})
	res := startWorkspace(t, cfg)
	if res.code != ExitOK || !strings.Contains(res.errOut, "nothing to start") {
		t.Fatalf("code=%d stderr:\n%s", res.code, res.errOut)
	}
}

func TestWorkspaceStartPreflight(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	src := fmt.Sprintf(`version: 1
projects:
  - name: app
    path: %s
    workspaces:
      - name: dev
        processes:
          - name: shell
            mode: interactive
            executable: bash
          - name: gone
            mode: managed
            executable: ./missing
`, dir)
	if err := os.WriteFile(cfg, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	res := startWorkspace(t, cfg)
	if res.code != ExitFailure {
		t.Fatalf("code = %d, want 1", res.code)
	}
	for _, want := range []string{"skipped shell: interactive processes and agents need the TUI", "nothing was started", "gone: executable: " + filepath.Join(dir, "missing") + " does not exist"} {
		if !strings.Contains(res.errOut, want) {
			t.Errorf("stderr missing %q:\n%s", want, res.errOut)
		}
	}
}

func TestWorkspaceStartUnknownWorkspace(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"})
	code, _, errOut := run(t, "--config", cfg, "workspace", "start", "app", "nope")
	if code != ExitFailure || !strings.Contains(errOut, `workspace "nope" in project "app": not found`) {
		t.Fatalf("code=%d stderr=%q", code, errOut)
	}
}

func TestOutputTextStripsColorsForFiles(t *testing.T) {
	var buf bytes.Buffer
	if got := outputText(&buf, "\x1b[32mok\x1b[0m"); got != "ok" {
		t.Errorf("buffer: %q", got)
	}
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := outputText(f, "\x1b[32mok\x1b[0m"); got != "ok" {
		t.Errorf("file: %q", got)
	}
}

// TestWorkspaceStartInOrder starts db → api → web, each when the one before
// it is ready, and restarts a process that crashes.
func TestWorkspaceStartInOrder(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	marker := filepath.Join(t.TempDir(), "crashed")
	cfg := writeWorkspaceConfig(t,
		helperProc{name: "web", mode: "serve", extra: "            depends_on: [api]\n"},
		helperProc{name: "api", mode: "crash-once", extra: fmt.Sprintf("            depends_on: [db]\n            ready: {log: ready}\n            restart: on-failure\n")},
		helperProc{name: "db", mode: "listen", extra: fmt.Sprintf("            ready: {port: %d, timeout: 10s}\n", port)},
	)
	src, _ := os.ReadFile(cfg)
	src = []byte(strings.ReplaceAll(string(src), "env: {"+helperEnv+": listen}", fmt.Sprintf("env: {%s: listen, LISTEN_PORT: \"%d\"}", helperEnv, port)))
	src = []byte(strings.ReplaceAll(string(src), "env: {"+helperEnv+": crash-once}", fmt.Sprintf("env: {%s: crash-once, MARKER: %q}", helperEnv, marker)))
	os.WriteFile(cfg, src, 0o600)

	res := startWorkspace(t, cfg, "db      | accepting connections", "api     | crashing", "api     | ready", "web     | ready")
	if res.code != ExitOK {
		t.Fatalf("code %d\nstdout:\n%s\nstderr:\n%s", res.code, res.out, res.errOut)
	}
	// api crashed once and was restarted; web waited for the restarted api.
	db := strings.Index(res.out, "db      | accepting connections")
	crash := strings.Index(res.out, "api     | crashing")
	apiReady := strings.Index(res.out, "api     | ready")
	web := strings.Index(res.out, "web     | ready")
	if !(db < crash && crash < apiReady && apiReady < web) {
		t.Errorf("order is wrong:\n%s", res.out)
	}
	if !strings.Contains(res.out, "api: running (pid ") || strings.Count(res.out, "api: running (pid ") != 2 {
		t.Errorf("api was not restarted once:\n%s", res.out)
	}
}

// stopTestDaemons stops the daemons tests left running, with their processes.
func stopTestDaemons(dir string) {
	socks, _ := filepath.Glob(filepath.Join(dir, "*.sock"))
	for _, sock := range socks {
		c, err := daemon.Dial(sock, currentVersion())
		if err != nil {
			continue
		}
		c.StopDaemon()
		c.Close()
	}
	deadline := time.Now().Add(shutdownTimeout)
	for _, sock := range socks {
		for time.Now().Before(deadline) {
			c, err := daemon.Dial(sock, currentVersion())
			if err != nil {
				break
			}
			c.Close()
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func TestTrueColor(t *testing.T) {
	for colorterm, want := range map[string]bool{"truecolor": true, "24bit": true, "": false, "256": false} {
		if got := trueColor(colorterm); got != want {
			t.Errorf("trueColor(%q) = %v", colorterm, got)
		}
	}
}
