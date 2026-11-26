# Product Requirements Document

## 1. Overview

**Product:** DevDock  
**Category:** Local-first terminal-native development workspace and AI coding orchestrator  
**Primary interface:** CLI and interactive TUI  
**Implementation language:** Go

DevDock provides one place to manage multiple software projects, their development processes, and AI coding agents. It starts as a reliable local workspace manager and grows toward controlled multi-agent task orchestration.

## 2. Problem

A developer working across multiple repositories commonly has to manually:
- remember which project processes are running;
- open terminals and start frontend, backend, and supporting commands;
- launch and revisit coding-agent sessions;
- understand which agent is doing what;
- isolate parallel work and reconcile changes.

This creates operational overhead and makes parallel agent work difficult to observe and control.

## 3. Target user

The initial target user is an individual software developer who:
- works across multiple local repositories;
- uses terminal-based development tools;
- runs several long-lived commands such as frontend and backend servers;
- uses one or more AI coding CLI tools;
- wants to retain control over execution and code changes.

The first release is optimized for a single-user local machine, not teams or remote fleets.

## 4. Product vision

DevDock should become a dependable control center for local software development: projects and workspaces are visible, processes are manageable, agents are inspectable, and tasks can eventually be delegated to multiple agents with clear boundaries and human approval.

## 5. Goals

### MVP goals

1. Register and validate local projects.
2. Define reusable workspace configurations for each project.
3. Start, inspect, stop, and clean up configured local processes.
4. Provide a usable TUI for navigating projects and workspaces.
5. Support interactive terminal applications through PTY-backed sessions.
6. Preserve clear process state and useful logs.
7. Provide CLI commands for core operations and diagnostics.

### Later goals

- Integrate Claude Code as the first agent provider.
- Track agent sessions and their lifecycle independently from OS processes.
- Manage tasks and their assignments.
- Create isolated Git worktrees for parallel work.
- Orchestrate multiple agents with dependency tracking, bounded permissions, and human approval.

## 6. Non-goals

The MVP will not:
- use or depend on tmux, Zellij, or another terminal multiplexer;
- implement a terminal emulator from scratch;
- provide a web dashboard;
- run workloads in the cloud;
- implement its own LLM or coding model;
- autonomously plan and execute complex multi-agent projects;
- automatically merge agent branches;
- provide team collaboration, remote access, or centralized account management;
- guarantee that arbitrary third-party agent CLIs expose reliable structured status.

## 7. Core concepts

- **Project:** a registered source repository or working directory.
- **Workspace:** a named, repeatable set of processes associated with a project.
- **Process:** an operating-system process started and supervised by DevDock.
- **Terminal session:** an interactive PTY-backed process that a user can attach to through the TUI.
- **Agent:** a coding-agent session managed through a provider integration.
- **Task:** a unit of work that may later be assigned to an agent.
- **Worktree:** an isolated Git working directory, usually associated with a task or agent.

A workspace is a logical grouping. It is not synonymous with an OS process or an agent session.

## 8. MVP functional requirements

### Project management

- Add, list, inspect, update, and remove project registrations.
- Store project name and absolute working-directory path.
- Validate that paths exist and are directories before launching processes.
- Detect duplicate names and provide actionable errors.

### Workspace configuration

- Define named workspaces per project.
- Configure one or more process entries with a name, command, arguments, working directory, environment overrides, and execution mode.
- Support explicit startup ordering where needed; do not assume every process can start concurrently.
- Validate configuration before attempting to launch processes.

### Process management

- Start and stop processes.
- Capture stdout and stderr for non-interactive processes.
- Support cancellation and graceful termination, followed by a bounded force-kill strategy where appropriate.
- Track process identifiers and exit information while the application is running.
- Detect unexpected process exits.
- Avoid orphaning child processes; define and test process-group behavior per supported OS.
- Never report a process as healthy solely because its PID exists.

### Interactive terminal

- Start interactive commands attached to a PTY.
- Allow the user to attach to and detach from a running terminal session.
- Preserve the child process when the user detaches, unless the user explicitly stops it.
- Handle terminal resize, signals, input forwarding, and cleanup.
- Do not implement a terminal emulator; use an established terminal UI rendering approach and a PTY library.

### TUI and CLI

- TUI: list projects, inspect workspaces, show process states, start/stop workspaces, and attach to interactive sessions.
- CLI: expose equivalent core operations for scripts and diagnostics.
- Provide a `doctor` or equivalent diagnostic command to check required local capabilities and configuration.
- UI must clearly distinguish running, stopped, starting, stopping, failed, and unknown states where applicable.

## 9. Later functional requirements

### Agent integration

- Start and manage provider sessions through a provider adapter.
- Support interactive and headless execution where the provider supports them.
- Capture provider output and structured events when available.
- Track provider session identity separately from process identity.
- Do not infer task success from process exit alone.
- Make permission and tool-access settings explicit and conservative.

### Task management

- Create, inspect, update, cancel, and assign tasks.
- Track task status independently from agent and process status.
- Preserve task history and execution references.

### Git worktrees

- Create and remove worktrees through Git commands.
- Use a separate branch and directory for isolated tasks when appropriate.
- Check for dirty worktrees and uncommitted changes before cleanup.
- Require human review before merge or destructive cleanup.

### Orchestration

- Represent task dependencies.
- Assign work to compatible agents.
- Limit concurrency and resource usage.
- Surface agent requests for input or approval.
- Require explicit human approval for merges and other high-impact actions.

## 10. Non-functional requirements

- **Reliability:** process start/stop and cleanup behavior must be tested, including failure paths.
- **Safety:** no shell-string interpolation of untrusted values; no unsafe agent permissions by default.
- **Observability:** show process state, exit codes, timestamps, and captured output where available.
- **Responsiveness:** TUI remains responsive while processes start, stop, or emit output.
- **Portability:** design with OS-specific process and PTY behavior behind adapters. The initial development target may be Linux; do not claim cross-platform support until tested.
- **Maintainability:** modular monolith with clear dependency direction.
- **Recoverability:** define what can and cannot be recovered after DevDock exits or crashes.

## 11. MVP user journeys

### Start a project workspace
1. User selects a registered project.
2. DevDock validates the project directory and workspace configuration.
3. DevDock starts configured processes.
4. The TUI displays each process and its state.
5. User can inspect logs or attach to an interactive process.

### Stop a workspace
1. User requests stop.
2. DevDock signals managed processes gracefully.
3. DevDock waits for a bounded period.
4. Processes that do not exit are handled according to the documented force-stop policy.
5. The TUI reports final outcomes, including failures.

### Attach to an interactive process
1. User selects a running PTY-backed session.
2. DevDock transfers terminal input/output and terminal size.
3. User detaches without stopping the process.
4. DevDock returns to the TUI.

## 12. MVP acceptance criteria

The MVP is acceptable when:
- a user can register and list projects;
- configuration errors are reported before launch;
- a workspace can start multiple configured processes;
- process output and exit status are observable;
- processes can be stopped without freezing the TUI;
- interactive PTY-backed sessions can be attached to and detached from;
- detaching does not unintentionally terminate the process;
- DevDock does not require tmux or another multiplexer;
- tests cover process lifecycle, cancellation, failure, and cleanup;
- CLI and TUI share application-layer use cases.

## 13. Product decisions still to validate

These are intentionally open and should be decided during architecture review or implementation planning:
- exact terminal rendering strategy and how PTY output is displayed (resolved: full-terminal handoff, ADR-009);
- whether detached sessions survive DevDock process exit in the first release (resolved: no, ADR-005; since ADR-026 they survive the TUI, held by the daemon);
- whether process metadata persistence is required for the MVP or only in-memory tracking is sufficient initially (resolved: process runs are in memory, tasks and agent sessions in SQLite, ADR-008, ADR-011);
- initial supported operating systems (resolved for now: Linux; macOS is untested);
- final CLI command names and configuration schema (resolved: ADR-006, ADR-007, ADR-022);
- exact provider capabilities and supported Claude Code invocation modes (resolved: interactive and headless, verified against Claude Code 2.1.311, ADR-010, ADR-014).
