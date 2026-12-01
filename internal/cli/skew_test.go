package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/helloEmsah/devdock/internal/daemon"
)

// runOldDaemon stands in for a daemon of an older DevDock: it holds the
// socket of OLD_SOCKET, refuses every client as a protocol 0 daemon would,
// and exits on SIGTERM.
func runOldDaemon() {
	l, err := daemon.Listen(os.Getenv("OLD_SOCKET"))
	if err != nil {
		os.Exit(2)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				bufio.NewReader(conn).ReadString('\n')
				json.NewEncoder(conn).Encode(map[string]any{"protocol": 0, "version": "v0-old",
					"error": map[string]any{"message": "protocol mismatch"}})
			}()
		}
	}()
	<-stop
	l.Close()
	os.Exit(0)
}

// A daemon of another protocol version cannot be asked anything; daemon
// stop finds it by its socket and stops it, after confirmation.
func TestDaemonOfAnotherVersion(t *testing.T) {
	cfg := writeWorkspaceConfig(t, helperProc{name: "web", mode: "serve"})
	abs, _ := filepath.Abs(cfg)
	sock := daemon.SocketPath(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "devdock"), abs)
	exe, _ := os.Executable()
	old := exec.Command(exe)
	old.Env = append(os.Environ(), helperEnv+"=olddaemon", "OLD_SOCKET="+sock)
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { old.Wait(); close(exited) }() // reaped, so it does not linger as a zombie
	t.Cleanup(func() { old.Process.Kill() })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the old daemon did not listen")
		}
	}

	code, _, errOut := run(t, "--config", cfg, "process", "list")
	if code == 0 || !strings.Contains(errOut, "(v0-old, protocol 0) does not match") || !strings.Contains(errOut, "devdock daemon restart") {
		t.Errorf("process list: %d %s", code, errOut)
	}
	code, _, errOut = run(t, "--config", cfg, "daemon", "stop")
	if code == 0 || !strings.Contains(errOut, "is from another version (v0-old); pass --yes") {
		t.Errorf("stop without --yes: %d %s", code, errOut)
	}
	select {
	case <-exited:
		t.Fatal("stopped without confirmation")
	default:
	}
	code, out, errOut := run(t, "--config", cfg, "daemon", "restart", "--yes")
	if code != 0 || !strings.Contains(out, "Stopped the DevDock daemon of another version (v0-old).") || !strings.Contains(out, "Started the DevDock daemon.") {
		t.Errorf("restart --yes: %d\n%s%s", code, out, errOut)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Error("the old daemon is still running")
	}
	run(t, "--config", cfg, "daemon", "stop", "--yes")
}
