package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// The run registry lets a daemon find what a previous one left running.
// A daemon that dies without stopping its children (SIGKILL, a crash)
// leaves them running in their own process groups, and no new daemon can
// adopt them: their terminals are gone. So the daemon records every running
// process with its start time, which, with the PID, identifies it: a PID
// reused by another process never has the same start time.

// RegistryPath is where the daemon for a socket records its runs, in dir
// (the state directory).
func RegistryPath(dir, socketPath string) string {
	return filepath.Join(dir, strings.TrimSuffix(filepath.Base(socketPath), ".sock")+".runs.json")
}

type runRecord struct {
	ID    domain.ProcessID `json:"id"`
	PID   int              `json:"pid"`
	Start uint64           `json:"start"` // process start time, in clock ticks since boot
	// Agent is the session the run carried, recorded as unknown when it is
	// found left behind.
	Agent *domain.AgentSessionRecord `json:"agent,omitempty"`
}

// orphanStopGrace is how long a left-behind process group gets to stop
// after SIGTERM before SIGKILL.
const orphanStopGrace = 10 * time.Second

// Registry records a daemon's runs, and holds what a previous one left.
type Registry struct {
	path    string
	mu      sync.Mutex
	orphans []runRecord
	last    []byte
}

// OpenRegistry reads what a previous daemon recorded. Runs still alive are
// kept as orphans; agent sessions found there are recorded as unknown in
// sessions (which may be nil). Only the orphans are written back.
func OpenRegistry(ctx context.Context, path string, sessions app.AgentSessionStore) (*Registry, error) {
	r := &Registry{path: path}
	for _, rec := range readRecords(path) {
		if rec.Agent != nil && sessions != nil {
			a := *rec.Agent
			a.State = domain.AgentUnknown
			if a.FinishedAt.IsZero() {
				a.FinishedAt = time.Now()
			}
			sessions.SaveAgentSession(ctx, a)
		}
		if alive(rec) {
			r.orphans = append(r.orphans, rec)
		}
	}
	return r, r.write(nil)
}

func readRecords(path string) []runRecord {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var recs []runRecord
	json.Unmarshal(data, &recs)
	return recs
}

// alive reports whether the recorded process still runs: the same PID with
// the same start time.
func alive(rec runRecord) bool {
	if rec.PID <= 0 || rec.Start == 0 {
		return false
	}
	start, err := processStart(rec.PID)
	return err == nil && start == rec.Start
}

// Orphans lists the runs a previous daemon left running.
func (r *Registry) Orphans() []Orphan {
	r.mu.Lock()
	defer r.mu.Unlock()
	return toOrphans(r.orphans)
}

func toOrphans(recs []runRecord) []Orphan {
	var out []Orphan
	for _, rec := range recs {
		out = append(out, Orphan{ID: rec.ID, PID: rec.PID})
	}
	return out
}

// Follow records ws's running processes until ctx is done: at every state
// change and every second (agent sessions are known shortly after their
// process starts).
func (r *Registry) Follow(ctx context.Context, ws *app.WorkspaceService) {
	sub := ws.Subscribe(256)
	defer sub.Close()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		r.Record(ws.Processes(), ws.Agents())
		select {
		case <-ctx.Done():
			return
		case _, ok := <-sub.Events():
			if !ok {
				return
			}
		case <-tick.C:
		}
	}
}

// Record writes the running processes, with the agent sessions they carry,
// after the orphans.
func (r *Registry) Record(procs []domain.ProcessStatus, agents []domain.AgentStatus) {
	var recs []runRecord
	for _, st := range procs {
		if st.State.Terminal() || st.PID <= 0 {
			continue
		}
		start, err := processStart(st.PID)
		if err != nil {
			continue
		}
		rec := runRecord{ID: st.ID, PID: st.PID, Start: start}
		for _, a := range agents {
			if a.ProcessID == st.ID {
				rec.Agent = &domain.AgentSessionRecord{ProviderSessionID: a.ProviderSessionID, AgentID: a.ID, Provider: a.Provider,
					Project: a.Project, Workspace: a.Workspace, Agent: a.Agent, TaskID: a.TaskID, StartedAt: a.StartedAt, State: a.State}
			}
		}
		recs = append(recs, rec)
	}
	r.write(recs)
}

func (r *Registry) write(running []runRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	data, err := json.Marshal(append(slices.Clone(r.orphans), running...))
	if err != nil {
		return err
	}
	if bytes.Equal(data, r.last) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, r.path); err != nil {
		return err
	}
	r.last = data
	return nil
}

// StopOrphans stops the process groups a previous daemon left running, as
// the supervisor would (SIGTERM, then SIGKILL), and forgets them.
func (r *Registry) StopOrphans(ctx context.Context) ([]Orphan, error) {
	r.mu.Lock()
	orphans := slices.Clone(r.orphans)
	r.mu.Unlock()
	var stopped []runRecord
	var errs []error
	for _, rec := range orphans {
		if err := stopGroup(ctx, rec); err != nil {
			errs = append(errs, fmt.Errorf("%s (pid %d): %w", rec.ID, rec.PID, err))
			continue
		}
		stopped = append(stopped, rec)
	}
	r.mu.Lock()
	r.orphans = slices.DeleteFunc(r.orphans, func(rec runRecord) bool { return slices.Contains(stopped, rec) })
	last := r.last
	r.mu.Unlock()
	// Keep the running entries the daemon wrote last.
	var running []runRecord
	json.Unmarshal(last, &running)
	running = slices.DeleteFunc(running, func(rec runRecord) bool {
		return slices.ContainsFunc(orphans, func(o runRecord) bool { return o.ID == rec.ID && o.PID == rec.PID })
	})
	return toOrphans(stopped), errors.Join(append(errs, r.write(running))...)
}

// stopGroup signals a left-behind process group, checking before every
// signal that its leader is still the recorded process. Londok starts
// every process as a group leader, so its group ID is its PID.
func stopGroup(ctx context.Context, rec runRecord) error {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		if !alive(rec) {
			return nil
		}
		if err := syscall.Kill(-rec.PID, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		deadline := time.Now().Add(orphanStopGrace)
		for alive(rec) && time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	if alive(rec) {
		return errors.New("still running after SIGKILL")
	}
	return nil
}

// LeftRunning lists what the registry at path records as still running,
// without a daemon: after a daemon ended without stopping its processes,
// these are left behind.
func LeftRunning(path string) []Orphan {
	var out []Orphan
	for _, rec := range readRecords(path) {
		if alive(rec) {
			out = append(out, Orphan{ID: rec.ID, PID: rec.PID})
		}
	}
	return out
}
