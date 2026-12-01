# M17 design: supervisor daemon

**Status:** approved (2026-11-26) with the recommended answers below; M17a implemented. The decisions as built are recorded in ADR-026, which wins where this document differs (one daemon per configuration file; the registry's name and location).

## 1. Problem

Processes and agents live only as long as the DevDock process that started them (ADR-005). Closing the TUI stops every shell, dev server, and agent; a multi-agent run stops with it; and the CLI cannot see or stop what the TUI runs, so `process list`, `process logs`, `process stop`, and `workspace stop` were deferred. Comparable tools (herdr, agent-deck, Claude Squad) all keep sessions running after their interface closes.

## 2. Goals and non-goals

Goals:
- closing the TUI can leave processes and agents running; reopening it shows their state, output, and screens;
- the CLI lists, follows, and stops what runs, whoever started it;
- restarts, readiness, and agent state tracking keep working with no TUI open;
- nothing is left running unknowingly: a crash of the daemon is detected and reported, and leftovers can be stopped safely.

Non-goals (M17): remote access (TCP, SSH), several users, surviving a reboot, macOS (the crash check reads `/proc`), and a daemon-side terminal bell. Notifications stay in the TUI.

## 3. What runs where

Today one process holds everything:

```text
TUI ── WorkspaceService (supervisor, agents, restarts, readiness) ── TaskService, Orchestrator, ProjectService
```

Proposal: the daemon holds everything with live state; clients hold what is already safe to share between processes.

| Component | Where | Why |
|---|---|---|
| `supervisor.Supervisor` (processes, PTYs, emulators, logs) | daemon | owns OS processes |
| `app.WorkspaceService` (agents, event watching, restarts, readiness) | daemon | must keep working without a TUI |
| `app.Orchestrator` (multi-agent runs) | daemon, in M17b | a run should survive the TUI closing |
| config editing (`config.File`, `ProjectService`) | clients | files are edited atomically already (ADR-016); the client then asks the daemon to reload |
| task database (`TaskService`, `sqlite`) | clients and daemon | SQLite in WAL mode is shared across processes already (ADR-011); the daemon writes agent session records as today |
| notifications, attach, typing | TUI | they need the user's terminal |

The alternative, putting only the `app.Supervisor` port behind the socket (as ADR-005 sketched), is smaller, but restarts, readiness, and agent states would stop whenever the TUI is closed, which defeats the purpose.

## 4. Seams in the code

- The TUI already depends on an interface (`tui.Service`, about 20 methods). A socket client implements it.
- `TaskService`, `Orchestrator`, and `ProjectService` use a concrete `*WorkspaceService`, for seven methods: `StartAgent`, `StartProcess`, `Status`, `StopProcess`, `Agents`, `Processes`, `SetProjects`. They get a small `app.Runtime` interface instead, implemented by `WorkspaceService` (in the daemon) and the client (in the TUI and CLI). `SetProjects` becomes `Reload`: the daemon reads the config file again.
- `Attach` returns an `app.TerminalSession`; the client's session is backed by its own connection.
- Everything crossing the boundary is already plain data (`domain` types, `app.TerminalScreen`), by design since ADR-005.

## 5. Protocol

A Unix socket at `$XDG_RUNTIME_DIR/devdock/daemon.sock` (fallback `$XDG_STATE_HOME/devdock/run/`), in a directory of mode 0700; the daemon also checks the peer's user ID (`SO_PEERCRED`). No TCP.

Messages are JSON, one per line, using only the standard library:
- **Calls** on a control connection: `{"id":7,"method":"StartWorkspace","params":{...}}` → `{"id":7,"result":{...}}` or `{"id":7,"error":{"code":"not_running","message":"..."}}`. `{"cancel":7}` cancels a call; the daemon passes it on as context cancellation, so Ctrl-C in the CLI still stops a foreground start. Error codes map back to the `app.Err...` values, so `errors.Is` keeps working in clients.
- **Event stream**: a connection opened with `{"subscribe":{"buffer":4096}}` then receives process events, with the same lag rule as today (`EventLagged`).
- **Attach**: a connection opened with `{"attach":{"id":"...","size":{...}}}` replies with the initial bytes, then carries raw bytes both ways, with resize as a control frame. One connection per attach keeps the byte stream simple.
- **Handshake** on every connection: protocol version and DevDock version. A protocol mismatch is refused with a message to run `devdock daemon restart`; it is never restarted on its own, since that stops processes.

Considered: `net/rpc` with its JSON codec (standard library, but no cancellation and no streaming); gRPC (code generation and a large dependency for a local socket). Both rejected.

## 6. Lifecycle

- `devdock` (TUI) and CLI runtime commands connect to the daemon and start it when none answers: `devdock daemon run` in a new session (`setsid`), its output to `$XDG_STATE_HOME/devdock/daemon.log`, waiting up to 5 s for the socket.
- `devdock daemon status | stop | restart`. `stop` stops every process as quitting the TUI does today (SIGTERM, then SIGKILL, ADR-008) and asks first if any run (`--yes` for scripts).
- Quitting the TUI asks: leave everything running (default) or stop all. With nothing running it just quits.
- The daemon exits by itself after one minute with no process running and no client connected.
- SIGTERM or SIGHUP to the daemon stops its processes, as for the TUI today.

## 7. Crash recovery

If the daemon dies without stopping its children (SIGKILL, crash), they keep running in their own process groups (ADR-008), and no new daemon can adopt them: their PTY masters are gone.

- The daemon keeps a run registry, `<hash>.runs.json` in `$XDG_STATE_HOME/devdock` (one per configuration, like the socket), rewritten atomically on every change: run ID, PID (also the process group), the process's start time from `/proc/<pid>/stat`, and the agent session it carries.
- A new daemon reads it. An entry whose PID is alive with the same start time is the same process: it is reported as **orphaned** (TUI and `devdock process list`), never adopted, and stopped only when the user asks (`devdock process stop --orphans`, or a confirmation in the TUI), by signalling its process group. Any other entry is stale and dropped; a reused PID never matches.
- Agent sessions that were running are recorded as `unknown` in the task database.

## 8. Behavior changes

- Processes outlive the TUI by default; the quit dialog changes as above.
- CLI commands that change the configuration ask the daemon to reload, so a running TUI sees CLI changes at once (ADR-016 and ADR-022 said "after a restart").
- `devdock workspace start` in the foreground keeps its meaning: it starts through the daemon, follows the processes, and stops them on Ctrl-C. A new `--detach` leaves them running.
- New CLI commands: `process list [project [workspace]]`, `process logs <id> [-f]`, `process stop <id>`, `workspace stop <project> <workspace>`, `daemon status|stop|restart`.

## 9. Phases

- **M17a — daemon and clients:** the protocol, the daemon command, `app.Runtime`, the client for the TUI and CLI, lifecycle, reload, the new CLI commands, the run registry and orphan reporting. The orchestrator still runs in the TUI, as today.
- **M17b — orchestration in the daemon:** move `app.Orchestrator` and the run state (start, pause, plan, inbox) behind the socket, so a run continues with the TUI closed.

Each phase ends with a review.

## 10. Risks

| Risk | Mitigation |
|---|---|
| A large change to wiring in `internal/cli` | `app.Runtime` first, with no behavior change, as its own step with the existing tests passing |
| Client and daemon of different builds | handshake refuses protocol mismatches; `daemon status` shows both versions; `daemon stop`/`restart` stop a daemon of another protocol by its PID from the socket (ADR-026's amendment) |
| Slow or stuck daemon freezes the TUI | every call has a timeout; the TUI shows "daemon not responding" and keeps drawing |
| Socket hijacking by another user | 0700 directory, 0600 socket, peer UID check |
| Lost processes after a crash | run registry with start-time check; orphans reported, never silently killed |
| Event stream lag over the socket | the existing bounded queue and `EventLagged` resync |
| Screen polling (every 100 ms) over the socket | a screen is a few kilobytes; acceptable locally; measured in the tests |

## 11. Tests

- Daemon and client in one test process over a socket in a temporary directory, with the existing fake and helper processes: every `tui.Service` and `app.Runtime` call, cancellation, errors mapping to `app.Err...`, event lag, attach and resize.
- Lifecycle: auto-start, idle exit, `daemon stop` stopping processes, a second daemon refused while one runs, protocol mismatch refused.
- Crash: kill the daemon with SIGKILL, start another, the helper is reported orphaned; a stale entry with a reused PID is ignored; `stop --orphans` stops only the recorded group.
- End to end: start a shell in the TUI, quit leaving it running, `devdock process list` shows it, reopen the TUI and see its screen, `daemon stop` leaves nothing behind.
- The existing TUI and CLI tests keep running, against a daemon started for the test.

## 12. Answers from review

1. Quitting the TUI leaves processes running by default.
2. Notifications stay in the TUI for now.
3. M17b is decided after reviewing M17a.
