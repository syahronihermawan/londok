# Architecture Decision Records

This file records decisions that shape the initial product. Add a dated entry when a decision is made or materially changed.

## ADR-001: No terminal multiplexer dependency

**Status:** Accepted

**Decision:** Londok will not use tmux, Zellij, or another terminal multiplexer as an execution backend or runtime dependency.

**Context:** Londok's purpose is to own project, process, and agent lifecycle management. Depending on a multiplexer would make the product a wrapper around an external session manager and would complicate agent orchestration.

**Consequences:**
- Londok owns process lifecycle using Go and OS facilities.
- Interactive terminal applications use PTY-backed sessions.
- Process supervision, output streaming, cancellation, cleanup, and reattachment need explicit design and tests.
- Londok must not promise survival across application exit/crash until a robust supervisor strategy exists.

## ADR-002: Local-first modular monolith

**Status:** Accepted

**Decision:** Build one local Go application with CLI and TUI interfaces over shared application use cases.

**Consequences:**
- No microservices or cloud backend in the MVP.
- Infrastructure boundaries remain replaceable.
- Local state and configuration are owned by the application.

## ADR-003: Claude Code as first agent provider

**Status:** Accepted (2026-11-24); implemented for interactive sessions in M4 (ADR-010)

**Decision:** Claude Code is the first provider integration, while the domain and application layers remain provider-neutral.

**Consequences:**
- Verify current CLI and structured-event capabilities before implementation.
- Do not assume other providers expose identical behavior.
- Keep provider-specific code in its adapter.

## ADR-004: Module path, toolchain, and M1 dependencies

**Status:** Accepted (2026-11-23); amended (2026-11-23, M3) — see the correction below.

**Decision:**
- Module path: `github.com/syahronihermawan/londok`. The product name is not final; a rename is a mechanical import-path change.
- ~~`go.mod` declares `go 1.25.0`, the oldest Go release still supported upstream.~~ **Correction (M3):** that claim was wrong. When it was made, Go 1.27 and 1.26 were the supported releases and Go 1.25 had reached end of life; only the local toolchain (1.26) had been checked, not the official release list. `go.mod` now declares `go 1.26.0`, the oldest supported release, which the M3 dependencies also require.
- CLI: `github.com/spf13/cobra` v1.10.2 (pulls `spf13/pflag` and `inconshreveable/mousetrap`). Viper is not used.
- YAML: `go.yaml.in/yaml/v3` v3.0.6, maintained by the YAML organization as the continuation of `gopkg.in/yaml.v3`, which has had no release since 2022. Cobra already depends on it. v4.0.0 was released 2026-11-04 and is too new to adopt.

**Consequences:**
- No TUI or PTY library is added until M3.
- Dependency upgrades are deliberate and recorded here.

## ADR-005: Runtime ownership in the MVP

**Status:** Accepted (2026-11-23)

**Context:** The CLI shape implies that runtime state (running processes, logs, PTYs) persists across separate CLI invocations. Without a long-lived owner, processes started by one invocation are orphaned or killed when it exits, and later invocations cannot see them.

**Decision:**
- **MVP (Option A):** the Londok TUI process owns and supervises its child processes. They live only as long as that Londok process.
- **Future direction (Option B):** a background supervisor daemon in the same binary, exposed to the CLI and TUI over a Unix socket. This is not scheduled; it requires its own design and approval. (Implemented by ADR-026, M17a.)
- The M2 supervisor is an independent component addressed by Londok-generated IDs, accepting commands and publishing events. It must not expose `*os.Process`, `*exec.Cmd`, or PTY file descriptors to the application or TUI layers, so that it can later move behind a socket by changing only the transport.

**Consequences:**
- Runtime processes are **not** guaranteed to survive Londok exiting or crashing. On graceful exit Londok stops its children; after a crash, managed processes in their own process group may be left running.
- CLI runtime commands that need a persistent supervisor (`process list`, `process logs`, `process stop`, and a detached `workspace start`) are deferred until the daemon exists. A foreground CLI command that owns its processes for its own lifetime remains possible.

## ADR-006: Configuration schema version 1

**Status:** Accepted (2026-11-23)

**Decision:**
- The config file is versioned (`version: 1`, required). Unknown versions are rejected before strict decoding, so a future schema reports "unsupported version" rather than unknown fields.
- Unknown fields are errors. New fields can therefore be added later without breaking existing files.
- Names of projects, workspaces, and processes must match `^[a-z0-9][a-z0-9._-]{0,62}$` and are unique within their parent.
- `mode` is required (`managed` or `interactive`). `auto_start` defaults to `true`. `working_dir` defaults to the project root.
- Project `path` must be absolute or start with `~/`. `~user` is rejected. Paths are cleaned but symlinks are not resolved.
- A relative `working_dir` resolves against the project root and may point outside it. It must exist and be a directory before launch; `project inspect` and `doctor` always show the resolved absolute path.
- `env` holds literal overrides with no interpolation. `project inspect` shows only variable names.
- Validation is two-tier: structural validation when loading (pure, collects all problems with line numbers), and environmental checks (paths exist, executables resolve) in `doctor` and before launch.
- Config path precedence: `--config`, `$LONDOK_CONFIG`, `$XDG_CONFIG_HOME/londok/config.yaml`, `~/.config/londok/config.yaml`.
- Config structs are separate from domain types; the config package converts one into the other.

## ADR-007: CLI conventions

**Status:** Accepted (2026-11-23)

**Decision:**
- Running `londok` without a subcommand will launch the TUI once it exists (M3). Until then it prints help.
- Definitions are addressed by name: `<project>`, `<project> <workspace>`. Runtime listing commands take `[project [workspace]]`, because workspace names are only unique within a project.
- Exit codes: `0` success, `1` failure, `2` usage error.

## ADR-008: Process supervision in M2

**Status:** Accepted (2026-11-23)

**Decision:**
- `internal/supervisor` is the only package holding `*exec.Cmd` or `*os.Process`. It implements the `app.Supervisor` port: commands addressed by `ProcessID` (`project/workspace/process#run`), plain-data snapshots, and an event stream with increasing sequence numbers. Commands are synchronous; per-command correlation IDs are left to a future daemon transport.
- Only `managed` processes can be started. `interactive` processes are rejected with an explicit error until PTY support lands (M3).
- Each process runs in its own process group (`Setpgid`) with stdin from `/dev/null`. Stop sends SIGTERM to the group, waits 10 s, sends SIGKILL, waits 5 s, then reports state `unknown`. A forced stop sends SIGKILL immediately. When a process exits on its own, anything left in its group is terminated the same way.
- Signals reach the group only before the leader is reaped; the leader itself is signalled through `os.Process` (pidfd-backed on Linux). A residual race between reap and bookkeeping is accepted and documented.
- `cmd.WaitDelay` (2 s) bounds waiting for output pipes held open by descendants.
- Final states: `exited` = exit code 0, or ended after Londok asked it to stop; `failed` = could not launch, or ended with a non-zero code or signal without a stop request.
- One active run per process definition. At most 5 finished runs per definition are kept in memory.
- Output: lines (split at 64 KiB) go to an in-memory ring of 1000 lines and to `$XDG_STATE_HOME/londok/logs/<project>/<workspace>/<process>/<timestamp>-run<N>.log`, capped at 10 MiB per run, keeping the 5 newest files per process. Log failures never affect the process. Environment variables are never logged.
- Event subscribers have bounded queues; a slow subscriber loses events and receives an `EventLagged` instead of blocking the supervisor.
- Workspace start: every process is checked (mode, working directory, executable) before any starts; processes start in configuration order; a 1 s startup grace period follows. A launch failure, a non-zero exit during the grace period, or cancellation rolls back the started processes in reverse order. No readiness probes.
- All durations and limits above are constants, not configuration, in the MVP. Adding fields such as `stop_timeout` later is a non-breaking schema change.
- `londok workspace start` runs in the foreground: Ctrl-C (or SIGTERM/SIGHUP) stops gracefully, a second Ctrl-C kills. (Since ADR-026 it starts through the daemon with the same behavior, and `--detach` leaves the processes running.)

**Not used:** `PR_SET_CHILD_SUBREAPER` (needs a `wait(-1)` loop that conflicts with `os/exec`), `Pdeathsig` (tied to the spawning OS thread), cgroups.

**Consequences:**
- Descendants that call `setsid` or otherwise leave the process group escape cleanup.
- If Londok is killed without a chance to shut down (SIGKILL, crash), managed processes keep running (ADR-005).

## ADR-009: Interactive TUI and PTY sessions (M3)

**Status:** Accepted (2026-11-23)

**Dependencies** (each at least two weeks old when chosen, compatible with `go 1.26.0`):
- `charm.land/bubbletea/v2` v2.1.1: TUI event loop. Bubble Tea now publishes under the `charm.land` module path. v2 is maintained; v1's last release was in 2025. `tea.Exec` hands the terminal to an attach session and takes it back.
- `charm.land/lipgloss/v2` v2.0.6: layout and styling.
- `github.com/creack/pty` v1.1.24: PTY creation and resize.
- `github.com/muesli/cancelreader` and `github.com/charmbracelet/x/term`, `x/ansi`: already required by Bubble Tea; used directly for cancellable terminal reads, raw mode, and stripping escape codes from log lines.
- `github.com/charmbracelet/x/vt` v0.1.0: **tests only**, to assert on what the end-to-end TUI test renders. It is not linked into Londok; Londok still contains no terminal emulator. (Amended by ADR-023: the supervisor now uses it to keep each interactive process's screen.)
- Bubbles was approved but not needed at first: the lists, log tail, and help line are a few dozen lines each. It was added later for the task form (ADR-015).

**Decisions:**
- Running `londok` without arguments in a terminal opens the TUI; otherwise it prints help.
- Interactive processes run as session leaders (`Setsid`, `Setctty`) on a new PTY, so their process group ID equals their PID and the M2 stop and cleanup logic applies. Their stop signal is SIGHUP (as when a terminal window closes), because interactive shells ignore SIGTERM; SIGKILL follows after the grace period.
- The PTY master is duplicated as a non-blocking descriptor registered with Go's poller. A spike showed that closing the blocking descriptor returned by creack/pty does not interrupt a pending read, which would leak the reader goroutine. Window-size changes use `SyscallConn().Control` rather than `pty.Setsize`, whose use of `Fd()` raced with closing the master (found by the race detector).
- The supervisor drains the master continuously, keeping 256 KiB of raw output, a mode tracker, and the usual line log, whether or not anyone is attached. While a session is attached, a slow client slows the program, as a real terminal would.
- Attach is a handoff, not an embedded pane: Bubble Tea releases the terminal, Londok proxies raw bytes in both directions, then Bubble Tea redraws. One client may attach to a process at a time.
- Detach key: `Ctrl-]`, recognized in the legacy byte form and in the kitty keyboard and modifyOtherKeys encodings. Pressing it twice within 300 ms sends it to the program.
- On attach, Londok re-applies the terminal modes the program enabled (alternate screen, cursor keys, mouse, bracketed paste, focus events, cursor visibility, kitty keyboard flags). For full-screen programs it nudges the PTY size so the program redraws; for others it replays up to 16 KiB of recent output. On detach it resets those modes.
- Stdin reads during attach use `cancelreader`, so detaching does not swallow the next keystroke meant for the TUI.
- `londok workspace start` (CLI) skips interactive processes with a warning, since it cannot attach to them.
- Quitting the TUI while processes run asks for confirmation, then stops them all; pressing `q` again while stopping kills them. Closing the terminal (SIGHUP) or SIGTERM also stops them. (Amended by ADR-026: the daemon keeps them unless the user chooses to stop them when quitting.)

**Limitations:**
- Without a terminal emulator, a reattached line-based program shows only the replayed tail, and a full-screen program depends on redrawing when its size changes. Programs that ignore SIGWINCH show a blank screen until they next draw.
- Background jobs of an interactive shell that ignore SIGHUP and leave its process group are not cleaned up.
- Tested with bash and vim through a PTY driver; coding-agent CLIs were not exercised.

## ADR-010: Claude Code interactive agents (M4)

**Status:** Accepted (2026-11-24)

**Scope:** interactive agent sessions only. Headless runs were deferred here and added later (ADR-014).

**Verified against Claude Code 2.1.311** (spike with the cheapest model, in a temporary directory; recorded payloads are anonymized fixtures in `internal/agent/claude/testdata/`):
- `--session-id <uuid>` sets the session identity; every hook payload's `session_id` matches it, so Londok owns the provider session ID.
- `--settings '<json>'` adds hooks without replacing the user's own. Claude Code runs each hook command through a shell, with the event's JSON object on stdin.
- Events used: `SessionStart`, `UserPromptSubmit`, `PreToolUse`, `PostToolUse`, `PermissionRequest`, `Stop`, `SessionEnd` (with `reason`), and `Notification` with `notification_type` `idle_prompt` (after about 60 s idle) or `permission_prompt`.
- Events carrying `agent_id` come from subagents (for example a background verification agent running after `Stop`) and do not describe the main agent.
- `--permission-mode manual` appears in payloads as `"default"`.
- Unknown event names in `--settings` do not break the other hooks.
- On first use in a directory, Claude Code shows a workspace-trust dialog (default "No, exit") before any hook runs.

**Decisions:**
- Agents are configured per workspace under `agents:` (provider, optional mode/working_dir/model/permission_mode/allowed_tools/auto_start). Agent and process names share one namespace. `permission_mode` defaults to `manual`; `bypassPermissions` is rejected, and Londok never passes `--dangerously-skip-permissions`, `--tmux`, or `--bg`. Agents default to `auto_start: false`.
- An agent session is an interactive PTY process run by the supervisor; attach, detach, and stop work as for any interactive process.
- Hooks run `londok internal agent-hook --events <file>`, which appends the payload as one JSON line to a per-session file under `$XDG_STATE_HOME/londok/agents/`. The command never creates files, rejects non-objects and payloads over 1 MiB, and always exits 0 so a recording failure cannot disturb the agent. Londok polls each session's file every 200 ms. No socket or daemon is involved.
- `internal/agent/claude` is the only package that knows Claude Code's flags and payloads. It maps them to provider-neutral `domain.AgentEvent`s; anything it does not recognize carries no state. Agent state transitions live in `domain.NextAgentState`.
- Agent state is separate from process state: `starting` until the first event, then `idle`, `working`, or `waiting_for_input`; `stopped` on `SessionEnd` or a clean exit; `failed` on an abnormal exit without `SessionEnd`; `unknown` when it cannot be determined (for example a process not confirmed stopped at shutdown).
- The TUI polls agent states every 500 ms, shows them in place of the PID with the age of the last event, highlights `waiting_for_input`, and flags workspaces with waiting agents.
- `doctor` checks the provider executable and warns when its version differs from the verified one.
- Agent state is kept in memory only until persistence is introduced (M5).

**Limitations:**
- When the user denies a permission request or interrupts a turn, Claude Code sends no hook event (verified, including no `idle_prompt` afterwards). The agent then keeps showing `waiting_for_input` or `working` until the next prompt or the end of the session; the event age shown in the TUI makes this visible.
- Before the trust dialog is answered, the agent stays `starting`.
- A different Claude Code version may rename or reshape events; unrecognized events leave the state unchanged and `doctor` warns.
- Starting Londok from inside a Claude Code session passes Claude's child-session marker to the agent, which then reports that transcript saving is off. This does not happen when Londok is started from a normal terminal.
- **Amended (2026-11-25):** Londok does not keep the session ID it chose. Claude Code 2.1.311 can continue the conversation under another one (after `/clear` or `/resume`, or when its daemon hosts the session as a background session), and those sessions still run Londok's hooks. Events from other session IDs were ignored, so such an agent stayed `idle` while it worked. Londok now follows the session that last received a prompt and ignores events from other sessions; the recorded `ProviderSessionID` stays the one it launched. If a session started by the agent (for example a background job) receives a prompt, Londok follows it until the user's next prompt in the original session.

## ADR-011: Tasks and SQLite persistence (M5)

**Status:** Accepted (2026-11-24)

**Persistence:** SQLite through `modernc.org/sqlite` v1.62.0 (pure Go, no C toolchain), at `$XDG_DATA_HOME/londok/londok.db` (default `~/.local/share/londok/londok.db`). It was chosen over JSON files because the CLI and the TUI write at the same time, and because tasks, history, agent sessions, and (from M6/M7) worktrees and dependencies are relational. The database runs in WAL mode with a 5 s busy timeout and foreign keys on. Schema changes are numbered migrations embedded in the binary; existing migrations never change, and a database from a newer Londok is refused. All access goes through the `app.TaskStore` port (`internal/storage/sqlite`).

**Decisions:**
- Tasks have sequential IDs shown as `T<n>` (`AUTOINCREMENT`, never reused). They reference configuration by name: project, optional workspace, and an assignee `workspace/agent`. A task whose project is no longer configured is kept and flagged.
- Task state (`pending`, `assigned`, `in_progress`, `blocked`, `completed`, `failed`, `cancelled`) changes only on the user's request, through explicit transitions (`domain.CanTransitionTask`); completed and failed tasks can be reopened, cancelled tasks cannot. Process and agent outcomes never change a task's state.
- Concurrent writers are detected with a version number per task (optimistic concurrency); the service retries a few times by re-reading.
- Criteria are either checked by the user or verified by running a managed process of the task's workspace (10 min timeout). Run results are recorded as evidence. Completing a task with unmet criteria is refused unless forced, and a forced completion is recorded in the history.
- History records creation, edits, assignment, state changes, criterion checks and runs, and agent starts. Agent sessions are recorded (provider session ID, agent, linked task, start/end, final state), best effort, whenever a session starts or ends. Prompts, agent output, environment, and secrets are not stored.
- "Work on a task" starts the assigned agent with the task (title, description, criteria, and a note that the user decides completion) as its first prompt, passed as one argument after `--` (verified with Claude Code 2.1.311, including prompts starting with `-`; at most 32 KiB). It is available only in the TUI, after a popup showing the prompt, because agent sessions live only as long as the Londok process that started them (ADR-005). The CLI's `londok task prompt` prints the prompt. Starting work moves the task to `in_progress`.
- Tasks are created and edited with the CLI; the TUI's Tasks view (`t`) shows tasks and changes their state, criteria, and work. (Amended by ADR-015: the TUI can create and edit tasks too.)
- `londok task export` writes every task with its history and sessions as JSON, as a simple backup.

**Limitations:**
- Agent session records are written best effort; if the database is unavailable, sessions still work and the TUI's Tasks view explains the problem.
- There is no task deletion; cancel instead.

## ADR-012: Task worktrees (M6)

**Status:** Accepted (2026-11-24)

**Verified with Git 2.56.1:** `worktree list --porcelain` output; `worktree remove` refusing a worktree with modified or untracked files unless `--force`; `worktree add -b` refusing an existing branch; `status --porcelain=v1 -z`; `rev-list --count`.

**Decisions:**
- One worktree per task. It goes next to the repository, in `<parent>/<repo>.worktrees/T<n>-<slug>`, on branch `londok/T<n>-<slug>`; the slug is the task title in lowercase ASCII, at most 40 characters. Existing directories are never overwritten. If the branch exists from an earlier worktree (and is not checked out elsewhere), it is checked out again so work continues.
- The branch starts from the branch checked out in the project's repository (or the checked-out commit if HEAD is detached), unless `--base` names another ref. Both the ref and the commit it resolved to are recorded.
- A project that is a subdirectory of a repository gets a worktree of the whole repository; processes and agents use the same subdirectory inside it.
- When a task has an active worktree, its criteria processes and its agent run in the corresponding directory inside the worktree, and the agent's prompt says it works on a separate branch and should commit there without merging or pushing.
- `londok task review` shows uncommitted changes, commits on the branch, and the diff since the base, and prints the commands to merge the branch. Londok never commits, merges, pushes, resets, or cleans.
- Removing a worktree with uncommitted or untracked changes is refused unless `--force` (CLI only; the TUI never forces), and a forced removal is recorded with the number of discarded changes. Branches are never deleted automatically; `--delete-branch` uses `git branch -d`, which refuses unmerged branches. A worktree whose directory was deleted by hand is cleaned out of Git's records with `git worktree prune`, which only affects records of missing directories.
- `internal/git` runs `git -C <dir> ...` from argument lists with `GIT_TERMINAL_PROMPT=0`, `LC_ALL=C`, and `GIT_OPTIONAL_LOCKS=0`; refs from users are passed after `--end-of-options`. It uses the user's Git configuration; tests use an empty one.
- Worktree records live in the task database (migration 2); creation and removal are task history entries.
- `doctor` reports git and whether each project is in a repository, as warnings: nothing else needs Git.

**Limitations:**
- Claude Code asks whether to trust each new worktree directory the first time an agent starts there.
- Dependencies that are not committed (for example `node_modules`) are not present in a new worktree; install them with a process of your own.
- A process definition has one active run at a time, so the same process cannot run in the repository and in a worktree simultaneously.

## ADR-013: Multi-agent orchestration (M7)

**Status:** Accepted (2026-11-24)

**Decisions:**
- Tasks can depend on other tasks of the same project (`londok task depend <task> --on ...`, migration 3). A dependency that would create a cycle is refused; the check runs inside the database transaction that adds it.
- Readiness is a pure function (`domain.Assess`) of a task, its dependencies, and its sessions. A task is ready when it is pending or assigned, has an assignee, every dependency is `completed` (reviewed by the user, not merely finished by an agent), and it has never had an agent session. Otherwise the reason is shown: waiting for a dependency, blocked (by the user, or a dependency failed or was cancelled), unassigned, needs review (a session ended), needs attention (a session failed or an agent could not be started), or in progress without a session.
- `app.Orchestrator` keeps no plan: each step recomputes readiness from the task database and the running sessions, then starts agents on ready tasks in dependency order while fewer than `orchestration.max_agents` (config, default 2, 1–16) sessions run. All running agent sessions count, including ones started by hand. Recorded sessions mean a task is never started twice, even after Londok restarts.
- Every orchestrated task works in its own worktree, created if needed; tasks whose project cannot have one (not a Git repository, conflicting branch or directory) are blocked with the reason.
- Agent sessions started for a task run as their own process instance (`<agent>.t<task>`), so several tasks assigned to the same agent definition can run in parallel.
- Handoff: an agent's first prompt lists the tasks it builds on, with their state and branch, and says if a branch is not merged into the code the task starts from; the run plan shows the same warning. Worktrees still start from the checked-out branch, so the user merges reviewed work first.
- When a task's session ends, the run verifies its process criteria once, in the background, as evidence.
- Runs happen only in the TUI (`o` for the Run view, `R` to start or pause), because agent sessions live only as long as the Londok process (ADR-005). Starting a run asks for confirmation and lists the tasks that would start, their agents and permission modes, and merge warnings. The Run view has an inbox of agents waiting for input (`i` attaches to the longest-waiting). `londok task graph` shows the plan from the CLI, without running sessions.
- Never automatic: merging, pushing, removing worktrees, forcing, completing or failing or blocking tasks, and retrying failed starts or sessions. Pausing a run leaves running agents alone.

**Limitations:**
- Headless agents are still deferred, so every orchestrated agent is an interactive session whose permission prompts the user answers through the inbox. (Resolved by ADR-014: headless agents can be orchestrated and need no inbox answers.)
- Readiness is checked every agent poll (500 ms); there are no priorities beyond dependency and ID order.
- A run stops when the TUI exits; starting it again resumes from the recorded state.
- With several sessions of one agent definition running, the Workspaces view shows that agent's most recently started session; the Run view lists each task's session.

## ADR-014: Headless agents

**Status:** Accepted (2026-11-24)

**Verified against Claude Code 2.1.311** (two runs with the cheapest model, capped with `--max-budget-usd 0.05`, in a temporary directory):
- Hooks run in print mode (`-p`) as in interactive sessions; the prompt after `--` is accepted, including one starting with `-`.
- With `--permission-prompts none`, an action needing approval triggers `PermissionRequest` and is denied at once; no `PermissionDenied` event follows.
- The process exits 0 even when the agent could not do what it was asked. Exit status says the session ended, not that the work succeeded.
- The model may use a different tool than expected (it wrote a file with `Bash` rather than `Write`), so `allowed_tools` must name the tools the agent actually needs.

**Decisions:**
- Agents may have `mode: headless`. A headless session runs `claude --print --permission-prompts none` with the task as its prompt, as a managed process (no PTY, stdin from `/dev/null`). Only `allowed_tools` and the permission mode grant actions; nothing is ever approved on the fly. `bypassPermissions` stays rejected.
- `max_budget_usd` caps a headless session's spend (`--max-budget-usd`); it applies to headless agents only. `doctor` warns about a headless agent without one. Londok sets no default budget.
- Headless agents need a task: they cannot `auto_start`, and starting one without a prompt is refused. The prompt adds a note that nothing can be approved during the run.
- State comes from the same hooks as interactive sessions, with two differences (`domain.NextAgentStateFor`): a permission request is recorded as denied (`Denied`, shown as "denied: Bash") and the agent keeps working, never waiting for input; and the session ends `completed` on exit 0 (or after `SessionEnd`), `failed` on a failing exit. `completed` means only that the session ran to its end.
- `londok task work <task>` runs a headless agent in the foreground: it streams the agent's output, stops it on Ctrl-C, verifies the task's process criteria when it ends, and leaves the task for review. Interactive agents are still started from the TUI. Headless agents can also be started from the TUI (`w`) and by multi-agent runs, which then need no inbox answers.

**Limitations:**
- Only the final text of a headless session is shown (Claude Code's default text output); intermediate steps are visible through the agent state and the hook events.
- Denials are known only by tool name.

## ADR-015: Creating and editing tasks in the TUI

**Status:** Accepted (2026-11-24)

**Decisions:**
- The Tasks view opens a form to create a task (`n`) or edit the selected one (`e`): project, workspace, title, description, criteria, assignee, and dependencies. `tab`/`shift+tab` move between fields, `←`/`→` choose, `ctrl+s` saves, `esc` cancels; a project's only workspace is preselected. Errors keep the form open.
- Criteria are one per line; a line `run:<process> <text>` is verified by running that process. Editing keeps existing criteria and adds new ones, matching `londok task edit`. A task's project and workspace cannot be changed.
- Saving goes through the same task service as the CLI (create or edit, then assign, then dependencies), so validation and history are identical.
- Text fields use `charm.land/bubbles/v2` v2.2.1 (`textinput`, `textarea`), which brings small transitive modules including clipboard support.
- `ctrl+s` reaches Londok in a real terminal because the TUI runs in raw mode, where flow control is off (checked in an end-to-end test).

## ADR-016: Registering projects from the CLI

**Status:** Accepted (2026-11-24)

**Decisions:**
- `londok project add <name> <path> [--workspace <name>]`, `update <project> [--name] [--path]`, and `remove <project>` change the config file; there is no separate project registry. `list` and `inspect` already existed.
- The file is edited surgically: only the lines of the project concerned change, so comments, blank lines, quoting, and indentation elsewhere are kept. Positions come from parsing the file as YAML nodes. Projects written in flow style (`[{...}]`) or other unexpected layouts are refused with a request to edit by hand.
- Every edit is checked before it is written: the result must parse as a valid configuration that differs from the original exactly as intended (other projects and settings unchanged). The file is replaced atomically, keeps its permissions, follows a symlink to its target, and is not replaced if it changed after it was read. A missing file is created by `add` (mode 0600).
- `add` resolves the path (absolute, `~/`, or relative to the current directory) and requires an existing directory. Duplicate names are refused; a path already registered under another name is allowed with a warning. `--workspace` adds a starter workspace with an interactive shell (`$SHELL`) and a Claude Code agent with manual permissions.
- `remove` never touches the project's files and is refused while the project has open tasks or active worktrees; closed tasks stay in the task history.
- A project with tasks cannot be renamed (tasks, worktrees, and history refer to it by name), and one with active worktrees cannot be moved.
- The checks live in `app.ProjectService`, behind an `app.ProjectConfig` port that `config.File` implements, so the TUI can use them (M9).
- A Londok that is already running keeps the configuration it loaded until restarted. (Amended by ADR-017: changes made in the TUI take effect at once; CLI changes still reach a running TUI only after a restart. Amended by ADR-026: the CLI asks a running daemon to reload.)

## ADR-017: Projects in the TUI, help popup, and output scrolling

**Status:** Accepted (2026-11-24)

**Decisions:**
- In the Workspaces view, `n` opens a form to add a project (name and path suggested from the directory Londok was opened in; starter workspace `dev` unless cleared) and `D` removes the selected project after confirmation. Both go through `app.ProjectService`, so the CLI's checks apply. Renaming and moving stay CLI-only.
- Changes take effect without a restart: after a change, `ProjectService` reads the projects back from the config file and hands them to the workspace and task services (`SetProjects`, guarded by a lock), and the TUI rebuilds its list. Running processes keep the definitions they were started with. A project with running processes or agents is not removed.
- Projects without workspaces are listed, as "(no workspaces)", so they can be seen and removed.
- Without a config file the TUI opens empty and offers to add a project; adding one creates the file. An invalid config file still stops Londok, so it is never overwritten.
- `?` opens a help popup over the current view in every view, grouped by section and scrollable; `esc`, `q`, or `?` closes it. The keys live in one table per view (`internal/tui/keymap.go`) that also provides the footer hints, and a test presses every listed key to check that its view handles it. The popup is drawn with Lip Gloss layers over the view.
- `m` shows the last message in full; the footer marks a message with more lines than it shows.
- The output pane scrolls with `pgup`/`pgdn`, `home` (oldest), and `end`/`G` (follow). While scrolled, new output does not move the view, and the title says how many newer lines there are.

## ADR-018: Workspaces and processes in the TUI

**Status:** Accepted (2026-11-25)

**Decisions:**
- In the Workspaces view, `n` opens a menu to add a project, a workspace in the selected project, or a process in the selected workspace; `D` opens a menu to remove the selected process (when the process pane is focused), workspace, or project; `e` edits the selected process. A menu with one choice runs it directly. Agents are not edited here yet (added in M12, ADR-020).
- A new workspace needs something to run, so it starts with a shell, and optionally a Claude Code agent with manual permissions, as in ADR-016.
- The process form takes the command as one line, split into executable and arguments the way a shell quotes words (`app.SplitCommand`), but run without a shell. Shell syntax (`&&`, `|`, `>`, `$VAR`, ...) is passed on literally; the form warns about it and suggests running a shell explicitly (`bash -c '...'`). Processes added from the TUI default to `auto_start: false`.
- Suggestions come from the project's `package.json` scripts, run through the package manager named in `packageManager` or found from a lockfile (in the project or a parent directory up to the repository root), and from `Makefile` targets (`internal/detect`, which only reads files, at most 1 MiB each). Commands the workspace already runs are not suggested.
- The YAML editor of ADR-016 works on nested lists (projects, workspaces, processes) with the same checks: only the entry concerned changes, and the result must read back exactly as intended. Editing a process rewrites its entry: comments above it are kept, comments inside it are dropped, and the form warns first.
- Rules: a running process can be edited (it keeps running as before and is marked "changed: restart to apply" until it is restarted) but not renamed or removed; a workspace keeps at least one process or agent; a workspace with running processes, or used by open tasks (as their workspace or through their assigned agent), is not removed; a process's working directory must exist. Changes take effect without a restart.
- Env values are written to the config file as entered.

## ADR-019: Multi-pane layout, colored output, and process details

**Status:** Accepted (2026-11-25)

**Decisions:**
- The Workspaces view has a header (the views as tabs, the selected workspace, and counts of running and failed processes and of agents waiting for input), four numbered panes on the left, a main pane on the right, and a two-line status bar whose keys follow the focused pane. The left panes are Projects (foldable with `←`/`→`, with each project's Git branch and number of changed files, refreshed every 10 s), Processes, Agents (now separate from processes), and Tasks (the selected project's open tasks; `enter` opens one in the Tasks view). `1`–`4` and `tab`/`shift+tab` move between panes. Panes get room for their lines and share what is left; on short screens the Tasks pane, then the Agents pane, is hidden. Pane titles are drawn in the border, as in lazygit.
- The main pane shows the output, or details (`i`), of the process or agent last selected in its pane. Its title carries the run, PID, uptime, an agent's state, and "changed: restart to apply"; list rows use short marks so narrow panes stay readable. `z` zooms it to the whole screen, `/` filters lines (matches highlighted), `w` wraps long lines, and `esc` clears both.
- Colors come from a palette for dark and for light terminals, chosen from the background color the terminal reports; colors are given in full and reduced by Bubble Tea to what the terminal supports. The selected row has a subtle background instead of reverse video.
- Process output keeps its colors: only color and text-attribute sequences (SGR) are kept; cursor movement, screen clearing, OSC, and control characters are removed, and text before a carriage return is replaced by what follows it, as progress bars expect. Every colored line ends with a reset. Lines written to stderr are marked with a red bar.
- Programs write to pipes, so most turn colors off; Londok sets `FORCE_COLOR=1` and `CLICOLOR_FORCE=1` for managed processes unless the definition sets them, sets `NO_COLOR`, the user's environment has `NO_COLOR`, or the process has `color: false` (`domain.ProcessDefinition.NoColor`; also a choice in the process form). Agents are not affected. Log files therefore contain color sequences; the CLI removes them when its output is not a terminal.
- Resource use is measured per process group from `/proc` on Linux (`internal/procstat`), every second, for running processes only, and kept for two minutes; the Info tab draws CPU (share of one core) and memory as braille graphs. Elsewhere the Info tab says it is Linux-only.

## ADR-020: Agents in the TUI, notifications, mouse, and Londok's look

**Status:** Accepted (2026-11-25)

**Decisions:**
- Agents are added (`n`, then `a`), edited (`e` in the Agents pane), and removed (`D`, then `a`) in the TUI, through `app.ProjectService` and the YAML editor of ADR-016/018. The form offers the provider, interactive or headless, the permission modes in order of how much they allow (`manual`, `plan`, `dontAsk`, `acceptEdits`, `auto`; never `bypassPermissions`), model, allowed tools, a budget (headless only; $1.00 by default), working directory, and auto start (interactive only). New agents default to `manual` and no tools. The permission mode is always written to the file.
- What a definition lets the agent do without asking is judged by its provider (`AgentProvider.Risks`), so provider-specific rules stay out of the domain. For Claude Code: `acceptEdits` and `auto` (high), unrestricted `Bash` (high), and for headless agents a missing budget or no allowed tools. The form shows them as you edit; saving asks for confirmation of any risk marked for confirmation that the change introduces (not of ones the agent already had).
- The rules follow processes: a running agent can be edited (marked "restart to apply") but not renamed or removed; an agent with open tasks assigned keeps its name and is not removed; a workspace keeps at least one process or agent.
- Notifications: when an agent starts waiting for input, a headless session ends, or a process fails without being asked to stop, Londok rings the terminal bell and, while the terminal is not in front (focus reporting) or a session is attached, shows a desktop notification with `notify-send` (Linux and BSDs) or `osascript` (macOS), with the text as arguments and never through a shell or AppleScript source. If the tool fails, desktop notifications are turned off for the session with a message. `ui.notify`: `bell`, `desktop`, `both` (default), or `off`.
- Mouse support (`ui.mouse`, on by default): a click selects a pane and row, or a view or Output/Info tab; a second click on the same row within 400 ms acts like `enter`; the wheel scrolls the output or moves through a list, and scrolls the help popup. Positions come from the geometry the view is drawn with. While mouse support is on, selecting text in the terminal needs Shift.
- Londok's look: teal palettes for dark and light terminals, and a header that starts with a teal "◆ londok" block. `ui.theme`: `auto` (default; from the background the terminal reports), `dark`, or `light`.

## ADR-021: Dependencies, readiness, and automatic restarts

**Status:** Accepted (2026-11-25)

**Decisions:**
- A process may list `depends_on` (processes of the same workspace; unknown names, itself, and cycles are configuration errors) and a `ready` check: exactly one of `port` (a TCP connection to localhost succeeds), `http` (a GET answers 2xx), or `log` (a line of its output contains the text), with a `timeout` (default 30 s, at most 10 min). There is no check that runs a command, so readiness never needs a shell. A process without a check is ready once it has run for the startup grace period.
- Readiness is tracked per run, apart from the process state (`domain.ProcessRuntime`), and shown in the TUI: "waiting for db", "not ready yet", "ready", "not ready".
- A workspace that uses `depends_on` starts in dependency order (`app.WorkspaceService.startOrdered`): a process starts once its dependencies are ready, and dependencies are started even if they are not `auto_start`. When a dependency ends or does not become ready in time, the processes depending on it, directly or not, are not started and are reported, and the processes already started **keep running**, so the problem can be looked into (the earlier all-or-nothing start still applies to workspaces without dependencies). A dependency that ended but will be restarted is waited for until Londok gives up on it.
- Starting one process whose dependencies are not running returns `app.DependenciesError`; the TUI asks whether to start them too.
- `restart: on-failure` restarts a managed process that fails; `always` restarts it whenever it ends. A process Londok was asked to stop is never restarted. The delay doubles from 1 s up to 30 s; after 5 restarts within 10 minutes Londok gives up and says so. Starting a process by hand starts the count over. Stopping it (`d` also cancels a pending restart), stopping its workspace, or quitting cancels pending restarts. Interactive processes cannot restart.
- Restarts and log checks follow the supervisor's events in the application layer; the supervisor is unchanged. A crash of a process that restarts rings the bell only; giving up also sends the desktop notification.
- The CLI's foreground `workspace start` reports processes that did not start, and follows each process's latest run, so a restarted process counts as running.
- The process form edits `depends_on`, the ready check (`port 5432`, `http <url>`, `log <text>`, optionally followed by `timeout 60s`), and the restart policy, so editing a process keeps them. A process others depend on cannot be removed or renamed.

## ADR-022: Workspaces, processes, and agents from the CLI

**Status:** Accepted (2026-11-25)

**Decisions:**
- `londok workspace add/remove`, `londok process add/edit/remove/suggest`, and `londok agent add/edit/remove` change the config file through `app.ProjectService`, so the TUI's checks and the YAML editor's guarantees apply (ADR-016, ADR-018, ADR-020, ADR-021). Names are separate arguments: `<project> <workspace> <name>`.
- A process's command comes after `--` and is passed on word for word, never through a shell; shell syntax in it gets the same warning as in the TUI. `--script <name>` makes the process from a project script (`process suggest` lists them).
- `edit` changes only what is given: flags for settings, a new command after `--`. A list is cleared with an empty value (`--depends-on ""`); `--env KEY=VALUE` sets and `--unset-env KEY` removes variables.
- Agent risks (ADR-020) are always printed. Risks that need confirmation and are new to the agent are asked about on a terminal; otherwise the command is refused unless `--yes` is given, so a script cannot quietly let an agent do more. New headless agents get the same $1.00 budget as in the TUI.
- Commands report that a running Londok sees the change after a restart. Without a daemon (ADR-005), the CLI cannot see processes or sessions running in an open TUI, so its checks for running processes and agents do not apply there; the checks on tasks, dependencies, and the configuration do. (Amended by ADR-026: a running daemon is asked to reload.)

**Amendment (2026-11-30): an agent's env.** Agents take `env` as processes do (`agents[].env`; `--env`/`--unset-env` on `agent add/edit`; an Env field in the TUI's agent form): literal overrides on top of the inherited environment, with the same name checks. The case that prompted it is a second account of one provider, such as Claude Code with `CLAUDE_CONFIG_DIR`, so each account is its own agent with state, tasks, and permissions. The provider's own variables (opencode's `OPENCODE_CONFIG_CONTENT`, `LONDOK_AGENT_EVENTS`) are not overridable: a launch that tries is refused, checked at launch so the configuration package knows nothing about providers. opencode lists its agents with the agent's env, so `provider_agent` is checked against the configuration the session will use. A conversation the account started outside Londok (such as a Claude Code background session resumed in the agent) has no Londok hooks, so the agent shows `idle` while it works there; one started in the agent reports its state (verified on 2026-11-30 with Claude Code 2.1.311). Detecting agents started by hand in a shell was considered and not planned (ROADMAP, Open items).

## ADR-023: Interactive processes shown in the main pane

**Status:** Accepted (2026-11-25). Amends ADR-009.

**Context:** The main pane showed an interactive process's line log. Full-screen programs such as Claude Code redraw in place with cursor movement and rarely end a line, so their pane looked frozen while they worked. Showing what such a program draws needs a terminal emulator.

**Spike** (Claude Code 2.1.311, bash, vim): `github.com/charmbracelet/x/vt` v0.1.0 rendered all three as in a real terminal (colors, wide characters, box drawing, alternate screen, carriage-return progress). It parses about 5 MB/s and renders a screen in under 0.2 ms. Its key encoder does not support the kitty keyboard protocol or modifyOtherKeys, so Shift+Enter is lost; that matters only for typing through it, which this decision does not add.

**Decisions:**
- `internal/supervisor` feeds every interactive process's output to an `x/vt` emulator, which keeps its screen (no scrollback), whether or not a client is attached. It is an established library, not an emulator of Londok's own (PRD §8). Managed processes are unchanged.
- The emulator answers the program's terminal queries (cursor position, modes) while no client is attached; an attached client's terminal answers instead. The supervisor resizes the emulator with the PTY.
- `app.Supervisor` gains `Screen` (rows with SGR sequences kept, like log lines) and `ResizeTerminal` (refused while a session is attached, which owns the size then).
- The TUI shows a running interactive process (a shell, an interactive agent) as its screen, refreshed every 100 ms, and fits its terminal to the main pane, also after zooming or detaching. Processes started from the TUI start at that size. Scrolling up (`pgup`, `home`, the wheel) or filtering shows the line log; `end` returns to the screen. A process that ended keeps showing its last screen, without resizes, while the supervisor keeps the run; one that never launched shows its log.
- Attach is still the full-terminal handoff of ADR-009, sized to the whole terminal.

**Consequences and limitations:**
- Interactive programs see a terminal the size of the pane, and get a resize when attached and when detached.
- Output of interactive processes passes through the emulator before the line log and the attached client, so a program writing faster than about 5 MB/s is slowed, as by a slow terminal.
- The emulator's answers make programs see a capable terminal before anyone attaches; the attached terminal may support less.
- Typing in the pane without attaching is not part of this decision.
- **Amended (2026-11-27):** interactive programs get `TERM=xterm-256color` and `COLORTERM=truecolor`, which describe the emulator they talk to, instead of whatever terminal the daemon was started from (a definition's `env` may still set them), as tmux does for its panes. And the TUI uses 24-bit color when `COLORTERM` is `truecolor` or `24bit`: detection from the terminal's name took tmux for 256 colors even with `COLORTERM=truecolor`, rounding every color a program such as Neovim drew (measured: 0 of 253 colors sent as 24-bit before, 252 of 252 after). Still open: the emulator answers queries for the terminal's colors with black and white, so programs that pick a dark or light variant from them may pick wrong.

## ADR-024: Typing into interactive processes from the main pane

**Status:** Accepted (2026-11-25). Follows ADR-023.

**Context:** With the screen shown in the main pane (ADR-023), attaching with the whole terminal just to type a line is a detour. Typing in the pane conflicts with Londok's single-letter keys, so it needs a mode.

**Decisions:**
- Two modes. `enter` (or a click on the screen) on a running interactive process starts typing mode; every key and paste then goes to the program, including `Esc`, `q`, `:`, and `Ctrl-C`. `Ctrl-]` leaves; pressed twice within 300 ms (as when attached) it is sent to the program; another key soon after a single press leaves and acts as a Londok key, so `Ctrl-]` then `3` goes to the Agents pane. Clicking outside the main pane leaves; typing also ends when the process ends or a write fails. A vim-like command line was rejected: the program needs `:` and `Esc`.
- `a` attaches with the whole terminal as before (ADR-009); `enter` no longer attaches.
- The TUI encodes keys as an xterm-compatible terminal does (`internal/tui/input.go`), following the modes the program set: application cursor keys, bracketed paste, and the kitty keyboard protocol's "disambiguate" flag. Shift+Enter is sent as `ESC CR`, which Claude Code reads as a newline. `x/vt`'s encoder was not used: it lacks those keys and would bring its key type into the application port. The encoder lives in the TUI rather than `internal/terminal`, which does not depend on Bubble Tea.
- `app.Supervisor.Screen` returns a `TerminalScreen` (rows, cursor, input modes from the mode tracker); `WriteTerminal` sends input. Writes run in the TUI's update loop, keeping keys in order, and fail after 200 ms when the program does not read its input instead of freezing the TUI. They are refused while a session is attached.
- The mouse wheel over the screen goes to a program that asked for mouse events (Claude Code, vim, htop), whether or not keys are typed into it, at the cell under the pointer (SGR encoding, or the original one when the program did not ask for SGR), so the program scrolls its own view, as in a terminal or tmux. Over a program that did not ask, the wheel scrolls Londok's output as before (or does nothing while typing).
- While typing, the pane's border is highlighted, its title starts with `TYPING`, the program's cursor is drawn, the status bar names the process, and the screen is read again 20 ms after each key.

**Limitations:**
- Kitty keyboard flags other than "disambiguate" (such as reporting all keys as escape codes) are not supported; keys they would change are sent as without them.
- Clicks and drags are not sent to the program, only the wheel. (A program without mouse events, such as a shell, scrolls back through its scrollback since ADR-025.) Changed by the amendment below.
- Keys that the user's terminal does not report distinctly to Londok (for example Shift+Enter in a terminal without the kitty protocol) cannot be sent; Alt+Enter also gives a newline in Claude Code.

**Amendment (2026-12-08): clicks and drags.** Claude Code's jump-to-bottom arrow and Neovim (`mouse=nvi`) could not be clicked: only the wheel reached them. Now a left, middle, or right click in the focused cell goes to a program that asked for mouse events (modes 1000, 1002, 1003; SGR 1006 or the original encoding), with Shift, Alt, and Ctrl, and starts typing into it. Its release, and motion while it is held if the program asked for that (1002 or 1003, `TerminalInputModes.MouseDrag`), follow it there, held inside the cell, even past its edge. A click on another cell only focuses it; one on the cell's border (its Output and Info tabs), or while the cell shows scrollback, the log, a filter, or Info, is the TUI's as before, since its cells are not the program's. Motion without a button (hover, 1003 alone) is not sent: the TUI would have to ask for every mouse move. Shift+drag still selects text in the user's terminal.

## ADR-025: Scrollback, one-line prompts, and a startup fix (M16)

**Status:** Accepted (2026-11-26)

**Decisions:**
- The TUI draws nothing until it knows the terminal's size. It used to draw a first frame for a guessed 100×30 terminal, which flashed a different layout and made `TestTUIMouseAndAgents` click where that frame, not the real one, had the agent's row (the test failed intermittently under `-race`, also before M15).
- Each interactive run's emulator keeps a scrollback of 500 lines on the main screen; the alternate screen has none. `Screen` takes how far to scroll back and reports the scrollback's length, whether the alternate screen is in use, and the scroll applied. The supervisor now guards a plain `vt.Emulator` with its own mutex, so the screen and its scrollback are read together.
- Measured cost: the emulator keeps each cell with its style, about 7 KB per line of typical output and 25 KB per full 200-column line, so 500 lines cost about 4–13 MB per run that writes to the main screen. Full-screen programs (Claude Code, vim) add nothing. 1000 lines (12–32 MB) was judged too much.
- In the main pane, a program on the main screen (a shell, a test runner) scrolls back with `pgup`/`pgdn`, `home`, and the wheel, also while typing; `end`/`G` and typing return to the bottom; the title says how far it is scrolled. A program that asks for mouse events still gets the wheel (ADR-024). For full-screen programs, `pgup` still shows the line log; for every program, the filter (`/`) does.
- `p` sends one line to a running shell or interactive agent, without typing mode: pasted (bracketed if the program asked) and followed by Enter, through `WriteTerminal`. It is refused while the agent asks for permission, checked when the prompt opens and again when it is sent, because text sent to a permission dialog could answer it. TUI only, until a daemon lets the CLI reach sessions (M17).
- Text inputs (the filter and the prompt) now take every key, including `q`, `?`, and `m`, which were caught by the global keys before (so a filter could not contain them).

**Limitations:**
- Scrollback lines keep the width they were written at; after a resize they are cut, not reflowed.
- The CLI tests share a temporary task database set up in `TestMain`, so `go test -count=N` with N > 1 fails on tasks left by the previous run; repeat with separate `-count=1` runs.

## ADR-026: Supervisor daemon (M17)

**Status:** Accepted (2026-11-26); M17a implemented. The design is in `docs/design/M17-supervisor-daemon.md`. Implements ADR-005 Option B.

**Decisions:**
- A daemon in the same binary (`londok daemon run`) owns the supervisor and the `WorkspaceService`: processes, PTYs, emulators, logs, agent sessions and their events, restarts, and readiness. The TUI and the CLI are clients. Configuration editing and the task database stay in the clients; the daemon records agent sessions. The orchestrator still runs in the TUI (M17b decides whether it moves).
- **One daemon per configuration file**: its socket is `<hash of the config's absolute path>.sock` in `$XDG_RUNTIME_DIR/londok` (or `run` in the state directory), so `--config` never mixes two configurations. A lock file next to it allows one daemon; the directory is 0700, the socket 0600, and the daemon checks the peer's user ID.
- The TUI and the commands that run things (`workspace start`, `task work`) start the daemon when none answers, in a session of its own with its output in `$XDG_STATE_HOME/londok/daemon.log`. It exits after a minute with no process running and no client connected, on `londok daemon stop` (which stops its processes, asking first unless `--yes`), and on SIGTERM, SIGHUP, or SIGINT (stopping its processes).
- Protocol: JSON lines on the Unix socket, standard library only. A control connection carries calls matched by ID, with cancellation (the client still waits for the daemon's answer, so a cancelled workspace start reports its rollback); a result is sent with an error when there is one (a failed start still lists what it skipped). Errors keep the `app.Err...` sentinels and `*app.DependenciesError` for `errors.Is`/`errors.As`. Events and attach each use a connection of their own. A handshake carries the protocol version; a mismatch is refused with advice to run `londok daemon restart`, never restarted on its own. Calls without a context time out after 10 s.
- `app.Runtime` is the seven methods the task, orchestration, and project services use; `WorkspaceService` and the client implement it. `WorkspaceService.StopAll` stops everything and leaves the service usable.
- Quitting the TUI asks: leave the processes running (`enter`, the default) or stop them all (`s`). Closing the terminal leaves them running. A lost connection to the daemon is reported in the TUI.
- New commands: `process list [project [workspace]]`, `process logs <run> [-n N] [-f]`, `process stop <run> [--force] | --orphans`, `workspace stop <project> <workspace> [--force]`, `workspace start --detach`, `daemon run|status|stop|restart`. A run is `project/workspace/process#run`, or `project/workspace/process` for its latest. These commands never start a daemon: with none, nothing runs.
- Configuration changes from the CLI ask a running daemon to reload; an open TUI's lists still change only after a restart.
- With the orchestrator still in the TUI (M17b decides), several TUIs can share a daemon. One multi-agent run goes at a time per configuration: starting a run takes a lock next to the daemon's socket (`<hash>.sock.run.lock`), released when the run is paused or that TUI exits; another TUI is told a run goes on elsewhere. Otherwise two runs could start an agent on the same ready task.
- Since the daemon remembers ended sessions, a TUI opened later sees them: the orchestrator does not run a task's criteria again if they already ran after the session ended (their evidence is newer), so evidence is not doubled.
- **Crash recovery**: the daemon keeps a run registry (`<hash>.runs.json` in the state directory) of running processes with their PID, the start time from `/proc/<pid>/stat`, and the agent session they carry, rewritten on every change and every second. A new daemon, `process list`, and `daemon status` (also with no daemon) report a recorded process that still runs with the same start time as **orphaned**; it is never adopted and only stopped on request (`process stop --orphans`), by signalling its process group (SIGTERM, then SIGKILL after 10 s), checking before each signal that the leader is still the recorded process. A reused PID never matches; a zombie counts as ended. Agent sessions found in the registry are recorded as `unknown`.

**Limitations:**
- Crash recovery reads `/proc`, so it works on Linux only; elsewhere no orphan is reported.
- A process started less than a second before the daemon was killed may be missing from the registry.
- The multi-agent run pauses while the TUI is closed (M17b); its agents keep running.
- Notifications need the TUI; nothing notifies while it is closed.

**Amendment (2026-11-30): stopping a daemon of another version.** A handshake that finds another protocol version is reported as `daemon.MismatchError`, with the daemon's version; daemons of every version send their protocol when refusing. Such a daemon cannot be asked what runs, so `daemon stop` and `daemon restart` find its PID from the socket itself (`SO_PEERCRED`, checked to be the same user), ask for confirmation (or `--yes`) without the number of processes, and send it SIGTERM, which it handles as `daemon stop`: its processes are stopped first. Before this, a protocol change would have left `daemon restart`, the command its message names, refused like any other. Linux only, as the peer credentials are; elsewhere the message says to stop it with `kill`.

## ADR-027: Workbench (M18)

**Status:** Accepted (2026-11-27). The design is in `docs/design/M18-workbench.md`.

**Context:** a day's work needs an editor, an agent, a dev server, and a Git tool side by side; with one process in the main pane, Londok needed tmux or herdr beside it. Free tiling, though, is what herdr is; Londok keeps its focus on workspaces, processes, agents, and tasks.

**Decisions:**
- The main pane holds one to four cells, each showing a process or an agent of the selected workspace as the main pane did (screen, output, scrollback, typing, the wheel). Layouts come from five presets (`L`): single, side by side, stacked, main + 2, grid. The main split's ratio cycles through 50/50, 60/40, 70/30 (`=`). `]`/`[` move the focus, `b` hides the left panes, `z` zooms the focused cell; a click focuses the cell under it, and the wheel acts on the cell under the pointer.
- The focused cell always shows the selection in the left panes, both ways: selecting fills it, and focusing a cell selects what it shows. So every existing key about a process acts on the focused cell, unchanged. Only the focused cell shows the Info tab and the hints in its title.
- **Amended (2026-11-27):** an empty cell, when focused (`]`, `[`, a click), gets the first process or agent, in configuration order, that no shown cell shows yet; only when every one is shown does it show the selection, with a message. The wheel never moves the focus to an empty cell. At first an empty cell took the selection, which the cell just left already showed: pressing `]` through a grid, or scrolling over its cells, made all four show one process, and the duplicates were saved. Layouts read from the database now show a process once, in its first cell.
- A layout is a tree inside (`presetTree`); presets are the only way to build one in M18. Free splitting, closing and swapping cells, and dragging borders can follow on the same tree.
- Cells smaller than 20×5 inside are not allowed: `L` skips a preset that would make them, and a window too small for the layout shows the focused cell alone. With several cells in a main pane narrower than 100 columns, the status bar suggests `b`, `=`, or `z`.
- Every shown interactive process is resized to its cell and its screen read each tick; one shown in two cells takes the focused cell's size only, so the two do not resize it back and forth. Each shown cell receives its own run's output.
- Each workspace has its own workbench, kept in the task database (migration 4, `ui_layouts`) as a JSON document with its own version: preset, ratio, focus, and each cell's process or agent by name. Documents of another version, an unknown preset, or that do not parse are ignored (the workspace starts with one cell). A change is saved once it stayed unchanged for a second, in the background, and what is left when the TUI quits; the database never replaces a newer change with an older one. Without the database, layouts last for the session. Removing a workspace or project removes its layouts, and renaming a project carries them over (`app.LayoutStore`, best effort).

**Consequences:**
- An older Londok refuses the database once migration 4 ran; after upgrading, run `londok daemon restart`.
- Hiding the left panes and zooming are for the session, not saved.

**Amendment (2026-11-30): less room for Londok itself.** Compared with tmux and herdr, the Workspaces view kept five lines from what a cell shows (a header, the cell's border, and two status lines). Now:
- One status line instead of two. It shows, in order: typing (`TYPING into nvim · Ctrl-] leave ...`), the filter being typed, the composer's keys, a message for 8 seconds after it was set (`m` shows the last one later), and otherwise the keys for the focused pane. The hint that cells are narrow is gone; the keys name `b` and `z`.
- Zoom (`z`) shows the focused cell on the whole screen without the header or a border, above the status line, which says what the cell shows (its title, as in the border otherwise), how many agents wait for an answer, and how to leave the zoom. A program shown there gets the terminal's width and its height less one line, as under tmux. The view tabs are not clickable while zoomed: the top row is the program's.
- The cell titles' details (run, PID, uptime, hints) and the left panes are unchanged; in a layout of several cells, borders still show which one is focused. The Tasks and Run views keep their status lines.

## ADR-028: opencode, the second agent provider (M19)

**Status:** Accepted (2026-11-28). Verified against opencode 1.18.29 with a free model (`opencode/deepseek-v4.1-flash-free`), first directly (a spike in a temporary directory with opencode's data and state isolated) and then through Londok.

**Context:** opencode is installed and used beside Claude Code. One adapter gives Londok every model opencode can reach (its own free models, DeepSeek, and others after `opencode auth login`). opencode has agents of its own (`build`, `plan`, ones the user makes), and its default permissions allow everything.

**Decisions:**
- A provider `opencode` in `internal/agent/opencode`, behind `app.AgentProvider`. A definition chooses one of opencode's own agents with `provider_agent` (default `build`); `model` is required, as `provider/model`, since opencode's own default may be a provider without credentials. `max_budget_usd` is refused: opencode cannot cap a session's spend, which `doctor` and the agent's warnings say.
- **Events from a plugin.** Londok writes its plugin (`plugin.js`, embedded) next to the session's event file and loads it through `OPENCODE_CONFIG_CONTENT`, which opencode merges last, after the user's and the project's configuration; nothing is installed into the user's opencode configuration. Its `plugin` list is added to the user's plugins, not put in their place. The plugin appends one line per event to `LONDOK_AGENT_EVENTS` (opened without creating it): event names, session IDs, and tool or permission names, never prompts or output. It records `ready` when loaded, `prompt` (`chat.message`), `tool.before`/`tool.after`, and `session.created|status|idle|error`, `permission.asked|replied`, and `question.asked|replied|rejected`, marking events of sessions with a parent (subagents). opencode started by the session's own tools inherits the environment; the first opencode to load the plugin claims the session (`LONDOK_OPENCODE_OWNER`), so nested ones record nothing.
- Mapping: `ready` → session started (idle); `prompt` → prompt submitted; `session.status` busy or retry, and permission or question replies → working (`domain.AgentEventWorking`, added for this); `session.idle` or status idle → idle; `permission.asked` and `question.asked` → permission required; `session.error` → detail only. opencode has no session end event: the process's exit ends the session, as for Claude Code's headless runs.
- **Session IDs come from opencode.** It assigns its own (`ses_…`), so `AgentLaunch.SessionID` is empty and the first main session's event tells Londok; the session record is written then, under opencode's ID (or Londok's own if no event ever came). A later prompt in another session is followed, as ADR-010's amendment does.
- **Permissions.** Londok sets `edit`, `bash`, `webfetch`, `websearch`, and `task` to `ask` at the top level of the configuration it adds (permission mode `ask`, the only one), unless `allowed_tools` allows them: `edit`, `bash`, `bash(git status*)`, `webfetch`, `websearch`, `task`, `task(explore)`. A pattern becomes `{"*": "ask", "<pattern>": "allow"}`. Reading and searching files stay as opencode decides (it allows them, asks for `.env` files and for paths outside the working directory). `--auto` is never passed.
  - The top level applies to subagents too. In the spike, with opencode's defaults, `build` with `bash` denied had the `general` subagent run a command without asking; with Londok's top-level rules the subagent asks (and is refused in headless runs), checked again through Londok.
  - Top-level rules come after an agent's built-in rules, so they would loosen what an agent refuses: `plan` denies edits except its plan files. Before a launch, Londok reads the chosen agent's merged rules from `opencode agent list` (run without Londok's configuration) and, for each gated permission whose last rule for every pattern is `deny`, sets that agent's own rules again at agent level, which comes last.
  - Rules the user or the project writes for an agent are kept: agent-level configuration outranks Londok's top level, as Claude Code's own settings are kept. A user's top-level rules are what `opencode agent list` reports, so an agent they loosen (a top-level `edit: ask` makes `plan` ask) stays as they made it.
- **The chosen agent must exist** (`app.AgentPreparer`, run before every launch; `doctor` checks it too): opencode runs its default agent in place of an unknown one, and a name only Londok's configuration mentions would create an agent with default permissions. Agents opencode runs for itself (`compaction`, `summary`, `title`) and subagents are not offered.
- Launch: interactive `opencode --model=<m> --agent=<a> [--prompt=<p>]`; headless `opencode run --model=<m> --agent=<a> -- <prompt>`, as a managed process with standard input from `/dev/null` (`run` reads the prompt from an open pipe and waits on it). Values are attached with `=`, so one starting with `-` is never read as a flag.
- The provider contract changes for this: `Launch` takes an `app.LaunchRequest` (Londok's session ID, the hook command, the event file, a private directory, the prompt, and what `Prepare` returned) and may return `Files` to write into that directory and an empty `SessionID`; `Info()` describes permission modes, tool and model syntax, whether a budget applies, and the default agent, so configuration defaults and the TUI and CLI forms no longer name Claude Code's modes. `ProviderAgentLister` lists a provider's agents for `doctor`.
- **Fixed with this milestone:** processes inherited the daemon's `PWD=/` while running in their own directory. opencode trusts `PWD`, so it worked in `/`: it searched the home directory and tried to write `/notes.txt` (refused by the file system). The supervisor now sets `PWD` to the process's working directory.

**Limitations:**
- In a headless run, the first refused permission ends opencode's turn and so the run; Claude Code goes on after a denial. The task's prompt should say what to do and what not to.
- opencode reports itself idle once its server runs, a moment before its own input box takes keys; what is typed or sent with `p` in that moment is dropped. A task's first prompt is passed with `--prompt` and is not affected.
- The plugin may record `ready` more than once in a session (once per opencode instance it loads in); each means idle.
- A user's own `OPENCODE_CONFIG_CONTENT` is replaced in Londok's sessions.
- New opencode tools are allowed by opencode's default unless Londok gates them; `doctor` warns when opencode's version is not the verified one.

**Testing:** recorded plugin output (`internal/agent/opencode/testdata`: an interactive permission request, a headless denial, a subagent) is replayed in unit tests, with `opencode agent list` output (synced skill paths removed). `internal/cli` runs a fake `opencode` that checks the configuration Londok passes (plugin present, `bash` asking, the chosen agent's refusals kept, `PWD` right) and records events as the plugin does. `TestRealOpencode` runs a real opencode through the TUI when `LONDOK_REAL_OPENCODE=1` (model from `LONDOK_OPENCODE_MODEL`, a free one by default); run it, and record new fixtures, when opencode's version changes.

## ADR-029: Review and polish (M20)

**Status:** Accepted (2026-11-28).

**Decisions:**
- **Deleting a task** (`londok task delete <task>`, `D` in the Tasks view, both confirmed): only a task nothing refers to, so no history is lost: no agent session was recorded for it, it never had a worktree record, no task depends on it, and it is not in progress. Anything else is refused with the reasons and the advice to cancel it. The service checks first, for the message; the store deletes in one statement that checks again (version, sessions, worktree, dependents), so a change in between is a conflict. Criteria, history, and the task's own dependencies go with it. IDs are never reused (`AUTOINCREMENT`), so logs and instance names (`claude.t9`) never point at another task.
- **Closed tasks are hidden** in the Tasks view by default; `a` shows them, keeping the selection, and the pane's title counts the hidden ones. The CLI's `task list` already showed open tasks unless `--all`.
- **The prompt composer** (`p`) takes several lines: `enter` sends, `Ctrl+J` (or `Shift+Enter` where the terminal reports it) starts a new line, `Ctrl+E` opens `$VISUAL`, else `$EDITOR`, else `vi` (split into words, run without a shell) on a temporary file and puts the edited text back into the composer to send. It is drawn over the bottom of the screen instead of taking height from the panes, so the program shown there is not resized while a message grows; it shows up to 8 lines and scrolls beyond. A message is pasted (bracketed when the program asked for it) and followed by Enter, at most `app.MaxPrompt` bytes.
- **A task's diff** (`enter` in the Tasks view, `task review --diff`): what the branch committed since its base (`git diff base...branch`) and, while the worktree is there, what is not committed yet (`git diff HEAD` in it) and the untracked files by name. Read only, at most 512 KiB (the rest is cut and said so), escape sequences removed, shown in a wide popup. Git runs it with `--no-ext-diff --no-textconv` and `GIT_PAGER=cat`, so showing a diff never runs a program the repository or the user's Git configuration names.
- **Editor and Git tool for a new workspace:** `nvim` and `lazygit`, when found on `PATH`, are offered as interactive processes named after them (`auto_start: false`), checked by default in the TUI's workspace form; `workspace add` adds them unless `--no-tools`. Only these two are known (`app.WorkspaceTools`). A project's starter workspace (`project add --workspace`) is unchanged.
- **One event file per agent process name** (`<agent>.events.jsonl`, `<agent>.t<task>.events.jsonl`), kept across runs, instead of one per run. A run records the file's size before it launches and reads only what comes after, so earlier runs' events are never applied to it. A conversation can outlive the run that started it (a Claude Code background session keeps running after `londok daemon restart`) and keeps recording into the same file, where the later run reads it (corrected by ADR-030: a conversation that is resumed records with the resuming run's hooks); a prompt in that conversation is followed as ADR-010's amendment says (the session that last received a prompt). A file over 8 MiB is emptied when a run starts. Up to 20 event files are kept per agent definition (its own and its task instances'), the least recently written pruned first, never the starting run's. A failed launch leaves the file, which its other runs share. Files named by session from earlier versions are pruned the same way; conversations started with them before upgrading still record there.
- **What a permission request is about** is shown (`domain.AgentEvent.Target`): `Bash needs permission: git push`, and in a headless run's review `denied: bash (go vet ./...)`. Claude Code's `tool_input.file_path` (verified in the recorded fixture) and `command` (as documented for Bash, not recorded); opencode's request patterns, recorded by its plugin. Commands and paths are shown, never interpreted.
- **A provider retrying is shown:** opencode's `session.status` of type `retry` carries its reason (verified against 1.18.29's code: `{type: "retry", attempt, message, next}`); the plugin records the message and the agent shows `working · retrying: <message>` until the next status. Seen on 2026-11-28 with a free model's usage limit: `retrying: Free usage exceeded, subscribe to Go`, retrying in hours. A permission reply no longer sets a detail.
- **Guidance in the task form:** the field in focus is explained below the form: the title and description are the agent's prompt; criteria are conditions for done that you check, not questions for the agent, and `run:<process> <text>` has Londok run a process instead. `task add --help` says the same, with an example.

**Limitations:**
- The composer's `Shift+Enter` works only where the terminal reports it apart from Enter; `Ctrl+J` always does.
- Event files are bounded when a run starts, not while it runs.
- `TestRealOpencode` could not get past the free model's usage limit on 2026-11-28; the retry detail was seen there, the permission target only with the fake opencode.

## ADR-030: Resuming an agent's earlier conversations (M21)

**Status:** Accepted (2026-11-30). Corrects ADR-029.

**Context:** A conversation started outside Londok (by hand in a shell, as a Claude Code background session, or by a run before `londok daemon restart`) has no Londok hooks, so the agent shows `idle` while it works there (seen 2026-11-27 and 2026-11-30). ADR-029 put this down to Claude Code keeping a conversation's hook settings when it is resumed.

**Spike** (Claude Code 2.1.311, haiku, one-word prompts, in a PTY through `x/vt`): a conversation resumed with `--resume <id> --settings <hooks>` recorded only with the new hooks, in print mode, after `/exit`, and after its front end was killed (as when Londok's daemon stops). A conversation still running as a Claude Code background session is refused (`That session is running in the background … claude stop first … or --fork-session`); once stopped, it resumed with the new hooks. `--resume <id> --fork-session --session-id <new>` continues a copy under the given ID. So ADR-029's explanation was wrong: the conversation was still running in Claude Code's background session, with the hooks it started with. A `claude` started from inside a Claude Code session inherits `CLAUDE_CODE_*` variables, acts as a child session, and keeps no transcript; Londok's daemon does not have them, and tests that run the real Claude Code must remove them.

**Decisions:**
- `app.ConversationLister`, an optional provider interface, lists the conversations a definition can continue: the provider's own records in the agent's working directory and with its env, whoever started them, newest first. `LaunchRequest.Resume` and `Fork`, and the same in `StartOptions`, continue one or a copy. Only interactive agents outside a task resume; a provider that cannot is refused before launch.
- Claude Code: transcripts in `<config dir>/projects/<working directory with every character but letters and digits replaced by "-">/<session ID>.jsonl`, the config dir from the agent's env (`CLAUDE_CONFIG_DIR`), Londok's, or `~/.claude`. Only what names a conversation is read: the last `custom-title`, else the first typed user message (not meta, not a sidechain, not starting with `<`), from the first and last 64 KiB; a conversation without a message is left out, at most 100 are listed. A resumed session gets `--resume <id>` instead of `--session-id`; a fork gets `--resume <id> --fork-session --session-id <Londok's>`. A conversation ID must be a UUID.
- `r` in the Agents pane lists the selected agent's conversations (not while it runs); `enter` resumes one, `f` a copy. Londok never stops a Claude Code background session: Claude Code's refusal shows in the cell, and a copy can be resumed instead. `londok agent conversations <project> <workspace> <agent>` lists them; the CLI does not start interactive agents, so resuming is the TUI's.
- The list is read by `ProjectService`, in the TUI or CLI, from files on this machine: the daemon protocol is unchanged. `StartOptions` gains fields; a daemon from before M21 ignores them and starts a new conversation, so the daemon is restarted after upgrading.

**Limitations:**
- The transcript format is Claude Code's own and undocumented; it was read as of 2.1.311. A transcript that cannot be read is listed by its ID.
- Claude Code shortens directory names of very long working directories; those are not found.
- opencode can list (`opencode session list --format json`) and continue (`--session`, `--fork`) sessions, but is not a `ConversationLister` yet: its plugin's events on resume are unverified.

## ADR-031: Continuous integration

**Status:** Accepted (2026-11-30).

**Decisions:**
- GitHub Actions (`.github/workflows/ci.yml`) on every push to `main` and `dev` and every pull request: `make lint` (gofmt and go vet) and `make race` (the tests with the race detector) in one job; `make staticcheck` and `make vulncheck` in another, so a finding there does not hide test results.
- staticcheck and govulncheck run through `go run …@latest`: no dependency in `go.mod`, and the newest checks for the Go version in `go.mod`. Pinning them is a later choice if a release breaks the build.
- The workflow reads the repository only (`permissions: contents: read`), and a newer push cancels a running check of the same branch.
- Tests that need what the runner lacks (a real Claude Code or opencode, a PTY, git, make) skip themselves, as they do locally.

**Limitations:**
- Linux only; macOS is not tested (ROADMAP, Open items).
- staticcheck had not been run on the code before; its first run may report findings to fix.

## ADR-032: Renamed to Londok (M22)

**Status:** Accepted (2026-12-01).

**Context:** DevDock was a working name. The product is now Londok: the green crested lizard (*Bronchocela jubata*, "bunglon surai"), which is called londok, read also as "Lone Dock": one developer, working alone, with many things moored side by side (dev servers, shells, coding agents) and tended from one place. It came from a workflow of tmux windows with Neovim and several Claude Code panes per project, switching between them, and asking "which one has finished?".

**Decisions:**
- Everything named DevDock is named Londok: the command `londok` (`cmd/londok`), the module `github.com/syahronihermawan/londok`, `LONDOK_*` environment variables, the directories `~/.config/londok`, `~/.local/state/londok`, `~/.local/share/londok` (or the `$XDG_*` equivalents) and `$XDG_RUNTIME_DIR/londok`, the database `londok.db`, and new task branches `londok/T<n>-…`. Earlier ADRs are kept, with the new name.
- The first command after upgrading (not `version`, `help`, or an agent hook) moves DevDock's configuration, state, and data directories to Londok's, by rename, and renames `devdock.db` (with SQLite's `-wal` and `-shm`) to `londok.db`. It refuses while a DevDock daemon holds a lock in the old runtime directory, saying to stop it with `devdock daemon stop`, since that daemon would be left running and unreachable. A directory Londok already has is never overwritten: the old one is left, with a warning on each command until it is removed. A failed rename (another file system) stops with the paths to move by hand.
- `DEVDOCK_*` variables are not read: they were set only by DevDock itself and its tests.
- Task branches already made keep their names: the database records each worktree's branch.

**Limitations:**
- Orphans a crashed DevDock daemon left are not reported: the run registry is named by the configuration's path, which changed.
- A conversation still running in a Claude Code background session keeps the hooks it started with, which record into DevDock's old event path; resuming it in Londok (`r`, ADR-030) gives it Londok's.

