//go:build linux

package procstat

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/syahronihermawan/londok/internal/domain"
)

// clockTicks is USER_HZ, the unit of CPU times in /proc. It is 100 on every
// Linux platform Go supports.
const clockTicks = 100

// Sampler measures process groups. Londok starts every process as the
// leader of its own group, so a group's ID is its leader's PID, and the
// group includes the children it starts (a dev server under npm, say).
type Sampler struct {
	root string

	mu     sync.Mutex
	prev   map[int]uint64 // CPU ticks per group at prevAt
	prevAt time.Time
}

// New returns a sampler reading /proc.
func New() *Sampler { return &Sampler{root: "/proc", prev: map[int]uint64{}} }

// Sample measures the groups led by the given PIDs. Groups that no longer
// exist are left out.
func (s *Sampler) Sample(groups []int) (map[int]domain.ResourceUsage, error) {
	want := map[int]bool{}
	for _, g := range groups {
		want[g] = true
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	ticks := map[int]uint64{}
	rss := map[int]uint64{}
	page := uint64(os.Getpagesize())
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.root, e.Name(), "stat"))
		if err != nil {
			continue // the process ended while scanning
		}
		group, cpu, pages, ok := parseStat(string(data))
		if !ok || !want[group] {
			continue
		}
		ticks[group] += cpu
		rss[group] += pages * page
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	elapsed := now.Sub(s.prevAt).Seconds()
	out := map[int]domain.ResourceUsage{}
	for g, t := range ticks {
		u := domain.ResourceUsage{CPUPercent: -1, MemoryBytes: rss[g]}
		if p, ok := s.prev[g]; ok && elapsed > 0 && t >= p {
			u.CPUPercent = float64(t-p) / clockTicks / elapsed * 100
		}
		out[g] = u
	}
	s.prev, s.prevAt = ticks, now
	return out, nil
}

// parseStat reads the process group, CPU time (user and system, in clock
// ticks), and resident pages from a /proc/<pid>/stat line. The command name
// in parentheses may contain spaces, so fields are counted after its end.
func parseStat(line string) (group int, ticks, pages uint64, ok bool) {
	i := strings.LastIndexByte(line, ')')
	if i < 0 {
		return 0, 0, 0, false
	}
	f := strings.Fields(line[i+1:])
	// f[0] is field 3 (state): pgrp is field 5, utime 14, stime 15, rss 24.
	if len(f) < 22 {
		return 0, 0, 0, false
	}
	g, err1 := strconv.Atoi(f[2])
	ut, err2 := strconv.ParseUint(f[11], 10, 64)
	st, err3 := strconv.ParseUint(f[12], 10, 64)
	rs, err4 := strconv.ParseInt(f[21], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || rs < 0 {
		return 0, 0, 0, false
	}
	return g, ut + st, uint64(rs), true
}
