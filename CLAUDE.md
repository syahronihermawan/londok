# Londok — Claude Code Project Instructions

You are working on **Londok**, a local-first, terminal-native AI coding workspace and orchestration application written in Go.

## Start here

Before proposing or changing implementation, read:

1. `docs/PRD.md`
2. `docs/ARCHITECTURE.md`
3. `docs/TECHNICAL_SPEC.md`
4. `docs/DATA_MODEL.md`
5. `docs/ROADMAP.md`
6. `docs/DEVELOPMENT_GUIDE.md`
7. `docs/DECISIONS.md`

Treat these documents as the current product and architecture baseline. If they conflict, do not silently choose one: explain the conflict and propose a resolution.

## Product direction

Londok manages projects, workspaces, local processes, coding agents, and eventually multi-agent tasks through a CLI and interactive TUI.

**Londok does not use tmux.** Do not add tmux as a dependency, execution backend, optional integration, or assumed prerequisite. Process execution and lifecycle are owned by Londok.

The product is local-first. The initial agent provider is Claude Code, but provider-specific behavior must not leak into the domain layer.

## Engineering principles

- Use idiomatic, readable Go; prefer simple designs over speculative abstractions.
- Keep the architecture a modular monolith. Do not introduce microservices.
- Keep domain logic independent of CLI, TUI, PTY, process, agent-provider, Git, and storage implementations.
- Use interfaces at meaningful boundaries, not for every struct.
- Pass `context.Context` through operations that can block or be cancelled.
- Handle process termination, cancellation, output collection, and cleanup explicitly.
- Never build shell commands by concatenating untrusted input. Prefer `exec.CommandContext` with argument arrays. Use a shell only when shell semantics are explicitly required.
- Validate configured project paths and working directories. Do not silently run commands from an unexpected directory.
- Do not assume a running process means an agent is working, or that an exited process means its task succeeded. Track process, agent, and task state separately.
- Do not automatically merge Git branches or approve potentially destructive agent actions.
- Do not enable unsafe agent permissions by default.
- Avoid adding dependencies without explaining their purpose and maintenance trade-offs.
- Do not add a web dashboard, cloud execution, custom terminal emulator, or unrelated features to the MVP.

## Workflow expectations

- Work milestone by milestone according to `docs/ROADMAP.md`.
- Before implementation, inspect the existing repository and report its current state.
- For a new milestone, first present a concise plan, affected packages, risks, and tests. Wait for approval when the user has asked for review-first or has not authorized implementation.
- Keep changes scoped to the approved milestone. Do not silently expand scope.
- Add or update tests with behavior changes.
- Run `gofmt`, `go test ./...`, and `go vet ./...` when applicable. Report commands that could not be run and why.
- Do not claim tests passed unless they were actually run.
- Update documentation when an approved implementation changes an architectural decision.

## Repository state

- Module path: `github.com/syahronihermawan/londok`; `go.mod` declares `go 1.26.0` (see ADR-004).
- Milestones 1–16, M17a, and M18–M22 are implemented, including headless Claude Code agents (ADR-014), the TUI task form (ADR-015), project registration from the CLI (ADR-016) and the TUI (ADR-017), workspace and process editing in the TUI (ADR-018), the multi-pane layout with colored output (ADR-019), agents, notifications, mouse, and themes in the TUI (ADR-020), dependencies, readiness, and restarts (ADR-021), and CLI commands for workspaces, processes, and agents (ADR-022). M15 shows interactive processes in the TUI's main pane through an emulated screen (ADR-023) that can be typed into (ADR-024). M16 adds scrollback and one-line prompts (ADR-025). M17a moves processes and agents into a background daemon, one per configuration file (ADR-026, `internal/daemon`); the TUI and CLI are its clients. M18 makes the main pane a Workbench of up to four cells from preset layouts, kept per workspace in the task database (ADR-027). M19 adds opencode as a second agent provider (ADR-028, `internal/agent/opencode`). M20 adds task deletion, a multi-line prompt composer, task diffs, editor and Git tool suggestions, and one event file per agent (ADR-029). M21 resumes an agent's earlier conversations, whoever started them (ADR-030). M22 renames DevDock to Londok and moves its directories (ADR-032). M17b is deferred, and no milestone is planned after M22 yet: see Open items in `docs/ROADMAP.md`. Check `docs/ROADMAP.md` for milestone status rather than assuming later milestones exist.
- Do not commit, push, or create remotes unless the user asks.

## Definition of done

A change is complete when it:
1. Implements only the approved scope.
2. Handles errors and cleanup intentionally.
3. Has relevant tests.
4. Is formatted and passes applicable checks.
5. Updates relevant documentation.
6. Summarizes files changed, behavior added, tests run, and known limitations.
