# Architecture

## 1. Architectural style

DevDock uses a **modular monolith** with explicit boundaries between domain logic, application use cases, presentation, and infrastructure.

It is a single local application, not a distributed system. Avoid microservices, plugin frameworks, and speculative abstractions until a concrete requirement exists.

## 2. High-level components

1. **CLI:** command-line entry points for automation and direct operations.
2. **TUI:** interactive dashboard and terminal-session navigation.
3. **Application layer:** use cases coordinating domain objects and infrastructure ports.
4. **Domain layer:** core concepts, invariants, and state transitions.
5. **Infrastructure layer:** OS process execution, PTY, agent providers, Git, and persistence.
6. **Configuration:** loading, defaults, validation, and path expansion.

## 3. Dependency direction

Presentation depends on application interfaces/use cases. Application depends on domain and ports. Infrastructure implements ports. Domain must not import CLI, TUI, PTY, OS process, provider SDKs, Git adapters, or storage implementations.

```text
CLI ─────┐
         ├──> Application ───> Domain
TUI ─────┘         │
                   ├──> Process port <── OS process adapter
                   ├──> Terminal port <── PTY adapter
                   ├──> Agent port <──── Provider adapters
                   ├──> Git port <────── Git adapter
                   └──> Repository port < Storage adapter
```

The diagram shows dependency direction, not a requirement to create an interface for every component.

## 4. Package layout

Current (M17a):

```text
cmd/devdock/          entry point: signal-aware context, exit code
internal/
  domain/             Project, Workspace, ProcessDefinition, Mode, name rules;
                      ProcessID, ProcessState, ProcessStatus, ProcessEvent, LogLine
  config/             locate, parse, validate, normalize into domain types; state dir
  preflight/          launch checks shared by doctor and app (dirs, executables)
  app/                use cases (WorkspaceService with agents, TaskService, Orchestrator); Supervisor, AgentProvider, TaskStore, Git ports
  storage/
    sqlite/           TaskStore on SQLite: migrations, tasks, history, agent sessions, worktrees,
                      and the TUI's layouts (ADR-027)
  git/                Git CLI adapter for worktrees (never commits, merges, or pushes)
  agent/              registry of supported agent providers
    claude/           Claude Code adapter: flags, hook settings, event parsing
  supervisor/         OS process and PTY supervision implementing app.Supervisor;
                      an x/vt emulator per interactive process keeps its screen
  procstat/           per-process-group CPU and memory from /proc (Linux only)
  detect/             process suggestions from package.json scripts and Makefile targets (reads files only)
  terminal/           terminal protocol for attach: mode tracking, detach key, raw proxy
  daemon/             the daemon's socket protocol, server, client (implements app.Runtime and the
                      TUI's service), lock, and run registry for crash recovery (ADR-026)
  tui/                Bubble Tea UI over the daemon's client; the main pane is a Workbench of
                      cells from preset layout trees (workbench.go, ADR-027)
  doctor/             environmental diagnostics
  cli/                Cobra commands; runs the TUI when started without arguments
```

Ports are defined in the package that consumes them (`app.Supervisor`, `app.Runtime`), not in a central `ports` package. The daemon (`devdock daemon run`) wires the supervisor and providers into an `app.WorkspaceService` and serves it on a Unix socket; the TUI and CLI wire a `daemon.Client` into the task, orchestration, and project services and hand it to the TUI.

Ports stay in the consuming package; split packages only when one becomes hard to work in. Keep packages cohesive and avoid empty packages.

## 5. Domain boundaries

### Project

Represents a registered local project and its configured workspaces.

### Workspace

A logical grouping of process definitions and runtime process instances. It is not an OS process, terminal, or agent.

### Process

Represents an OS process launched by DevDock. It owns process lifecycle information such as PID, start time, exit code, and runtime state.

### Terminal session

Represents an interactive PTY-backed process and its attach/detach lifecycle. A PTY is an infrastructure mechanism, not a business entity that should leak into unrelated domain code.

### Agent

Represents a coding-agent session associated with a provider. It may have one or more underlying processes over its lifetime, depending on provider behavior.

### Task

Represents work to be completed. Task status is independent from process and agent status.

## 6. Ports and adapters

Define ports around meaningful application needs. Examples:

```go
type ProcessRunner interface {
    Start(ctx context.Context, spec ProcessSpec) (ProcessHandle, error)
    Stop(ctx context.Context, id ProcessID) error
    Inspect(ctx context.Context, id ProcessID) (ProcessSnapshot, error)
}

type AgentProvider interface {
    Name() string
    Start(ctx context.Context, spec AgentSpec) (AgentSession, error)
    Stop(ctx context.Context, id AgentSessionID) error
    Events(ctx context.Context, id AgentSessionID) (<-chan AgentEvent, error)
}
```

These are illustrative contracts, not a mandate to copy them verbatim. As implemented, `app.AgentProvider` builds a launch (`Launch`, with an optional `Prepare` step), parses recorded events, and describes its options (`Info`) and risks; Claude Code (`internal/agent/claude`) and opencode (`internal/agent/opencode`) implement it (ADR-010, ADR-014, ADR-028). Refine signatures based on real lifecycle and streaming requirements. In particular, a long-running output stream may need a separate subscription interface and explicit close/cancellation semantics.

Do not put `*exec.Cmd`, PTY file descriptors, or provider-specific SDK types in the domain model.

## 7. Process management design

The process adapter is responsible for:
- constructing commands using executable plus argument slices;
- setting working directory and environment;
- starting the process;
- collecting stdout/stderr for non-interactive execution;
- recording PID and exit information;
- handling cancellation and termination;
- managing process groups and child-process cleanup where supported;
- closing pipes and goroutines without leaks.

Avoid `sh -c` or equivalent shell execution unless explicitly requested by the configured command model. Prefer a configuration model with executable and args. If shell syntax is needed, make shell mode explicit and document its risks.

Use `exec.CommandContext` where appropriate, but do not assume its default cancellation behavior is sufficient for process trees or graceful shutdown. Implement and test the required termination policy.

## 8. Interactive terminal and PTY design

A PTY-backed interactive command differs from a normal process with captured pipes:
- terminal applications expect terminal semantics;
- input must be forwarded to the PTY;
- output must be read continuously;
- terminal resize must be propagated;
- detach must be distinct from stop;
- terminal state must be restored when returning to the TUI.

Do not build a terminal emulator. Evaluate an established Go TUI/terminal rendering component and a maintained PTY library. The TUI must not block its event loop while waiting on PTY reads or process termination.

Implemented approach (ADR-009): the TUI hands the whole terminal to an attach session via `tea.Exec`; `internal/terminal` proxies raw bytes to an `app.TerminalSession` and only tracks the mode-setting sequences needed to restore and reset the terminal. Since ADR-023 the supervisor also feeds each interactive process's output to an established emulator library (`x/vt`), and the TUI shows that screen in its main pane without attaching; in typing mode it sends keys to the process (ADR-024).

Treat PTY ownership and file-descriptor cleanup as explicit lifecycle concerns.

## 9. Agent integration

Agent providers translate provider-specific commands, configuration, output, and events into DevDock's application-level model.

Start with Claude Code only. Keep provider-specific flags, JSON event schemas, and process details inside `internal/agent/claude`.

Use documented structured/headless interfaces when available. Interactive terminal mode may be useful for direct user control, but it is not automatically a reliable machine-readable orchestration API.

Do not assume:
- all providers expose identical events;
- process liveness equals agent activity;
- an agent's final text proves a task passed tests;
- an exited process implies success.

Represent unknown or unavailable status explicitly.

## 10. Git integration

Git operations belong behind an infrastructure adapter. Worktree creation, branch naming, dirty-state checks, cleanup, and merge approval should be explicit use cases.

Never automatically merge agent changes in the initial design. Never delete a worktree containing uncommitted changes without explicit user approval.

## 11. Persistence and recovery

Configuration is file-based initially. Runtime metadata persistence can be introduced when required for process/session recovery and task history.

Runtime ownership is decided in ADR-005: in the MVP the TUI process owned its children; since ADR-026 a background daemon, one per configuration file, owns them. The M2 supervisor must be addressed by IDs through commands and events, without exposing `*os.Process`, `*exec.Cmd`, or PTY file descriptors to the application or TUI layers.

Before claiming detached processes survive an application crash or restart, design a reliable ownership and recovery mechanism. A PID file alone is not sufficient proof that a process is still the same managed child; account for PID reuse and stale metadata.

SQLite is a reasonable later choice for tasks, agent sessions, event history, and relationships. Do not introduce it solely because the project may need it eventually.

## 12. Concurrency and TUI responsiveness

- Use contexts and explicit cancellation.
- Avoid unbounded goroutine creation.
- Define ownership and closure of channels, pipes, PTYs, and subscriptions.
- Marshal background events into the TUI update loop rather than mutating UI state concurrently.
- Bound log buffers and define truncation/retention behavior.
- Avoid holding global locks while performing blocking process or filesystem operations.

## 13. Error handling

Errors should identify the operation, project/workspace/process involved, and actionable cause. Preserve wrapped errors with `%w`. Distinguish validation errors, process start errors, runtime exits, cancellation, and cleanup failures.

Partial workspace startup must have a defined outcome: report which processes started and either roll them back or leave them running according to an explicit policy. The MVP should prefer predictable rollback for failures during an all-or-nothing startup operation, unless the user explicitly chooses partial startup.

## 14. Security and safety

- Never interpolate untrusted input into shell commands.
- Validate and normalize paths.
- Avoid logging secrets from environment variables or agent output.
- Do not store API keys in project configuration.
- Use conservative agent permissions.
- Require confirmation for destructive process/worktree operations where ambiguity exists.
- Treat repository content and agent output as untrusted input, not application instructions.
