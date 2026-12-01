package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

type sessionLog struct {
	mu   sync.Mutex
	recs []domain.AgentSessionRecord
}

func (s *sessionLog) SaveAgentSession(_ context.Context, r domain.AgentSessionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs = append(s.recs, r)
	return nil
}

// leftBehind starts a helper in a process group of its own, as the
// supervisor does, standing for a process a crashed daemon left running.
func leftBehind(t *testing.T) (*exec.Cmd, uint64) {
	t.Helper()
	exe, _ := os.Executable()
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), helperEnv+"=serve")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	})
	start, err := processStart(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return cmd, start
}

func TestRegistryFindsAndStopsOrphans(t *testing.T) {
	cmd, start := leftBehind(t)
	pid := cmd.Process.Pid
	self, _ := processStart(os.Getpid())
	path := filepath.Join(t.TempDir(), "x.runs.json")
	agent := &domain.AgentSessionRecord{ProviderSessionID: "s1", AgentID: "app/dev/claude#1", Agent: "claude", State: domain.AgentWorking}
	recs := []runRecord{
		{ID: "app/dev/web#1", PID: pid, Start: start},
		{ID: "app/dev/claude#1", PID: os.Getpid(), Start: self + 1, Agent: agent}, // PID reused by another process
		{ID: "app/dev/gone#1", PID: 1 << 30, Start: 5},
	}
	data, _ := json.Marshal(recs)
	os.WriteFile(path, data, 0o600)

	if got := LeftRunning(path); len(got) != 1 || got[0].ID != "app/dev/web#1" || got[0].PID != pid {
		t.Fatalf("LeftRunning = %+v", got)
	}
	sessions := &sessionLog{}
	reg, err := OpenRegistry(context.Background(), path, sessions)
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.Orphans(); len(got) != 1 || got[0].ID != "app/dev/web#1" {
		t.Errorf("Orphans = %+v", got)
	}
	if len(sessions.recs) != 1 || sessions.recs[0].State != domain.AgentUnknown || sessions.recs[0].FinishedAt.IsZero() {
		t.Errorf("agent session recorded as %+v", sessions.recs)
	}
	if left := readRecords(path); len(left) != 1 || left[0].PID != pid {
		t.Errorf("registry after opening = %+v", left)
	}

	// The running processes are recorded after the orphans.
	reg.Record([]domain.ProcessStatus{{ID: "app/dev/self#1", PID: os.Getpid(), State: domain.StateRunning}}, nil)
	if left := readRecords(path); len(left) != 2 || left[1].Start != self {
		t.Errorf("registry after Record = %+v", left)
	}

	stopped, err := reg.StopOrphans(context.Background())
	if err != nil || len(stopped) != 1 {
		t.Fatalf("StopOrphans = %+v, %v", stopped, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(reg.Orphans()) != 0 {
		t.Errorf("Orphans after stopping = %+v", reg.Orphans())
	}
	if left := readRecords(path); len(left) != 1 || left[0].ID != "app/dev/self#1" {
		t.Errorf("registry after stopping = %+v", left)
	}
}

func TestProcessStart(t *testing.T) {
	a, err := processStart(os.Getpid())
	if err != nil || a == 0 {
		t.Fatalf("processStart(self) = %d, %v", a, err)
	}
	if b, _ := processStart(os.Getpid()); b != a {
		t.Errorf("start time changed: %d, %d", a, b)
	}
	if _, err := processStart(1 << 30); err == nil {
		t.Error("no error for a missing process")
	}
}
