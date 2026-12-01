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
- processes live only as long as the owning Londok process; CLI commands that need a persistent supervisor are deferred until a daemon exists.


Acceptance:
- multiple processes can be started for a workspace;
- process output and exit status are observable;
- cancellation and termination work;
- failure during startup has predictable behavior;
- no process goroutine or pipe leaks in tested paths;
- integration tests use short-lived helper commands.

## M3 — Interactive TUI and PTY

**Status:** implemented (2026-11-23). Decisions in ADR-009. With M3, the MVP boundary (M1–M3) is reached; detach/reattach is guaranteed only while Londok runs (ADR-005).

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
Before promising that interactive processes survive Londok exiting or crashing, design and test a reliable process supervisor/reattachment strategy. The MVP may initially guarantee detach/reattach only while the Londok supervisor remains running.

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
- `londok project add`, `update`, and `remove`, editing the config file in place;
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
- Londok's own look: a teal accent, a distinct header, and a theme setting in the config (`auto`, a dark theme, a light theme).

## M13 — Process Reliability

**Status:** implemented (2026-11-25). Decisions in ADR-021.

Scope:
- restart a crashed process automatically, with limits;
- start processes in order once the ones before them are ready (port open, log line), completing the PRD's startup ordering.

## M14 — CLI Parity

**Status:** implemented (2026-11-25). Decisions in ADR-022.

Scope:
- CLI commands for workspaces, processes, and agents (`londok workspace add/remove`, `londok process add/edit/remove`, `londok agent add/edit/remove`), using the same use cases as the TUI.

## M15 — Terminal in the Main Pane

**Status:** implemented (2026-11-25). Decisions in ADR-023 and ADR-024; an agent-state fix is recorded as an amendment to ADR-010.

Scope:
- show a running interactive process (a shell, an agent) as its terminal screen in the main pane, through an `x/vt` emulator in the supervisor, so full-screen programs such as Claude Code no longer look frozen;
- type into it from the pane (`enter`, `Ctrl-]` leaves) without the full-terminal attach, which stays on `a`;
- send the mouse wheel to programs that ask for mouse events, so Claude Code scrolls its conversation;
- follow an agent's conversation when Claude Code continues it under another session ID.

## Plan after M15

Comparable tools (herdr, Zellij, agent-deck, Claude Squad; compared on 2026-11-25) keep agents running after their interface closes and show several sessions at once; Londok does neither yet. Its strengths are elsewhere: processes, agents, and tasks in one place, and agent state from provider hooks rather than screen heuristics. The plan closes the gap that matters most (persistence) and adds only what the workflow needs, without turning Londok into a general multiplexer.

Order and timing: one milestone at a time, each reviewed before the next starts. Dates are not set; the gates below say when a milestone is ready to start.

### M16 — Stabilize and Small UX

**Status:** implemented (2026-11-26). Decisions in ADR-025. **When:** it came first, being small and lowering daily friction and test noise before the daemon.

Scope:
- fix the intermittent `TestTUIMouseAndAgents` failure under `-race` (a click is sometimes never handled; it already failed before M15);
- scrollback for interactive programs that do not ask for mouse events (shells, test runners): the emulator keeps 500 lines (1000 measured too costly; see ADR-025), and the wheel or `pgup` scrolls them in the pane instead of switching to the line log;
- send a one-line prompt to an interactive agent without entering typing mode.

Acceptance:
- the CLI end-to-end tests pass repeatedly under `-race` (separate `-count=1` runs; see ADR-025);
- a shell's earlier output can be scrolled back in the pane; memory per process stays bounded;
- a prompt reaches the agent exactly as if typed, through `WriteTerminal`.

### M17 — Supervisor Daemon (ADR-005, Option B)

**Status:** M17a implemented (2026-11-26; ADR-026, design in `docs/design/M17-supervisor-daemon.md`). M17b (the orchestrator in the daemon) is deferred until multi-agent runs need to go on with the TUI closed; meanwhile one run goes at a time per configuration (ADR-026). A design document and ADR are reviewed and approved before any code, because this changes process ownership.

Why: processes and agents currently stop when the TUI exits, and the CLI cannot see what the TUI runs. M15 made the supervisor's screen and input plain data (`Screen`, `WriteTerminal`, `ResizeTerminal`), so the port can move behind a socket.

Scope (to be refined by the design):
- a background supervisor in the same binary, owning processes, PTYs, emulators, and agent event watching, reached over a Unix socket in `$XDG_RUNTIME_DIR` (mode 0600);
- the TUI and CLI as clients; the daemon started on demand and stopped explicitly;
- CLI runtime commands deferred by ADR-005: `process list`, `process logs`, `process stop`, `workspace stop`;
- where the orchestrator runs, so multi-agent runs survive the TUI closing.

Risks to settle in the design: crash recovery and stale state, PID reuse, client and daemon version skew, socket permissions, and how a daemon crash is reported.

Acceptance:
- closing the TUI leaves processes and agents running; reopening shows their screens and state;
- the CLI lists, follows, and stops what the TUI started;
- stopping the daemon stops its processes as Londok does today; nothing is left orphaned in tested paths.

### M18 — Workbench

**Status:** implemented (2026-11-27). Decisions in ADR-027; design in `docs/design/M18-workbench.md`. **When:** it came next. Decided on 2026-11-27 after trying herdr and agent-deck: the daily flow of an editor, an agent, a dev server, and a Git tool side by side is what made Londok need tmux beside it.

Scope:
- the main pane holds one to four cells, each showing a process or an agent (its screen or its output), from five presets: one; two side by side; two stacked; a main cell and two stacked; two by two;
- the main split's ratio cycles through 50/50, 60/40, and 70/30; the focused cell zooms; the left panes hide on request;
- a layout per workspace, kept in the task database as a versioned document, so it is restored when the workspace or Londok is opened again;
- the layout is a tree inside, so free splitting and dragging borders can follow without rewriting it; they are not part of M18.

Not in M18: free splits, closing or swapping cells, dragging borders, more than four cells, tabs. They become a milestone of their own only if the presets prove too tight in use.

### M19 — Second Agent Provider

**Status:** implemented (2026-11-28). Decisions in ADR-028. **When:** brought ahead of review and polish on 2026-11-27: opencode is installed and used alongside Claude Code.

Scope:
- opencode as a provider behind `app.AgentProvider`, interactive and headless, with any model opencode reaches and one of its own agents (`provider_agent`), verified against the real CLI as ADR-010 and ADR-014 did;
- agent state from a plugin Londok loads for its own sessions, and permissions that ask, set by Londok, without changing the user's opencode configuration;
- the provider contract, configuration defaults, and the agent forms made provider-neutral.

Not in M19: a provider-neutral state signal for agents without hooks (herdr's detection manifests): opencode's plugin gives a reliable one. It stays under Open items for a provider that has none.

### M20 — Review and Polish

**Status:** implemented (2026-11-28). Decisions in ADR-029. **When:** after M19 (moved behind the second provider on 2026-11-27).

Scope, from the ideas noted under Open items, and from using tasks with opencode and Claude Code on 2026-11-28 (the last two):
- delete a task created by mistake (no agent session, no worktree, no dependents; confirmed), and hide closed tasks in the Tasks view by default;
- a multi-line prompt composer for `p` (`Ctrl+J` for a new line, `$EDITOR` for a long prompt);
- a read-only diff of a task's worktree in the Tasks view;
- suggest an editor (`nvim`) and a Git tool (`lazygit`) as interactive processes when a workspace is created, if they are installed, so reviewing an agent's work happens in Workbench cells;
- agent state for a conversation continued from an earlier run: Claude Code keeps a conversation's hook settings, so one started by an earlier run of an agent (a long-lived background session, resumed after `londok daemon restart`) keeps recording its events into that run's file, and the agent shows `idle` while it works (seen 2026-11-27). Hooks could record into a file per agent instead of per run, followed as ADR-010's amendment does (the session that last received a prompt), with the file's size bounded;
- show what a permission request is about (the command or file) and that a provider is retrying, with its reason (a free model's usage limit showed only as `working`);
- explain criteria and verify criteria in the task form (criteria were written as questions for the agent).

### M21 — Resume Conversations

**Status:** implemented (2026-11-30). Decisions in ADR-030. **When:** after M20, from using a second Claude Code account (2026-11-30).

Scope:
- list an agent's earlier conversations, whoever started them (`r` in the Agents pane, `londok agent conversations`), and resume one or a copy of it in Londok, so its state is followed;
- correct ADR-029's account of conversations that keep recording into an earlier run's file.

Not in scope: opencode (noted in ADR-030), stopping a Claude Code background session from Londok, and resuming for headless agents or tasks.

### M22 — Rename to Londok

**Status:** implemented (2026-12-01). Decisions in ADR-032.

Scope: the product, command, module path (`github.com/syahronihermawan/londok`), directories, environment variables, and new task branches take the name Londok; DevDock's directories move to Londok's the first time a command runs. The GitHub repository was renamed by its owner.

## Open items

- Candidates noted while building M11–M14, not yet planned: health checks while a process runs (restart a process that stops answering), configurable restart limits, starting a criterion's dependencies in `task verify`, and testing on macOS.
- Considered and not planned: arbitrary split panes or a tmux-like layout, copy mode in the pane (the terminal's own Shift+drag selection works), and remote access over SSH (it can follow M17's socket later if needed).
- Ideas from comparable tools (herdr, agent-deck; compared on 2026-11-26). Those taken into M19 and M20 are planned there; the others are noted, not planned:
  - a multi-line prompt composer for `p`: `Ctrl+J` for a new line, and opening `$EDITOR` for a long prompt (agent-deck's `o`);
  - `londok agent send <agent> <text>` and `londok agent wait <agent> --until idle`, so scripts can drive agents through the daemon (herdr's `agent prompt --wait`);
  - deleting a task by mistake: only one with no agent session, no worktree, and no dependents, after confirmation; and hiding closed tasks in the Tasks view by default;
  - opening the editor (`$VISUAL`/`$EDITOR`, or `ui.editor`) on the project or a task's worktree, and handing the terminal to `lazygit` there, for reviewing an agent's work;
  - a read-only diff of a task's worktree in the Tasks view;
  - copy mode and mouse selection in the pane (herdr's `prefix+[`), if Shift+drag proves not enough;
  - a provider-neutral state signal for agents without hooks (herdr's detection manifests and agent integrations), for a provider that has none (not needed for opencode; ADR-028);
  - answering programs' queries for the terminal's colors (OSC 10/11) with the user's real ones, known to the TUI, so programs choose the right dark or light variant (ADR-023's amendment).
- Detecting an agent the user starts by hand in a shell process (`claude`, `opencode`, an alias such as `claude-personal`), noted on 2026-11-30, not planned. Two ways, both with costs: reading the shell's foreground process (`tcgetpgrp`, `/proc`) shows only that a program named `claude` runs, not its state, and is Linux-only; full state needs hooks installed in the user's global provider settings (one per account directory) that record only when Londok's environment variables are set, plus a new kind of agent that has no definition. Running a second account through an agent's `env` (`CLAUDE_CONFIG_DIR`, ADR-022's amendment) covers the case that prompted it.

## Out of scope until separately approved

- web dashboard;
- remote/cloud execution;
- team collaboration;
- custom terminal emulator;
- automatic merge;
- unrestricted autonomous execution;
- generalized third-party plugin marketplace.
