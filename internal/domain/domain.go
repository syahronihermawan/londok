// Package domain defines DevDock's core concepts and their invariants.
//
// It must not depend on CLI, TUI, configuration encoding, process execution,
// PTY, agent providers, Git, or storage implementations.
package domain

import (
	"fmt"
	"regexp"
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
}
