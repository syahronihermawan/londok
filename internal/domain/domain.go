// Package domain defines DevDock's core concepts and their invariants.
//
// It must not depend on CLI, TUI, configuration encoding, process execution,
// PTY, agent providers, Git, or storage implementations.
package domain

import (
	"fmt"
	"regexp"
	"time"
)

// namePattern constrains project, workspace, and process names. Names are used
// as CLI arguments and may later become filesystem path segments, so they are
// restricted to a conservative character set.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidateName reports whether name is a valid project, workspace, or process name.
func ValidateName(name string) error {
	if name == "" {
		return fmt.Errorf("name is required")
	}
	if !namePattern.MatchString(name) {
		return fmt.Errorf("invalid name %q: must match %s (lowercase letters, digits, '.', '_', '-'; max 63 characters; starting with a letter or digit)", name, namePattern)
	}
	return nil
}

// Mode selects how a process is executed.
type Mode string

const (
	// ModeManaged runs a process with stdout/stderr captured through pipes.
	ModeManaged Mode = "managed"
	// ModeInteractive runs a process attached to a PTY so a user can attach to it.
	ModeInteractive Mode = "interactive"
	// ModeHeadless runs an agent without a terminal on one prompt, with
	// permissions decided in advance. It applies to agents only.
	ModeHeadless Mode = "headless"
)

// ParseMode converts s into a Mode, rejecting unsupported values.
func ParseMode(s string) (Mode, error) {
	switch m := Mode(s); m {
	case ModeManaged, ModeInteractive:
		return m, nil
	case "":
		return "", fmt.Errorf("mode is required (expected %q or %q)", ModeManaged, ModeInteractive)
	default:
		return "", fmt.Errorf("unsupported mode %q (expected %q or %q)", s, ModeManaged, ModeInteractive)
	}
}

// Project is a registered local codebase. Projects are identified by name.
type Project struct {
	Name string
	// RootPath is an absolute, cleaned path. Its existence is checked before
	// launch, not when the project is defined.
	RootPath   string
	Workspaces []Workspace
}

// Workspace returns the workspace with the given name.
func (p Project) Workspace(name string) (Workspace, bool) {
	for _, w := range p.Workspaces {
		if w.Name == name {
			return w, true
		}
	}
	return Workspace{}, false
}

// Workspace is a named group of process definitions within a project. It is
// configuration, not a running process or terminal.
type Workspace struct {
	Name      string
	Processes []ProcessDefinition
	Agents    []AgentDefinition
}

// Agent returns the agent definition with the given name.
func (w Workspace) Agent(name string) (AgentDefinition, bool) {
	for _, a := range w.Agents {
		if a.Name == name {
			return a, true
		}
	}
	return AgentDefinition{}, false
}

// ProcessDefinition describes a command DevDock can run. It is never a shell
// command string: Executable and Args are passed to the OS as-is.
type ProcessDefinition struct {
	Name       string
	Executable string
	Args       []string
	// WorkingDir is an absolute, cleaned path. It may lie outside the project
	// root; it must exist and be a directory before the process is launched.
	WorkingDir string
	// Env holds overrides applied on top of the inherited environment.
	Env       map[string]string
	Mode      Mode
	AutoStart bool
	// NoColor stops DevDock from asking a managed process for colored
	// output (FORCE_COLOR, CLICOLOR_FORCE), for programs that misbehave.
	NoColor bool
	// DependsOn names processes of the same workspace that must be ready
	// before this one starts.
	DependsOn []string
	// Ready tells when the process is ready; zero means once it has run
	// for the startup grace period.
	Ready ReadyCheck
	// Restart says when a managed process is started again after it ends.
	Restart RestartPolicy
}

// ReadyCheck tells when a process is ready to be depended on. At most one
// of Port, HTTP, and Log is set.
type ReadyCheck struct {
	// Port is ready once a TCP connection to it on localhost succeeds.
	Port int
	// HTTP is ready once a GET of the URL answers with a 2xx status.
	HTTP string
	// Log is ready once a line of the process's output contains it.
	Log string
	// Timeout bounds the wait; zero means DefaultReadyTimeout.
	Timeout time.Duration
}

// DefaultReadyTimeout is how long a ready check waits by default.
const DefaultReadyTimeout = 30 * time.Second

// IsZero reports whether no check is set.
func (c ReadyCheck) IsZero() bool { return c.Port == 0 && c.HTTP == "" && c.Log == "" }

// Wait returns the check's timeout.
func (c ReadyCheck) Wait() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultReadyTimeout
}

// String describes the check as the process form writes it.
func (c ReadyCheck) String() string {
	switch {
	case c.Port != 0:
		return fmt.Sprintf("port %d", c.Port)
	case c.HTTP != "":
		return "http " + c.HTTP
	case c.Log != "":
		return "log " + c.Log
	}
	return ""
}

// RestartPolicy says when a process is started again after it ends. A
// process that was asked to stop is never restarted.
type RestartPolicy string

const (
	RestartNever     RestartPolicy = ""
	RestartOnFailure RestartPolicy = "on-failure"
	RestartAlways    RestartPolicy = "always"
)

// RunReadiness is whether a run is ready to be depended on. It is tracked
// apart from the process state: a running process may not be ready yet.
type RunReadiness string

const (
	RunNotScheduled RunReadiness = ""         // not started by the scheduler
	RunWaiting      RunReadiness = "waiting"  // its dependencies are not ready
	RunChecking     RunReadiness = "checking" // started; its check has not passed
	RunReady        RunReadiness = "ready"
	RunTimedOut     RunReadiness = "timed out" // its check did not pass in time
)

// ProcessRuntime is what DevDock does around a process beyond running it:
// waiting for dependencies, checking readiness, and restarting.
type ProcessRuntime struct {
	Readiness RunReadiness
	// WaitingFor lists the dependencies that are not ready.
	WaitingFor []string
	// Restarts counts the automatic restarts in the current window.
	Restarts int
	// RestartAt is when the next restart is due; zero if none is.
	RestartAt time.Time
	// GaveUp is set once restarts stopped because the process kept failing.
	GaveUp bool
	// Reason explains the latest readiness or restart decision.
	Reason string
}
