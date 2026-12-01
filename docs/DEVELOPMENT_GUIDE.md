# Development Guide

## 1. Prerequisites

Initial development target: Linux. Fedora is a suitable development environment, but do not assume every user's machine has the same package versions.

Check the environment:

```bash
go version
git --version
```

Go 1.26 or newer is required (`go.mod` declares `go 1.26.0`; see ADR-004).

PTY behavior is OS-specific. Verify the chosen PTY library supports the target platform before relying on it.

## 2. Module

The module path is `github.com/helloEmsah/devdock`. Only add dependencies required by the approved milestone, and record them in `docs/DECISIONS.md`.

## 3. Suggested local layout

```text
~/Projects/
└── devdock/
```

Keep source code and project documentation in the repository. Runtime logs and user-specific state should live in an application data/config directory, not be committed.

Proposed locations:
- config: `~/.config/devdock/`
- state/data: platform-appropriate user data directory, to be finalized
- logs: platform-appropriate user state/log directory, to be finalized

Do not hardcode the current developer's username or home directory.

## 4. Configuration

The proposed example configuration is `configs/config.example.yaml`.

The application should:
- create or explain the expected user config path;
- expand `~` safely;
- resolve relative working directories against the project root;
- validate paths and executable configuration;
- avoid storing secrets in YAML;
- provide useful validation messages.

## 5. Development commands

Makefile targets:

```bash
make build      # bin/devdock, version from git describe
make test       # go test ./...
make race       # go test -race ./...
make vet        # go vet ./...
make fmt        # gofmt -w .
make lint       # gofmt check + go vet
make run ARGS="doctor --config configs/config.example.yaml"
make clean
```

Equivalent Go commands:

```bash
go build ./...
go test ./...
go test -race ./...
go vet ./...
gofmt -w .
```

Do not add a linter dependency unless the project explicitly chooses and documents it. CI (`.github/workflows/ci.yml`, ADR-031) also runs `make staticcheck` and `make vulncheck`, which fetch staticcheck and govulncheck with `go run` rather than adding them to `go.mod`; run them locally the same way.

## 6. Testing

Use:
- unit tests for domain and configuration;
- fake ports for application services;
- short-lived helper processes for process integration tests;
- temporary directories and Git repositories for filesystem/Git tests;
- PTY integration tests on supported platforms;
- TUI model tests for state updates and navigation.

Tests must not kill, inspect, or modify the developer's unrelated processes. Use isolated test fixtures and unique temporary resources.

Tests must never read or write the developer's own configuration, state, or task database. The `internal/cli` tests point `XDG_CONFIG_HOME`, `XDG_STATE_HOME`, and `XDG_DATA_HOME` at a temporary directory in `TestMain`, and the TUI harness overrides them again for every DevDock it starts; keep it that way for new tests that run DevDock. Git tests also set `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_NOSYSTEM=1` and a commit identity, so the developer's Git settings (signing, hooks) neither affect nor are affected by tests.

The TUI has an end-to-end test (`internal/cli/e2e_test.go`) that runs the test binary as `devdock` under a real PTY, feeds its output into a test-only terminal emulator, and asserts on the rendered screen. Bubble Tea redraws only changed cells, so assert on the emulated screen, never on the raw byte stream.

Agent tests never call a real provider. `internal/cli/agent_e2e_test.go` runs the test binary as a fake `claude` (through a symlink on `PATH`) that executes the configured hooks with Claude-shaped payloads, and `internal/agent/claude` replays payloads recorded from a real session. When the Claude Code version changes, re-record those fixtures with a short session using the cheapest model in a temporary directory, and update `VerifiedVersion`. For opencode, `internal/cli/opencode_e2e_test.go` runs a fake `opencode` the same way (it checks the configuration DevDock passes and records events as DevDock's plugin does), and `internal/agent/opencode` replays plugin output recorded from real sessions. When opencode's version changes, run `DEVDOCK_REAL_OPENCODE=1 go test -count=1 -run TestRealOpencode -v ./internal/cli` (a free model by default; `DEVDOCK_OPENCODE_MODEL` picks another), record new fixtures from real sessions, save `opencode agent list` output with personal paths removed, and update `VerifiedVersion` (ADR-028).

When changing attach, PTY, or terminal handling, also check by hand in a real terminal: attach to a shell and a full-screen program (vim), type, press Ctrl-C inside them, resize the window, detach, reattach, quit, and confirm the terminal is left usable. For the main pane (ADR-023, ADR-024), also watch a running agent update in the pane, type into a shell and into Claude Code (Shift+Enter, Esc), leave with Ctrl-], scroll a program that uses the mouse (Claude Code, vim with `mouse=a`) and a shell's scrollback, send a line with `p`, zoom, and confirm the program redraws at the pane's size. For the Workbench (ADR-027), try every layout with an agent, an editor, and a dev server, type into each cell, resize the window, hide the left panes, and reopen DevDock to see the layout come back. For the composer and diffs (ADR-029), write a message of several lines with `p` and `Ctrl+J`, open `$EDITOR` with `Ctrl+E` and come back, confirm the program behind it was not resized, and open a task's diff with `enter` in the Tasks view. For the daemon (ADR-026), quit the TUI leaving processes running, list them with `devdock process list`, open the TUI again and see their screens, and stop everything with `devdock daemon stop`.

The CLI tests share one temporary task database, set up in `TestMain`; to repeat them, run `go test -count=1` several times rather than `-count=N`. Commands start the DevDock daemon (ADR-026) by running the test binary, so `TestMain` also points `XDG_RUNTIME_DIR` at the temporary directory, sets the test binary to run DevDock when started again, shortens the daemon's idle exit (`DEVDOCK_DAEMON_IDLE`), and stops every daemon left at the end. Tests that start a daemon should stop it (`daemon stop --yes`) when they are done with it.

Process tests re-execute the test binary as a helper process (selected by an environment variable in `TestMain`) instead of relying on system commands. Register supervisor shutdown with `t.Cleanup` so a failing test cannot leave helpers running, and only signal process groups the test created.

## 7. Implementation workflow

For each milestone:
1. Read the relevant PRD and architecture sections.
2. Inspect current repository state.
3. Write a short implementation plan and list risks.
4. Confirm scope before implementation when approval is required.
5. Implement in small increments.
6. Add tests for success, failure, cancellation, and cleanup paths.
7. Run formatting, tests, and static checks.
8. Update docs if behavior or decisions changed.
9. Summarize changes and known limitations.

## 8. Git workflow

Use focused branches and commits. Do not commit generated binaries, runtime logs, local secrets, or user-specific configuration.

Suggested `.gitignore` entries should be reviewed rather than blindly copied:

```gitignore
/devdock
/dist/
/coverage.out
*.log
.env
.env.*
!.env.example
```

## 9. Safety checklist

- Never concatenate user-controlled input into shell commands.
- Never assume a PID is still the same process after restart without validation.
- Never silently kill unrelated child processes.
- Never log secrets.
- Never delete dirty worktrees automatically.
- Never enable unrestricted agent permissions by default.
- Make destructive operations explicit and reviewable.
