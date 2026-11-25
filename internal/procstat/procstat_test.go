//go:build linux

package procstat

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestParseStat(t *testing.T) {
	line := "4242 (my (odd) proc) S 1 4240 4240 0 -1 4194304 100 0 0 0 30 12 0 0 20 0 1 0 999 12345678 2048 18446744073709551615 0"
	g, ticks, pages, ok := parseStat(line)
	if !ok || g != 4240 || ticks != 42 || pages != 2048 {
		t.Errorf("parseStat = %d %d %d %v", g, ticks, pages, ok)
	}
	if _, _, _, ok := parseStat("garbage"); ok {
		t.Error("garbage parsed")
	}
}

func TestSampleProcessGroup(t *testing.T) {
	// A group leader with a busy child: the child's use counts for the group.
	cmd := exec.Command("sh", "-c", "sh -c 'while :; do :; done' & wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cmd.Wait()
	}()
	s := New()
	pgid := cmd.Process.Pid
	first, err := s.Sample([]int{pgid})
	if err != nil {
		t.Fatal(err)
	}
	if u, ok := first[pgid]; !ok || u.CPUPercent >= 0 || u.MemoryBytes == 0 {
		t.Fatalf("first sample = %+v %v", u, ok)
	}
	time.Sleep(300 * time.Millisecond)
	second, _ := s.Sample([]int{pgid})
	if u := second[pgid]; u.CPUPercent < 20 {
		t.Errorf("busy group CPU = %.1f%%", u.CPUPercent)
	}
	if got, _ := s.Sample([]int{os.Getpid() + 1_000_000}); len(got) != 0 {
		t.Errorf("missing group measured: %v", got)
	}
}
