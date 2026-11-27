# Data Model

This document defines conceptual entities and state boundaries. It is not yet a database schema.

Configuration entities (Project, Workspace, ProcessDefinition) are identified by name, scoped to their parent, and must match `^[a-z0-9][a-z0-9._-]{0,62}$`. They have no generated IDs or timestamps while configuration is file-based. Generated IDs are for runtime instances such as Process (from M2).

## 1. Project

A registered local codebase.

Suggested fields:
- `ID`
- `Name`
- `RootPath`
- `CreatedAt`
- `UpdatedAt`

Invariants:
- name is unique within DevDock configuration;
- root path resolves to an existing directory before launch;
- path normalization is explicit and tested.

## 2. Workspace

A named runtime/configuration grouping under a project.

Suggested fields:
- `ID`
- `ProjectID`
- `Name`
- `ProcessDefinitions`
- `CreatedAt`
- `UpdatedAt`

A workspace definition is configuration. A workspace runtime is the current set of process instances started from that definition. Keep these concepts distinct if runtime tracking becomes complex.

## 3. ProcessDefinition

A configured command to run.

Suggested fields:
- `Name`
- `Executable`
- `Args`
- `WorkingDirectory`
- `EnvironmentOverrides`
- `Mode` (`managed` or `interactive`)
- `AutoStart`
- `NoColor` (ADR-019)
- `DependsOn`, `Ready`, `Restart` (ADR-021)

Avoid storing a single opaque command string as the only representation. Shell execution, if supported, must be an explicit mode with documented security implications.

## 4. Process

An OS process instance created by DevDock.

Suggested fields:
- `ID`
- `WorkspaceID`
- `DefinitionName`
- `PID`
- `State`
- `StartedAt`
- `FinishedAt`
- `ExitCode`
- `LogReference`

Process state candidates:
- `starting`
- `running`
- `stopping`
- `exited`
- `failed`
- `unknown`

Definitions (ADR-008):
- `exited`: exit code 0, or ended after DevDock asked it to stop (any code).
- `failed`: could not be launched, or ended with a non-zero code or a signal without a stop request.
- `unknown`: DevDock could not confirm the process stopped (alive after SIGKILL); it may still move to `exited` or `failed`.

Allowed transitions: `starting → running | failed`; `running → stopping | exited | failed`; `stopping → exited | unknown`; `unknown → exited | failed`. They are enforced by tests against `domain.CanTransition`.

Runtime IDs have the form `project/workspace/process#run` (agent sessions started for a task use the process name `<agent>.t<task>`); run numbers restart when the daemon restarts (ADR-026). Exit code and terminating signal are recorded separately.

A process state is not an agent state or task state.

## 5. TerminalSession

An interactive terminal attachment associated with a PTY-backed process.

Suggested fields:
- `ID`
- `ProcessID`
- `TerminalSize`
- `Attached`
- `CreatedAt`
- `LastAttachedAt`

PTY file descriptors and OS handles are runtime resources; do not serialize them as ordinary persistent data.

As implemented (M3), a terminal session is a runtime object only (`app.TerminalSession`); a process's status records whether a session is attached (`Attached`) and its mode. At most one session is attached to a process at a time.

Since ADR-023 the supervisor also keeps each interactive run's screen, read as an `app.TerminalScreen` (rows, cursor, and the input modes the program set). Typing from the TUI's main pane (ADR-024) writes to the run's terminal without attaching; it is refused while a session is attached. Screens are runtime data and are not stored.

## 6. Agent

A coding-agent session managed by a provider adapter.

Suggested fields:
- `ID`
- `Provider`
- `ProviderSessionID`
- `ProjectID`
- `WorkspaceID` (optional)
- `ProcessID` (optional or one-to-many in future)
- `TaskID` (optional)
- `State`
- `StartedAt`
- `LastEventAt`
- `FinishedAt`

Agent state candidates:
- `starting`
- `idle`
- `working`
- `waiting_for_input`
- `completed`
- `failed`
- `stopped`
- `unknown`

Provider session identity is distinct from the OS PID.

As implemented (M4): an agent session's ID equals the ID of the process running it (`project/workspace/agent#run`); `ProviderSessionID` is a UUID DevDock generates and passes to the provider, or, for providers that assign their own (opencode, ADR-028), the ID the session's first event reports; the session record is written once it is known. `completed` is used by headless sessions that ran to their end, which says nothing about whether the task succeeded; interactive sessions end as `stopped` or `failed`. Headless sessions also record the tools whose use was denied. Transitions are defined by `domain.NextAgentState`; see ADR-010 for how provider events map onto them.

## 7. Task

A unit of work that may be assigned to an agent.

Suggested fields:
- `ID`
- `Title`
- `Description`
- `ProjectID`
- `AssignedAgentID` (optional)
- `State`
- `CreatedAt`
- `UpdatedAt`
- `CompletedAt`

Task state candidates:
- `pending`
- `assigned`
- `in_progress`
- `blocked`
- `completed`
- `failed`
- `cancelled`

Task completion should be based on explicit validation and review criteria, not merely on process exit.

As implemented (M5, ADR-011): IDs are sequential (`T<n>`); a task references its project, optional workspace, and an assignee `workspace/agent` by name; criteria are user-checked or verified by running a workspace process, with the latest run kept as evidence; every change carries a version for concurrent writers. History entries (`TaskEvent`) and `AgentSessionRecord`s are stored alongside. Transitions: `pending → assigned | in_progress | cancelled`; `assigned → pending | in_progress | blocked | cancelled`; `in_progress → blocked | completed | failed | cancelled`; `blocked → in_progress | failed | cancelled`; `completed → in_progress`; `failed → in_progress | cancelled`.

## 8. Worktree

An isolated Git working directory, typically associated with a project and task.

Suggested fields:
- `ID`
- `ProjectID`
- `TaskID` (optional)
- `AgentID` (optional)
- `Path`
- `Branch`
- `State`
- `CreatedAt`

Do not delete a worktree with uncommitted changes without explicit approval.

As implemented (M6, ADR-012): one worktree record per task (its latest), with repository root, worktree path, the project's directory inside it, branch, base ref and commit, state (`active` or `removed`), and timestamps. Agents relate to worktrees through the task they work on.

## 8a. Workbench layout

How the TUI shows a workspace, not domain data (ADR-027). One per workspace, in the task database (`ui_layouts`), keyed by project and workspace names, holding a JSON document the TUI versions on its own (version 1: preset, ratio, focused cell, and each cell's process or agent by name) and when it last changed. It follows removed workspaces and projects and renamed projects; a document the TUI cannot read is ignored.

## 9. Relationships

- Project 1 -> many Workspaces.
- Workspace 1 -> many ProcessDefinitions.
- Workspace runtime 1 -> many Process instances.
- Process 0/1 -> TerminalSession (for interactive execution).
- Agent -> Provider session and one or more process references over time.
- Task -> optional assigned Agent.
- Task -> optional Worktree.
- Project -> many Tasks and Worktrees.
- Task -> many Tasks it depends on (same project, acyclic; M7).

These relationships may evolve. SQLite was introduced in M5 once concurrent CLI/TUI writes and durable history justified it (ADR-011).

## 10. Critical state distinction

Never use one generic `status` field to represent process, agent, and task lifecycle.

Examples:
- Process `running`, Agent `waiting_for_input`, Task `blocked`.
- Process `exited`, Agent `completed`, Task `in_progress` pending review.
- Process `running`, Agent `working`, Task `in_progress`.

The application should preserve uncertainty as `unknown` rather than inventing a confident state.
