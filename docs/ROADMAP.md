# Roadmap

## Roadmap principles

- Build reliable local execution before agent orchestration.
- Complete and validate one milestone before starting the next.
- Keep the MVP useful without requiring an AI provider account.
- Do not use tmux or another terminal multiplexer.
- Avoid premature database and plugin-system work.
- Every milestone needs tests and explicit acceptance criteria.

## MVP boundary

The first useful MVP consists of **M1 through M3**: foundation, process/workspace management, and an interactive TUI with PTY-backed terminal support.

Agent lifecycle integration and multi-agent orchestration are later milestones. A generic process definition may launch any executable, but that alone does not count as structured agent integration.

## M1 — Foundation

**Status:** implemented (2026-11-23).

Scope:
- initialize Go module after choosing repository module path;
- establish package boundaries;
- add CLI skeleton and version command;
- implement config loading, defaults, and validation;
- define core project, workspace, process-definition types;
- add `doctor` diagnostics;
- establish formatting, tests, and Makefile tasks.

Acceptance:
- application builds;
- config can be loaded and validated;
- invalid config produces actionable errors;
- CLI help/version/doctor work;
- domain and config tests pass.

## M2 — Process and Workspace Management

**Status:** implemented (2026-11-23). Decisions in ADR-008.

Scope:
- process runner abstraction and OS adapter;
- start and stop managed processes;
- capture stdout/stderr;
- process state and exit information;
- workspace start/stop use cases;
- explicit partial-startup rollback policy;
- bounded logs and cleanup behavior.

Constraints from ADR-005:
- the supervisor is an independent component driven by commands and IDs that publishes events; it does not expose `*os.Process`, `*exec.Cmd`, or PTY file descriptors;
- processes live only as long as the owning DevDock process; CLI commands that need a persistent supervisor are deferred until a daemon exists.


Acceptance:
- multiple processes can be started for a workspace;
- process output and exit status are observable;
- cancellation and termination work;
- failure during startup has predictable behavior;
- no process goroutine or pipe leaks in tested paths;
- integration tests use short-lived helper commands.

## M3 — Interactive TUI and PTY

**Status:** implemented (2026-11-23). Decisions in ADR-009. With M3, the MVP boundary (M1–M3) is reached; detach/reattach is guaranteed only while DevDock runs (ADR-005).

Scope:
- select and inspect projects/workspaces;
- display process state;
- start/stop workspaces;
- launch interactive PTY-backed commands;
- attach/detach from an interactive session;
- propagate terminal resize and restore terminal state;
- keep TUI responsive during process activity.

Acceptance:
- user can navigate projects and workspaces;
- user can start/stop processes from TUI;
- user can attach to and detach from an interactive process;
- detach does not unintentionally stop the process;
- PTY resources are cleaned up correctly;
- no tmux or multiplexer is required.

Important design gate:
Before promising that interactive processes survive DevDock exiting or crashing, design and test a reliable process supervisor/reattachment strategy. The MVP may initially guarantee detach/reattach only while the DevDock supervisor remains running.

## M4 — Agent Integration (Claude Code first)

**Status:** implemented (2026-11-24): interactive sessions (ADR-010) and headless runs (ADR-014).

Scope:
- verify current Claude Code CLI capabilities;
- implement Claude provider adapter;
- support interactive and headless modes where reliable;
- capture structured events where available;
- map provider events into normalized agent states;
- associate agent sessions with projects/workspaces/processes.

Acceptance:
- Claude provider can be started and stopped through the application layer;
- provider-specific code is isolated;
- process and agent states remain separate;
- unsupported or uncertain status is reported as unknown;
- permission defaults are conservative.

## M5 — Task Management and Persistence

**Status:** implemented (2026-11-24). Decisions in ADR-011.

Scope:
- task creation and lifecycle;
- agent assignment references;
- SQLite evaluation and introduction if justified;
- event/history records;
- task validation criteria.

Acceptance:
- tasks can be created, listed, updated, and cancelled;
- task state is independent of process and agent state;
- history survives restart if persistence is introduced.

## M6 — Git Worktrees

**Status:** implemented (2026-11-24). Decisions in ADR-012.

Scope:
- create isolated worktrees and branches;
- associate worktrees with tasks/agents;
- inspect dirty state;
- support safe cleanup;
- provide review-oriented workflow.

Acceptance:
- worktree creation is repeatable and conflict-aware;
- dirty worktrees are protected from accidental deletion;
- no automatic merge occurs;
- tests use temporary Git repositories.

## M7 — Multi-Agent Orchestration

**Status:** implemented (2026-11-24). Decisions in ADR-013; headless agents (ADR-014) can be orchestrated too.

Scope:
- task dependency graph;
- bounded parallel execution;
- agent assignment and handoff;
- approval requests;
- validation and result aggregation;
- resource/concurrency limits.

Acceptance:
- dependencies are respected;
- concurrency is bounded;
- agent failures and blocked tasks are visible;
- destructive or high-impact actions require human approval;
- task completion is based on explicit criteria and review, not process exit alone.

## M8 — Project Registration

**Status:** implemented (2026-11-24). Decisions in ADR-016. Completes the PRD's MVP project-management requirements.

Scope:
- `devdock project add`, `update`, and `remove`, editing the config file in place;
- an optional starter workspace on `add`;
- refusing changes that would orphan tasks or worktrees.

Acceptance:
- comments and layout outside the changed project are kept;
- an edit that would not read back as intended is not written;
- project files are never touched.

## M9 — Project Registration in the TUI, and TUI Polish

**Status:** implemented (2026-11-24). Decisions in ADR-017.

Scope:
- add (`n`) and remove (`D`) projects from the TUI, through the same use cases as the CLI, taking effect without a restart;
- opening the TUI without a config file;
- a help popup (`?`) in every view, from one key table that also drives the footers;
- the last message in full (`m`);
- scrolling process output.

## M10 — Workspaces and Processes in the TUI

**Status:** implemented (2026-11-25). Decisions in ADR-018.

Scope:
- add and remove workspaces, and add, edit, and remove processes, from the TUI without editing YAML;
- suggest processes from a project's `package.json` scripts and `Makefile` targets;
- a one-line command field split into executable and arguments without a shell.

## M11 — Layout, Colors, and Process Details

**Status:** implemented (2026-11-25). Decisions in ADR-019.

Scope:
- a multi-pane Workspaces view: header with view tabs and counts; Projects (foldable, with Git branch and changes), Processes, Agents, and Tasks panes; a main Output/Info pane; a status bar with keys for the focused pane;
- an adaptive dark/light palette;
- colored process output (`FORCE_COLOR`, `CLICOLOR_FORCE`; `color: false` opts out), stderr marked;
- output zoom, filter, and wrap;
- an Info tab with the process's or agent's details and, on Linux, CPU and memory graphs.

## M12 — TUI Experience

**Status:** implemented (2026-11-25). Decisions in ADR-020.

Scope:
- add, edit, and remove agents from the TUI: provider, interactive or headless, permission mode, allowed tools, model, and budget, with conservative defaults and clear warnings;
- notify (terminal bell or desktop notification) when an agent waits for input;
- mouse support: select rows and panes, scroll output, switch tabs;
- DevDock's own look: a teal accent, a distinct header, and a theme setting in the config (`auto`, a dark theme, a light theme).

## M13 — Process Reliability

**Status:** implemented (2026-11-25). Decisions in ADR-021.

Scope:
- restart a crashed process automatically, with limits;
- start processes in order once the ones before them are ready (port open, log line), completing the PRD's startup ordering.

## M14 — CLI Parity

**Status:** implemented (2026-11-25). Decisions in ADR-022.

Scope:
- CLI commands for workspaces, processes, and agents (`devdock workspace add/remove`, `devdock process add/edit/remove`, `devdock agent add/edit/remove`), using the same use cases as the TUI.

## Open items

- Candidates noted while building M11–M14, not yet planned: health checks while a process runs (restart a process that stops answering), configurable restart limits, starting a criterion's dependencies in `task verify`, and testing on macOS.

- Typing into an interactive process from the main pane, without the full-terminal attach (follows ADR-023; needs key encoding beyond what `x/vt` provides, such as Shift+Enter), is discussed but not planned.

- A background supervisor daemon (ADR-005, Option B), so processes outlive DevDock, is unscheduled: it is the largest remaining change.

## Out of scope until separately approved

- web dashboard;
- remote/cloud execution;
- team collaboration;
- custom terminal emulator;
- automatic merge;
- unrestricted autonomous execution;
- generalized third-party plugin marketplace.
