// Package daemon serves a WorkspaceService over a Unix socket, and is a
// client of it, so processes and agent sessions outlive the TUI (ADR-026).
//
// Every connection starts with a hello line from the client and a welcome
// line from the server, both JSON. Then, by kind:
//   - control: request and response lines, matched by ID; a request
//     {"cancel":N} cancels request N;
//   - events: the server sends process events, one per line;
//   - attach: frames both ways carrying terminal bytes and resizes.
package daemon

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// ProtocolVersion changes whenever a client and a daemon of different
// versions could misunderstand each other.
const ProtocolVersion = 1

// maxLine bounds one protocol line: a screen, a paste, or a log tail.
const maxLine = 16 << 20

const (
	kindControl = "control"
	kindEvents  = "events"
	kindAttach  = "attach"
)

type hello struct {
	Protocol int    `json:"protocol"`
	Version  string `json:"version"`
	Kind     string `json:"kind"`
	// Buffer is the event queue length (events).
	Buffer int `json:"buffer,omitempty"`
	// ID and Size are the run attached to and the terminal size (attach).
	ID   domain.ProcessID    `json:"id,omitempty"`
	Size domain.TerminalSize `json:"size"`
}

type welcome struct {
	Protocol int        `json:"protocol"`
	Version  string     `json:"version"`
	Error    *wireError `json:"error,omitempty"`
	// Initial is what the attached terminal shows first (attach).
	Initial []byte `json:"initial,omitempty"`
}

type request struct {
	ID     uint64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Cancel uint64          `json:"cancel,omitempty"`
}

type response struct {
	ID     uint64          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *wireError      `json:"error,omitempty"`
}

// frame is one message of an attach connection.
type frame struct {
	Data   []byte               `json:"data,omitempty"`
	Resize *domain.TerminalSize `json:"resize,omitempty"`
	// End is sent by the server when the program's output ends.
	End bool `json:"end,omitempty"`
}

// wireError carries an error with what clients test it for: errors.Is on
// the app and context sentinels, errors.As on *app.DependenciesError.
type wireError struct {
	Code    string   `json:"code,omitempty"`
	Message string   `json:"message"`
	Process string   `json:"process,omitempty"`
	Missing []string `json:"missing,omitempty"`
}

var sentinels = map[string]error{
	"not_found":        app.ErrNotFound,
	"already_running":  app.ErrAlreadyRunning,
	"closed":           app.ErrClosed,
	"not_running":      app.ErrNotRunning,
	"not_interactive":  app.ErrNotInteractive,
	"already_attached": app.ErrAlreadyAttached,
	"detached":         app.ErrDetached,
	"canceled":         context.Canceled,
	"deadline":         context.DeadlineExceeded,
}

const codeDependencies = "dependencies"

func toWire(err error) *wireError {
	if err == nil {
		return nil
	}
	var deps *app.DependenciesError
	if errors.As(err, &deps) {
		return &wireError{Code: codeDependencies, Message: err.Error(), Process: deps.Process, Missing: deps.Missing}
	}
	for code, s := range sentinels {
		if errors.Is(err, s) {
			return &wireError{Code: code, Message: err.Error()}
		}
	}
	return &wireError{Message: err.Error()}
}

func fromWire(w *wireError) error {
	if w == nil {
		return nil
	}
	if w.Code == codeDependencies {
		return &app.DependenciesError{Process: w.Process, Missing: w.Missing}
	}
	return &remoteError{msg: w.Message, sentinel: sentinels[w.Code]}
}

// remoteError is an error returned by the daemon.
type remoteError struct {
	msg      string
	sentinel error
}

func (e *remoteError) Error() string { return e.msg }
func (e *remoteError) Unwrap() error { return e.sentinel }

// Results that hold errors travel with the errors as text.

type problem struct {
	Process string `json:"process"`
	Error   string `json:"error"`
}

type startResult struct {
	Started            []domain.ProcessID `json:"started"`
	Skipped            []string           `json:"skipped"`
	SkippedInteractive []string           `json:"skipped_interactive"`
	Problems           []problem          `json:"problems"`
}

func wireStartResult(r app.StartResult) startResult {
	w := startResult{Started: r.Started, Skipped: r.Skipped, SkippedInteractive: r.SkippedInteractive}
	for _, p := range r.Problems {
		w.Problems = append(w.Problems, problem{p.Process, p.Err.Error()})
	}
	return w
}

func (w startResult) app() app.StartResult {
	r := app.StartResult{Started: w.Started, Skipped: w.Skipped, SkippedInteractive: w.SkippedInteractive}
	for _, p := range w.Problems {
		r.Problems = append(r.Problems, app.ProcessProblem{Process: p.Process, Err: errors.New(p.Error)})
	}
	return r
}

type stopResult struct {
	ID    domain.ProcessID `json:"id"`
	Error string           `json:"error,omitempty"`
}

func wireStopResults(rs []app.StopResult) []stopResult {
	out := make([]stopResult, len(rs))
	for i, r := range rs {
		out[i].ID = r.ID
		if r.Err != nil {
			out[i].Error = r.Err.Error()
		}
	}
	return out
}

func appStopResults(ws []stopResult) []app.StopResult {
	out := make([]app.StopResult, len(ws))
	for i, w := range ws {
		out[i].ID = w.ID
		if w.Error != "" {
			out[i].Err = errors.New(w.Error)
		}
	}
	return out
}

// Info describes a running daemon.
type Info struct {
	Protocol int    `json:"protocol"`
	Version  string `json:"version"`
	PID      int    `json:"pid"`
	Config   string `json:"config"`
	Clients  int    `json:"clients"`
	Running  int    `json:"running"`
	// Orphans are runs a previous daemon left running (crash recovery).
	Orphans []Orphan `json:"orphans,omitempty"`
}

// Orphan is a process a previous daemon started and could not stop.
type Orphan struct {
	ID  domain.ProcessID `json:"id"`
	PID int              `json:"pid"`
}
