package cli

import (
	"errors"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What runs is visible to every devdock invocation, whoever started it:
// a detached workspace keeps running in the daemon, and the CLI lists,
// follows, and stops it.
func TestRuntimeCommands(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"})
	must := func(args ...string) string {
		t.Helper()
		code, out, errOut := run(t, append([]string{"--config", cfg}, args...)...)
		if code != 0 {
			t.Fatalf("%v: code %d\n%s%s", args, code, out, errOut)
		}
		return out + errOut
	}

	if out := must("process", "list"); !strings.Contains(out, "Nothing is running") {
		t.Errorf("list without a daemon:\n%s", out)
	}
	if out := must("daemon", "status"); !strings.Contains(out, "No DevDock daemon is running") {
		t.Errorf("status without a daemon:\n%s", out)
	}

	if out := must("workspace", "start", "app", "dev", "--detach"); !strings.Contains(out, "the DevDock daemon keeps it running") {
		t.Errorf("start --detach:\n%s", out)
	}
	out := must("process", "list")
	m := regexp.MustCompile(`app/dev/web#1\s+running\s+(\d+)\s+up`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("list:\n%s", out)
	}
	pid, _ := strconv.Atoi(m[1])
	if out := must("process", "list", "other"); !strings.Contains(out, "No runs.") {
		t.Errorf("list for another project:\n%s", out)
	}
	if out := must("process", "logs", "app/dev/web"); !strings.Contains(out, "ready") {
		t.Errorf("logs:\n%s", out)
	}
	if out := must("daemon", "status"); !strings.Contains(out, "1 processes running") {
		t.Errorf("status:\n%s", out)
	}

	// The daemon refuses to stop with processes running, unless asked.
	if code, _, errOut := run(t, "--config", cfg, "daemon", "stop"); code == 0 || !strings.Contains(errOut, "pass --yes") {
		t.Errorf("daemon stop without --yes: %d %s", code, errOut)
	}

	if out := must("process", "stop", "app/dev/web"); !strings.Contains(out, "Stopped app/dev/web#1") {
		t.Errorf("stop:\n%s", out)
	}
	if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		t.Errorf("web (pid %d) still running", pid)
	}
	if out := must("process", "stop", "app/dev/web#1"); !strings.Contains(out, "is not running") {
		t.Errorf("stop again:\n%s", out)
	}
	if out := must("workspace", "stop", "app", "dev"); !strings.Contains(out, "Nothing runs in app/dev") {
		t.Errorf("workspace stop:\n%s", out)
	}
	if code, _, errOut := run(t, "--config", cfg, "process", "logs", "app/web"); code != ExitUsage {
		t.Errorf("logs with a bad run: %d %s", code, errOut)
	}

	must("workspace", "start", "app", "dev", "--detach")
	if out := must("workspace", "stop", "app", "dev"); !strings.Contains(out, "Stopped app/dev/web#2") {
		t.Errorf("workspace stop:\n%s", out)
	}
	if out := must("daemon", "stop"); !strings.Contains(out, "Stopped the DevDock daemon") {
		t.Errorf("daemon stop:\n%s", out)
	}
}

// logs -f follows a run until it ends.
func TestProcessLogsFollow(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"})
	if code, out, errOut := run(t, "--config", cfg, "workspace", "start", "app", "dev", "--detach"); code != 0 {
		t.Fatalf("start: %d\n%s%s", code, out, errOut)
	}
	type result struct {
		code     int
		out, err string
	}
	done := make(chan result, 1)
	go func() {
		code, out, errOut := run(t, "--config", cfg, "process", "logs", "-f", "app/dev/web")
		done <- result{code, out, errOut}
	}()
	time.Sleep(500 * time.Millisecond) // let it print and start following
	if code, out, errOut := run(t, "--config", cfg, "process", "stop", "app/dev/web"); code != 0 {
		t.Fatalf("stop: %d\n%s%s", code, out, errOut)
	}
	select {
	case r := <-done:
		if r.code != 0 || strings.Count(r.out, "ready") != 1 || !strings.Contains(r.err, "app/dev/web#1 exited") {
			t.Errorf("logs -f: %d\n%s%s", r.code, r.out, r.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("logs -f did not end with the run")
	}
	run(t, "--config", cfg, "daemon", "stop", "--yes")
}

// A daemon killed without stopping its processes leaves them running; they
// are reported, with or without a daemon, and stopped on request.
func TestDaemonCrashLeavesOrphans(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"})
	must := func(args ...string) string {
		t.Helper()
		code, out, errOut := run(t, append([]string{"--config", cfg}, args...)...)
		if code != 0 {
			t.Fatalf("%v: code %d\n%s%s", args, code, out, errOut)
		}
		return out + errOut
	}
	must("workspace", "start", "app", "dev", "--detach")
	m := regexp.MustCompile(`app/dev/web#1\s+running\s+(\d+)`).FindStringSubmatch(must("process", "list"))
	d := regexp.MustCompile(`\(pid (\d+)\)`).FindStringSubmatch(must("daemon", "status"))
	if m == nil || d == nil {
		t.Fatal("no pids")
	}
	webPID, _ := strconv.Atoi(m[1])
	daemonPID, _ := strconv.Atoi(d[1])
	t.Cleanup(func() { syscall.Kill(-webPID, syscall.SIGKILL) })

	// Give the registry a moment to record web, then crash the daemon.
	time.Sleep(1500 * time.Millisecond)
	syscall.Kill(daemonPID, syscall.SIGKILL)
	for deadline := time.Now().Add(10 * time.Second); !errors.Is(syscall.Kill(daemonPID, 0), syscall.ESRCH); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("daemon did not die")
		}
	}
	if err := syscall.Kill(webPID, 0); err != nil {
		t.Fatalf("web died with the daemon: %v", err)
	}

	orphan := "orphaned: app/dev/web#1 (pid " + strconv.Itoa(webPID) + ")"
	if out := must("process", "list"); !strings.Contains(out, "Nothing is running") || !strings.Contains(out, orphan) {
		t.Errorf("list after the crash:\n%s", out)
	}
	// A new daemon reports it too, and stops it on request.
	must("daemon", "restart", "--yes")
	if out := must("daemon", "status"); !strings.Contains(out, orphan) {
		t.Errorf("status with a new daemon:\n%s", out)
	}
	if out := must("process", "stop", "--orphans"); !strings.Contains(out, "Stopped app/dev/web#1 (pid "+strconv.Itoa(webPID)+")") {
		t.Errorf("stop --orphans:\n%s", out)
	}
	if !errors.Is(syscall.Kill(webPID, 0), syscall.ESRCH) {
		t.Errorf("web (pid %d) still running", webPID)
	}
	if out := must("process", "stop", "--orphans"); !strings.Contains(out, "Nothing was left running") {
		t.Errorf("stop --orphans again:\n%s", out)
	}
	must("daemon", "stop", "--yes")
}

// One multi-agent run at a time among the TUIs of a configuration.
func TestGuardedOrchestrator(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.sock.run.lock")
	a, b := &guardedOrchestrator{path: path}, &guardedOrchestrator{path: path}
	if err := a.BeginRun(); err != nil {
		t.Fatal(err)
	}
	if err := a.BeginRun(); err != nil {
		t.Errorf("a second BeginRun by the same TUI: %v", err)
	}
	if err := b.BeginRun(); err == nil || !strings.Contains(err.Error(), "another DevDock") {
		t.Errorf("another TUI's BeginRun = %v", err)
	}
	a.EndRun()
	if err := b.BeginRun(); err != nil {
		t.Errorf("BeginRun after the other paused: %v", err)
	}
	b.EndRun()
}
