# Technical Specification

## 1. Baseline

- Language: Go.
- Product shape: local-first CLI and TUI.
- Architecture: modular monolith.
- Process execution: native OS processes managed by Go.
- Interactive execution: PTY-backed terminal sessions.
- Agent providers: Claude Code (ADR-010, ADR-014) and opencode (ADR-028).
- Source control integration: Git CLI.
- Configuration: YAML is the proposed human-editable format.
- Persistence: configuration files first; evaluate SQLite when durable runtime state is needed.

Do not assume specific dependency versions or a permanent Go version until checked against the development environment and current upstream compatibility.

## 2. Candidate libraries

These are candidates to evaluate, not automatic requirements.

| Concern | Candidate | Notes |
|---|---|---|
| CLI | Cobra | Adopted in M1 (ADR-004) |
| TUI | Bubble Tea v2 (`charm.land/bubbletea/v2`) | Adopted in M3 (ADR-009) |
| TUI components | Bubbles v2 (`charm.land/bubbles/v2`) | Not needed in M3 (ADR-009); adopted for the task form (ADR-015) |
| Styling | Lip Gloss v2 (`charm.land/lipgloss/v2`) | Adopted in M3 (ADR-009) |
| YAML | `go.yaml.in/yaml/v3` | Adopted in M1 (ADR-004); maintained continuation of `gopkg.in/yaml.v3` |
| PTY | `github.com/creack/pty` | Adopted in M3 (ADR-009); master made pollable |
| Terminal emulation | `github.com/charmbracelet/x/vt` | Test-only in M3 (ADR-009); keeps interactive processes' screens since ADR-023 |
| SQLite | `modernc.org/sqlite` | Adopted in M5 (ADR-011); pure Go, no C toolchain |
| Testing | Go standard library | Prefer standard testing first; add helpers only when justified |

Review current maintenance, license, Go compatibility, platform support, and API behavior before adding dependencies.

## 3. CLI shape

Implemented:

```text
devdock                                   # opens the TUI in a terminal; help otherwise
devdock version
devdock doctor
devdock project list
devdock project inspect <project>
devdock project add <name> <path> [--workspace <name>]
devdock project update <project> [--name <name>] [--path <path>]
devdock project remove <project>                 # never touches the project's files
devdock workspace add <project> <name> [--no-agent] [--no-tools]   # nvim and lazygit are added if installed
devdock workspace remove <project> <workspace>
devdock process add <project> <workspace> [name] [flags] -- <command> [args...]   # or --script <name>
devdock process edit <project> <workspace> <process> [flags] [-- <command> [args...]]
devdock process remove <project> <workspace> <process>
devdock process suggest <project> <workspace>
devdock agent add|edit <project> <workspace> <name> [flags] [--yes]
devdock agent remove <project> <workspace> <agent>
devdock agent conversations <project> <workspace> <agent>   # earlier conversations; resume one with r in the TUI (ADR-030)
devdock workspace list [project]
devdock workspace start <project> <workspace> [--detach]   # through the daemon; foreground (Ctrl-C stops, twice kills) unless --detach; skips interactive processes
devdock workspace stop <project> <workspace> [--force]
devdock process list [project [workspace]]       # what the daemon runs, and what a daemon that ended left running
devdock process logs <run> [-n N] [-f]           # run: project/workspace/process[#run]
devdock process stop <run> [--force] | --orphans
devdock daemon run|status|stop|restart           # the daemon starts on its own when needed (ADR-026)
devdock task add <project> "<title>" [--workspace W] [--description D | --description-file F] [--criterion TEXT]... [--verify PROCESS=TEXT]...
devdock task list [project] [--all] [--state S,...]
devdock task show|prompt <task>
devdock task edit <task> [--title T] [--description D] [--criterion ...] [--verify ...]
devdock task assign <task> <workspace/agent> | --none
devdock task start|block|fail|cancel|reopen <task> [--note N]
devdock task delete <task> [--yes]             # only a task nothing refers to (ADR-029)
devdock task check|uncheck <task> <n>
devdock task verify <task> [n]
devdock task done <task> [--note N] [--force]
devdock task export
devdock task worktree add <task> [--base REF]
devdock task worktree remove <task> [--force] [--delete-branch]
devdock task review <task> [--diff]
devdock task work <task>                       # headless agents, in the foreground
devdock task depend|undepend <task> --on <task>[,<task>...]
devdock task graph
```

In the TUI, `?` shows every key of the current view and `m` the last message in full. The Workspaces view has panes `1`–`4` (projects, processes, agents, tasks) and a main pane with output or details (`i`), which zooms (`z`), filters (`/`), and wraps (`w`) (ADR-019); a running interactive process is shown as its screen until scrolled up or filtered (ADR-023), and `enter` types into it until `Ctrl-]` (ADR-024); `a` attaches with the whole terminal; `p` composes a message for it (`Ctrl+J` for a new line, `Ctrl+E` for `$EDITOR`; ADR-029), and a shell's screen scrolls back through its scrollback (ADR-025). The main pane is a Workbench of one to four cells (ADR-027): `L` changes the layout, `=` the main split's ratio, `]`/`[` the focused cell (which shows the selection), `b` hides the left panes, and `z` zooms the focused cell to the whole screen but one status line, without header or border; layouts are kept per workspace. In it, `n` adds a project, workspace, process, or agent, `e` edits a process or agent, and `D` removes one of them (ADR-017, ADR-018, ADR-020); the mouse selects, opens (double click), and scrolls, and `pgup`/`pgdn`/`home`/`end` scroll the output. `t` switches to the Tasks view, where `n` and `e` open the task form (ADR-015); `w` there starts the assigned agent on the selected task after showing its prompt, `g` creates its worktree, and `x` removes a clean worktree. `o` opens the Run view: `R` starts or pauses a multi-agent run (after confirmation), `i` attaches to the agent waiting longest in the inbox. In the Tasks view, `enter` shows a task's diff, `a` shows or hides closed tasks, and `D` deletes a task created by mistake (ADR-029). In the Agents pane, `r` lists the selected agent's earlier conversations, whoever started them, and resumes one (`enter`) or a copy of it (`f`) under DevDock's hooks (ADR-030).

Global flag: `--config <path>`. Exit codes: `0` success, `1` failure, `2` usage error.

Processes and agent sessions run in the DevDock daemon for the configuration (ADR-026), so every invocation sees them and they outlive the TUI.

CLI commands and TUI actions must call the same application use cases.

## 4. Configuration (schema version 1)

Path precedence: `--config`, `$DEVDOCK_CONFIG`, `$XDG_CONFIG_HOME/devdock/config.yaml`, `~/.config/devdock/config.yaml`. For commands that read it, a missing file is an error that points to `configs/config.example.yaml`. The TUI opens empty instead, and adding a project (`devdock project add` or `n` in the TUI) creates the file (ADR-016, ADR-017). Decisions are recorded in ADR-006.

Example:

```yaml
version: 1

projects:
  - name: storefront
    path: ~/Projects/storefront
    workspaces:
      - name: development
        processes:
          - name: frontend
            mode: interactive
            executable: pnpm
            args: ["run", "dev"]
            working_dir: .
          - name: api
            mode: interactive
            executable: go
            args: ["run", "./cmd/api"]
            working_dir: ../storefront-api
          - name: checks
            mode: managed
            executable: pnpm
            args: ["run", "test"]
            working_dir: .
            auto_start: false
```

Fields:

| Field | Required | Default | Rules |
|---|---|---|---|
| `version` | yes | — | must be `1` |
| `orchestration.max_agents` | no | `2` | 1–16; agent sessions a multi-agent run keeps going at once |
| `ui.theme` | no | `auto` | `auto` (from the terminal's background), `dark`, or `light` |
| `ui.mouse` | no | `true` | click and scroll in the TUI; hold Shift to select text |
| `ui.notify` | no | `both` | `bell`, `desktop`, `both`, or `off` (ADR-020) |
| `projects[].name` | yes | — | `^[a-z0-9][a-z0-9._-]{0,62}$`, unique |
| `projects[].path` | yes | — | absolute or `~/`-relative; cleaned; symlinks not resolved |
| `workspaces[].name` | yes | — | name rule, unique within project |
| `workspaces[].processes` | no | none | a workspace needs at least one process or agent |
| `processes[].name` | yes | — | name rule, unique within workspace |
| `processes[].mode` | yes | — | `managed` (pipes) or `interactive` (PTY; started from the TUI, shown in its main pane, typed into or attached) |
| `processes[].executable` | yes | — | run directly, never via a shell; a value containing `/` is relative to `working_dir` |
| `processes[].args` | no | none | list of strings |
| `processes[].working_dir` | no | project root | relative paths resolve against the project root and may leave it |
| `processes[].env` | no | none | literal overrides on top of the inherited environment; no interpolation; no secrets. Interactive processes get `TERM=xterm-256color` and `COLORTERM=truecolor` unless set here (ADR-023) |
| `processes[].auto_start` | no | `true` | |
| `processes[].color` | no | `true` | managed processes are asked for colored output (`FORCE_COLOR`, `CLICOLOR_FORCE`); `false` turns that off |
| `processes[].depends_on` | no | none | processes of the same workspace that must be ready first; no cycles (ADR-021) |
| `processes[].ready` | no | none | exactly one of `port` (TCP on localhost), `http` (2xx), or `log` (text in the output), and `timeout` (default `30s`, at most `10m`) |
| `processes[].restart` | no | `never` | `on-failure` or `always`; managed processes only; up to 5 restarts in 10 minutes |
| `agents[].name` | yes | — | name rule; unique among the workspace's processes and agents |
| `agents[].provider` | yes | — | `claude` or `opencode` |
| `agents[].mode` | no | `interactive` | `interactive` (PTY session shown in the main pane, typed into or attached) or `headless` (one prompt, no terminal, pre-approved tools only; ADR-014) |
| `agents[].working_dir` | no | project root | as for processes |
| `agents[].env` | no | none | as for processes: literal overrides, no interpolation, no secrets. Runs a second account of a provider (`CLAUDE_CONFIG_DIR`); also given to `opencode agent list`. A variable the provider sets (opencode's `OPENCODE_CONFIG_CONTENT`, `DEVDOCK_AGENT_EVENTS`) refuses the launch |
| `agents[].model` | no (yes for opencode) | provider default | passed to the provider; opencode takes `provider/model` |
| `agents[].permission_mode` | no | the provider's most cautious | claude: `manual` (default), `plan`, `acceptEdits`, `dontAsk`, `auto`; `bypassPermissions` is rejected. opencode: `ask` |
| `agents[].allowed_tools` | no | none | provider tool rules: claude `Read`, `Bash(git *)`; opencode `edit`, `bash(git status*)`, `webfetch`, `websearch`, `task(explore)` |
| `agents[].provider_agent` | no | `build` | opencode only: one of its agents (`opencode agent list`); checked before every launch |
| `agents[].max_budget_usd` | no | none | claude headless only; caps a session's spend |
| `agents[].auto_start` | no | `false` | not allowed for headless agents |

Validation:
- **Structural** (when loading, pure): YAML syntax, exactly one document, version, unknown fields, types, required fields, name rules, duplicates, modes, path forms, NUL bytes. All problems are reported together with line numbers.
- **Environmental** (`doctor`, and before launch from M2): project roots and working directories exist and are directories; executables resolve. Bare executable names are looked up in DevDock's own `PATH`, not an `env.PATH` override.

## 5. Process execution

Use `os/exec` with executable and argument slices. Use `exec.CommandContext` where appropriate, with explicit handling for:
- working directory;
- environment inheritance and overrides;
- stdout/stderr capture;
- process exit and exit code;
- cancellation;
- graceful termination;
- force termination after timeout;
- child process trees;
- pipe closure and goroutine cleanup.

Do not assume killing the direct child also kills all descendants. Define OS-specific process-group behavior behind an adapter and test it on supported platforms.

For long-running output, use bounded buffers or log files with documented retention. Do not accumulate unlimited output in memory.

Implemented in M2 as described in ADR-008: process groups, SIGTERM → 10 s → SIGKILL → 5 s → `unknown`, leftover-group cleanup, `WaitDelay`, a 1000-line ring buffer plus capped log files under `$XDG_STATE_HOME/devdock/logs`, and non-blocking event subscriptions.

## 6. Interactive PTY sessions

The PTY layer should provide:
- process start with terminal dimensions;
- bidirectional input/output;
- resize propagation;
- detach and reattach semantics within the lifetime supported by the architecture;
- signal handling and terminal restoration;
- explicit file descriptor cleanup.

The TUI event loop must remain responsive. PTY reads and writes should be handled through controlled goroutines or an appropriate component integration.

Decided in ADR-005: in the MVP, processes live only as long as the DevDock process that owns them. Since ADR-026 that process is the daemon, so they outlive the TUI; they do not survive the daemon (a crash leaves them running, reported as orphaned).

Implemented in M3 as described in ADR-009: session-leader PTY processes, a pollable master drained continuously, handoff attach with `Ctrl-]` to detach, mode restoration and redraw on reattach, and SIGHUP-first termination. ADR-023 adds an emulated screen per interactive process, shown in the TUI's main pane and sized to it.

## 7. Agent provider integration

Implemented for interactive Claude Code sessions in M4 and for headless runs afterwards; the verified capabilities, event mapping, and limitations are recorded in ADR-010 and ADR-014. opencode followed in M19 (ADR-028): its state comes from a plugin DevDock loads for its own sessions, and DevDock sets its permissions to ask. The original pre-implementation checklist follows.

Start with Claude Code. Before implementation:
- verify current Claude Code CLI invocation modes and supported structured output;
- distinguish interactive use from headless execution;
- determine how session identifiers and events are exposed;
- identify permission controls and safe defaults;
- test cancellation and child-process cleanup;
- document which statuses are directly observed versus inferred.

Keep provider-specific command construction and event parsing in the Claude adapter.

Potential normalized agent states:
- starting
- idle
- working
- waiting_for_input
- completed
- failed
- stopped
- unknown

These are application-level states; define transitions only when supported by reliable provider signals.

## 8. State model separation

Maintain separate state for:
- **Process:** starting, running, stopping, exited, failed, unknown.
- **Agent:** starting, idle, working, waiting_for_input, completed, failed, stopped, unknown.
- **Task:** pending, assigned, in_progress, blocked, completed, failed, cancelled.

A process can be running while its agent is waiting for input. A process can exit while the task remains incomplete. Never collapse these state machines into one status field.

## 9. Git worktrees

Implemented in M6 (ADR-012) through `internal/git`, with the choices below recorded there.

Use Git CLI through a dedicated adapter. Before adding worktree automation, define:
- branch naming;
- target directory naming;
- existing branch/worktree conflict handling;
- dirty-state checks;
- cleanup policy;
- merge/review workflow.

Merging remains a human-approved action.

## 10. Storage

Implemented in M5 (ADR-011): SQLite at `$XDG_DATA_HOME/devdock/devdock.db` for tasks, criteria, task history, and agent session records.

Phase 1: YAML configuration and in-memory runtime state may be enough.

Introduce SQLite when durable records are needed for:
- tasks;
- agent sessions;
- event history;
- worktree associations;
- execution metadata.

Keep storage behind repositories. Do not persist secrets or raw environment dumps.

## 11. Observability

For each process, expose where available:
- stable DevDock ID;
- project and workspace;
- executable (avoid exposing secret args);
- PID;
- start time;
- current state;
- exit code and finish time;
- bounded recent output or log location.

For agents, expose provider, provider session ID, linked process ID, task association, state, and last event time where available.

## 12. Testing strategy

- Domain unit tests for invariants and state transitions.
- Config tests for parsing, defaults, path resolution, and validation.
- Application tests with fake ports.
- Process integration tests using short-lived helper processes.
- PTY integration tests on supported OS targets.
- Cancellation, timeout, child-process, and cleanup tests.
- TUI model/update tests.
- Agent adapter contract tests using fixtures and fake executables; avoid requiring a live paid account in ordinary CI.
- Git integration tests using temporary repositories.

Required checks as appropriate:

```bash
gofmt -w .
go test ./...
go test -race ./...
go vet ./...
```

## 13. Dependency policy

Prefer the standard library. Add a dependency only when it provides a clear capability that would be costly or risky to implement correctly. Record the reason and relevant trade-offs in a technical decision record or this document.
