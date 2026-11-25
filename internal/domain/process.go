package domain

import (
	"fmt"
	"time"
)

// ProcessID identifies one run of a process definition while DevDock is
// running, in the form "project/workspace/process#run".
type ProcessID string

// NewProcessID returns the ID for the given run of a process definition.
func NewProcessID(project, workspace, process string, run int) ProcessID {
	return ProcessID(fmt.Sprintf("%s/%s/%s#%d", project, workspace, process, run))
}

// ProcessState is the lifecycle state of an OS process started by DevDock.
// It says nothing about agent or task state.
type ProcessState string

const (
	// StateStarting: the process is being launched.
	StateStarting ProcessState = "starting"
	// StateRunning: the process was launched and has not exited.
	StateRunning ProcessState = "running"
	// StateStopping: DevDock asked the process to stop and is waiting for it.
	StateStopping ProcessState = "stopping"
	// StateExited: the process exited with code 0, or exited after DevDock
	// asked it to stop (whatever its exit code).
	StateExited ProcessState = "exited"
	// StateFailed: the process could not be launched, or exited with a
	// non-zero code or a signal without being asked to stop.
	StateFailed ProcessState = "failed"
	// StateUnknown: DevDock could not confirm that the process stopped.
	StateUnknown ProcessState = "unknown"
)

// Terminal reports whether s is a final state.
func (s ProcessState) Terminal() bool {
	return s == StateExited || s == StateFailed
}

var processTransitions = map[ProcessState][]ProcessState{
	StateStarting: {StateRunning, StateFailed},
	StateRunning:  {StateStopping, StateExited, StateFailed},
	StateStopping: {StateExited, StateUnknown},
	// A process whose stop could not be confirmed may still exit later.
	StateUnknown: {StateExited, StateFailed},
}

// CanTransition reports whether a process may move from one state to another.
func CanTransition(from, to ProcessState) bool {
	for _, next := range processTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

// ProcessStatus is a point-in-time snapshot of a process run. It is plain data
// and contains no OS handles.
type ProcessStatus struct {
	ID        ProcessID
	Project   string
	Workspace string
	Process   string
	Run       int
	Mode      Mode

	State ProcessState
	// PID is the OS process ID. It identifies the process only while DevDock
	// owns it; it is never used to find the process again later.
	PID        int
	StartedAt  time.Time
	FinishedAt time.Time
	// ExitCode is set when the process exited normally.
	ExitCode *int
	// Signal names the signal that terminated the process, if any.
	Signal string
	// StopRequested is true once DevDock has asked the process to stop.
	StopRequested bool
	// Err describes a launch failure or an unconfirmed stop.
	Err string

	// LogPath is the log file for this run, if file logging is enabled.
	LogPath string
	// LogErr describes a log file failure. Output is still kept in memory.
	LogErr string

	// Attached is true while a user is attached to an interactive process.
	Attached bool
}

// TerminalSize is the size of a terminal in character cells.
type TerminalSize struct {
	Cols int
	Rows int
}

// DefaultTerminalSize is used when no terminal size is known.
var DefaultTerminalSize = TerminalSize{Cols: 80, Rows: 24}

// Valid reports whether both dimensions are positive and fit a terminal
// window-size ioctl.
func (s TerminalSize) Valid() bool {
	return s.Cols > 0 && s.Rows > 0 && s.Cols <= 0xffff && s.Rows <= 0xffff
}

// LogStream identifies the output stream a log line came from.
type LogStream string

const (
	StreamStdout LogStream = "stdout"
	StreamStderr LogStream = "stderr"
)

// LogLine is one line of process output, without its trailing newline.
type LogLine struct {
	Time   time.Time
	Stream LogStream
	Text   string
}

// EventType identifies the kind of a ProcessEvent.
type EventType string

const (
	// EventState carries a new process status.
	EventState EventType = "state"
	// EventOutput carries one line of process output.
	EventOutput EventType = "output"
	// EventLagged reports that events were dropped because the subscriber
	// fell behind. Subscribers should re-read current statuses.
	EventLagged EventType = "lagged"
)

// ProcessEvent is published by the process supervisor.
type ProcessEvent struct {
	// Seq increases with every published event. Lagged events have Seq 0.
	Seq  uint64
	Type EventType
	ID   ProcessID
	// Status is set for EventState.
	Status ProcessStatus
	// Line is set for EventOutput.
	Line LogLine
	// Dropped is set for EventLagged.
	Dropped int
}

// ResourceUsage is how much a process and its children use, measured over
// the time since the previous measurement.
type ResourceUsage struct {
	// CPUPercent is the share of one CPU core, so it can exceed 100; it is
	// negative when there is no previous measurement to compare with.
	CPUPercent  float64
	MemoryBytes uint64
}
