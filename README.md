# DevDock

[![CI](https://github.com/helloEmsah/devdock/actions/workflows/ci.yml/badge.svg)](https://github.com/helloEmsah/devdock/actions/workflows/ci.yml)

**A terminal-native AI coding workspace and orchestration tool.**

DevDock is a local-first Go application for managing development projects, workspaces, local processes, and coding agents from one CLI/TUI.

The goal is to make a multi-project, multi-agent development workflow easier to start, inspect, control, and eventually orchestrate—without requiring a terminal multiplexer.

## Product principles

- **Local-first:** projects, processes, and agent execution run on the user's machine.
- **Terminal-native:** CLI and TUI are the primary interfaces.
- **Process ownership:** DevDock starts and supervises processes itself.
- **Provider-aware, not provider-locked:** Claude Code was the first agent integration; opencode is the second.
- **Human-in-the-loop:** important actions, especially Git integration and agent permissions, remain reviewable and explicit.
- **Incremental:** begin with reliable project and process management before multi-agent orchestration.

## Status

Milestones 1–17a and 18–21 are implemented: configuration and `doctor` diagnostics, project registration (`devdock project add/update/remove`, which edit the config file in place), project/workspace commands, process supervision with logs, an interactive TUI, PTY-backed interactive processes shown live in the TUI's main pane, where you can type into them (`enter`, `Ctrl-]` leaves), send them a line (`p`), scroll back, or attach with the whole terminal (`a`), and shown side by side in up to four Workbench cells (`L` for a layout, `]` to move between cells; kept per workspace), interactive Claude Code and opencode agents (opencode with any model it reaches and one of its own agents, such as `plan`) whose state (idle, working, waiting for input) DevDock tracks separately from their processes, and whose earlier conversations, even ones started outside DevDock, can be resumed (`r`), and tasks with validation criteria and history, stored in SQLite, that an agent can be started on, in an isolated Git worktree per task with review before you merge, and multi-agent runs that start agents on tasks as their dependencies are completed, a bounded number at a time. Agents run interactively (you answer their permission prompts) or headless (one prompt, only pre-approved tools, optional spend cap). Tasks can be created and edited in the TUI or the CLI. Processes and agents run in a background DevDock daemon (one per configuration, started when needed), so they keep running when you close the TUI; `devdock process list|logs|stop`, `devdock workspace stop`, and `devdock daemon status|stop` reach them from any terminal. See the [roadmap](docs/ROADMAP.md).

Read `CLAUDE.md` and the documents in `docs/` before implementation.

## Quick start

Requires Go 1.26 or newer, on Linux.

```bash
make build
./bin/devdock --config configs/config.example.yaml doctor
./bin/devdock --config configs/config.example.yaml project inspect example-app
./bin/devdock --config configs/config.example.yaml       # open the TUI
./bin/devdock workspace start <project> <workspace>   # or run a workspace in the foreground; Ctrl-C to stop (--detach to leave it running)
./bin/devdock process list                             # what runs, whoever started it
```

Register a project in the TUI (run `devdock`, press `n`) or with `devdock project add <name> <path> --workspace dev`; either creates `~/.config/devdock/config.yaml` if needed. Then add processes in the TUI with `n` (it suggests your `package.json` scripts and `Makefile` targets), with `devdock process add <project> <workspace> <name> -- <command>`, or in that file. Press `?` in the TUI for all keys. `configs/config.example.yaml` shows every option.

## Documentation

- [Product requirements](docs/PRD.md)
- [Architecture](docs/ARCHITECTURE.md)
- [Technical specification](docs/TECHNICAL_SPEC.md)
- [Data model](docs/DATA_MODEL.md)
- [Roadmap](docs/ROADMAP.md)
- [Development guide](docs/DEVELOPMENT_GUIDE.md)
- [Decisions](docs/DECISIONS.md)

## Important non-goal

DevDock does **not** use tmux. It owns process lifecycle and interactive terminal attachment through native process management and PTY support.

## License

Not selected yet. Do not assume a license until the repository owner chooses one.

**Devdock is not a final name btw**
