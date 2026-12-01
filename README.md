<h1 align="center">🦎 Londok</h1>

<p align="center">
  <b>Your dev servers, shells, and coding agents, side by side in one terminal,<br>
  and always knowing which agent is working, idle, or waiting for you.</b>
</p>

<p align="center">
  <a href="https://github.com/syahronihermawan/londok/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/syahronihermawan/londok/actions/workflows/ci.yml/badge.svg"></a>
  <img alt="Go 1.26" src="https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white">
  <img alt="Platform: Linux" src="https://img.shields.io/badge/platform-Linux-FCC624?logo=linux&logoColor=black">
  <img alt="Agents: Claude Code and opencode" src="https://img.shields.io/badge/agents-Claude%20Code%20%7C%20opencode-8A63D2">
  <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-green"></a>
</p>

<!--
  DEMO: replace with a 20–30 second recording (see docs/assets/CAPTURE.md):
  a 2×2 Workbench, an agent going from working to idle, then r to resume.
-->
<p align="center">
  <img src="docs/assets/demo.gif" alt="Londok demo: a Workbench with a dev server, Neovim, and two coding agents" width="900">
</p>

---

## Why Londok

My day looked like this: a tmux window per project, Neovim in one pane, a few Claude Code sessions in others. Then another project, another window. I kept switching between them to prompt, review, and check, and kept asking myself: *which one has finished? which one is waiting for me to approve something?*

Londok is the workspace I wanted instead. It runs your projects' processes and coding agents itself, shows them side by side, and tracks each agent's state from the agent's own events, not from guessing at its output. One glance tells you what is working, what is idle, and what needs you.

## Features

- **Workbench.** Up to four live terminals side by side, from preset layouts (`L`), kept per workspace. Zoom one to the full screen (`z`).
- **Real terminals in the panes.** Type straight into a shell, Neovim, or an agent (`enter`, `Ctrl-]` to leave), scroll back, or attach with the whole terminal (`a`).
- **Agent state you can trust.** Claude Code and opencode agents report `working`, `idle`, or `waiting for input` through their hooks and plugins, separately from whether their process runs. Permission requests say what they are about (`Bash needs permission: git push`).
- **Resume any conversation.** `r` lists an agent's earlier conversations, even ones started outside Londok, and continues one under Londok's eye, or a copy of it.
- **Tasks for agents.** Tasks with acceptance criteria and history in SQLite, each worked on in its own Git worktree, with a diff to review before you merge. Nothing is merged for you.
- **Multi-agent runs.** Start agents on tasks as their dependencies complete, a bounded number at a time.
- **Interactive or headless agents.** Answer permission prompts yourself, or run one prompt with only pre-approved tools and a spending cap. Unsafe permission modes are refused.
- **Keeps running.** Processes and agents live in a background daemon, so closing the TUI stops nothing; the CLI lists, follows, and stops them from any terminal.
- **Several accounts.** An agent's `env` (such as `CLAUDE_CONFIG_DIR`) runs a second Claude Code account as its own agent.
- **No tmux.** Londok owns its processes and terminals itself.

<!-- SCREENSHOTS: replace with captures (see docs/assets/CAPTURE.md). -->
<table>
  <tr>
    <td><img src="docs/assets/workbench.png" alt="Workbench with four cells"></td>
    <td><img src="docs/assets/agents.png" alt="Agents pane with states and a permission request"></td>
  </tr>
  <tr>
    <td align="center"><sub>Workbench: a dev server, Neovim, and two agents</sub></td>
    <td align="center"><sub>Agents: working, idle, waiting for input</sub></td>
  </tr>
  <tr>
    <td><img src="docs/assets/resume.png" alt="Resuming an earlier conversation"></td>
    <td><img src="docs/assets/tasks.png" alt="Tasks view with a worktree diff"></td>
  </tr>
  <tr>
    <td align="center"><sub>Resume an earlier conversation (<code>r</code>)</sub></td>
    <td align="center"><sub>Tasks, criteria, and the worktree's diff</sub></td>
  </tr>
</table>

## Quick start

Requires Linux and Go 1.26 or newer. Agents need [Claude Code](https://docs.anthropic.com/en/docs/claude-code) or [opencode](https://opencode.ai) installed.

```bash
go install github.com/syahronihermawan/londok/cmd/londok@latest

londok project add myapp ~/code/myapp --workspace dev   # register a project
londok                                                  # open the TUI
```

In the TUI, select the workspace and press `n` to add a process (Londok suggests your `package.json` scripts and `Makefile` targets) or an agent, then `s` to start the workspace. Press `?` at any time for every key. [`configs/config.example.yaml`](configs/config.example.yaml) shows every option of `~/.config/londok/config.yaml`.

<details>
<summary>From source</summary>

```bash
git clone https://github.com/syahronihermawan/londok && cd londok
make build                                   # bin/londok
./bin/londok --config configs/config.example.yaml doctor
```
</details>

## Keys

| Key | In the Workspaces view |
|---|---|
| `enter` | start the selection, or type into it while it runs (`Ctrl-]` leaves) |
| `s` / `x` | start / stop the workspace |
| `n` / `e` / `D` | add / edit / remove a project, workspace, process, or agent |
| `p` | send a message to a shell or agent (`Ctrl+J` new line, `Ctrl+E` your editor) |
| `r` | resume an earlier conversation of the selected agent (`f` for a copy) |
| `a` | attach with the whole terminal |
| `L` / `=` / `]` | next layout / split ratio / focus the next cell |
| `z` / `b` | zoom the focused cell / hide the left panes |
| `i` / `/` / `w` | details with CPU and memory / filter / wrap |
| `t` / `o` | Tasks view / multi-agent run |
| `?` | every key of the current view |

## From the command line

```bash
londok process list                        # what runs, whoever started it
londok process logs -f myapp/dev/web       # follow a process
londok workspace start myapp dev --detach  # start without the TUI
londok task add myapp "Fix the login redirect" --workspace dev
londok agent conversations myapp dev claude
londok daemon status
```

## How it works

```
  londok (TUI)      londok (CLI)
        \              /
         \   Unix socket (JSON lines)
          v          v
   ┌────────────────────────────────┐
   │ Londok daemon (one per config) │
   │  supervisor: processes, PTYs,  │
   │  terminal emulators, restarts  │
   │  agents: state from hooks      │──► Claude Code / opencode
   └────────────────────────────────┘      (hooks record each event)
             │
             └─► SQLite: tasks, criteria, history, layouts
```

A Go modular monolith: the domain knows nothing of the TUI, the PTYs, Git, SQLite, or a particular agent; each agent provider is an adapter behind one interface. The [architecture](docs/ARCHITECTURE.md) and the [decision records](docs/DECISIONS.md) explain why each part is the way it is.

## How this was built

Londok was built by one developer working with [Claude Code](https://claude.com/claude-code) as a pair, which is also the kind of work Londok is for.

- **I decided** what Londok is and is not, the scope of every milestone, and every design trade-off, and approved each plan before any code was written. I used Londok on my own projects while building it, and most bugs were found that way: cells mirroring each other in a 2×2 layout, wrong colors under tmux, an agent shown idle while it worked.
- **Claude wrote** most of the implementation, tests, and documents, under that review: each milestone started as a plan, risks were checked with small spikes before committing to a design (terminal emulation, resuming conversations), and every change ran `gofmt`, `go vet`, and the tests, with the race detector in CI.
- **The record is public.** Commits carry `Co-Authored-By: Claude`. Each milestone has a decision record in [`docs/DECISIONS.md`](docs/DECISIONS.md), including the ones that turned out wrong and were corrected.

## Why "Londok"?

*Londok* is a name for the green crested lizard (*Bronchocela jubata*, the "bunglon surai"): small, patient, watching everything at once. Read it as **Lone Dock** too: one developer, working alone, with many things moored side by side (dev servers, shells, coding agents) and tended from one dock. It was called DevDock until December 2026.

## Status

Londok is a personal project in active development: milestones 1–22 are in place (see the [roadmap](docs/ROADMAP.md)). It runs on Linux; macOS is untested.

## Documentation

[Product requirements](docs/PRD.md) · [Architecture](docs/ARCHITECTURE.md) · [Technical specification](docs/TECHNICAL_SPEC.md) · [Data model](docs/DATA_MODEL.md) · [Roadmap](docs/ROADMAP.md) · [Development guide](docs/DEVELOPMENT_GUIDE.md) · [Decisions](docs/DECISIONS.md)

## License

[MIT](LICENSE) © syahronihermawan
