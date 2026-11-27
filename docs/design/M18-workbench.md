# M18 design: Workbench

**Status:** approved and implemented (2026-11-27). The decisions as built are in ADR-027, which wins where this document differs.

## 1. Problem

The main pane shows one process at a time. A day's work needs several side by side: an editor (nvim), an agent (Claude Code), a dev server's output, and a Git tool (lazygit). Without that, DevDock needs tmux or herdr beside it, and they would run processes DevDock does not own. Trying herdr and agent-deck (2026-11-26) confirmed the gap and also showed the trap: free tiling is herdr's identity, not DevDock's.

## 2. Concepts

- **Cell**: a region of the main pane showing one process or agent of the selected workspace, exactly as the main pane does today (its screen if interactive, its output otherwise, with scrollback, typing, and the wheel).
- **Layout**: a tree. A node splits its area in two, side by side or stacked, at a ratio; a leaf is a cell. At most four cells.
- **Preset**: a ready-made tree. M18 builds layouts only from presets:

```text
 single      side by side   stacked      main + 2       grid
┌────────┐  ┌────┬────┐   ┌────────┐   ┌─────┬────┐   ┌────┬────┐
│        │  │    │    │   │        │   │     │    │   │    │    │
│        │  │    │    │   ├────────┤   │     ├────┤   ├────┼────┤
│        │  │    │    │   │        │   │     │    │   │    │    │
└────────┘  └────┴────┘   └────────┘   └─────┴────┘   └────┴────┘
```

- **Ratio**: the share of the root split's first side: 50/50, 60/40, or 70/30. Inner splits stay even.
- **Focus**: one cell has focus (accent border). Keys that act on "the output" (scroll, filter, wrap, info, typing, attach, stop, prompt) act on the focused cell.

Free splitting, closing or swapping cells, and dragging borders would operate on the same tree; they are not in M18.

## 3. How a cell gets its content

The focused cell follows the selection, as the main pane does today: selecting a process or an agent in the left panes shows it in the focused cell. Moving focus to another cell leaves the first one showing what it showed. Focusing an empty cell fills it with a process no cell shows yet (ADR-027's amendment). So filling a two-by-two grid is: `]` three times, then select another process in any cell that should show one.

A cell remembers its process by definition (`process:web`, `agent:claude`), not by run, so it shows the latest run after a restart. A cell whose process was removed from the configuration shows "not in this workspace any more" until something else is selected.

## 4. Keys and mouse

| Key | Action |
|---|---|
| `L` | next preset (single → side by side → stacked → main + 2 → grid → single) |
| `=` | next ratio of the main split (50/50 → 60/40 → 70/30) |
| `]` / `[` | focus the next / previous cell |
| `b` | hide or show the left panes |
| `z` | zoom the focused cell to the whole screen, and back |
| click | focus the cell (a click on a running interactive one types into it, as today) |
| wheel | scrolls the cell under the pointer (or goes to its program, ADR-024) |

All four keys are unused in the Workspaces view today. While typing, every key goes to the program; `Ctrl-]` then `]` leaves and focuses the next cell (ADR-024's "Ctrl-] then a key").

## 5. Sizes

- Cell rectangles come from the tree and the main pane's size; each cell's border and title take one row and two columns, as the main pane's do now.
- Each running interactive process is resized to its cell (ADR-023's `ResizeTerminal`), on a layout, ratio, sidebar, zoom, or window change.
- A preset whose cells would be smaller than 20×5 inside is skipped by `L`, with a message; when the window shrinks below a layout's minimum, the focused cell is shown alone until it grows again.
- With more than one cell and a main pane narrower than 100 columns, the status bar suggests `b`.

## 6. Refresh

- Every visible cell showing a running interactive process has its screen read on the screen tick (100 ms): at most four `Screen` calls per tick over the daemon's socket, each a few kilobytes.
- Managed processes' output arrives as events, as now; each visible cell keeps the lines of its own run.

## 7. Persistence

A layout is kept per workspace, so it is restored when the workspace is selected again or DevDock is opened again.

- **Where:** the task database (`devdock.db`), in a new table added by migration 4: `ui_layouts (project, workspace, document, updated_at)`, keyed by project and workspace.
- **What:** a JSON document with its own version, written and read by the TUI. Version 1 holds the preset, the ratio, the focus, and each cell's process or agent: `{"version":1,"preset":"main-two","ratio":60,"focus":2,"cells":[{"name":"nvim"},{"name":"claude","agent":true},{"name":"web"}]}`. Free splits, if they come, are a version 2 with a tree; version 1 documents stay readable. The storage layer treats the document as opaque text.
- **Ordering:** each document carries when it changed (`updated_at`, Unix nanoseconds), and the database never replaces a newer one with an older one (two TUIs, or a background save still going on when the TUI quit).
- **Saving:** a change is saved once it stayed unchanged for a second (moving through processes changes the focused cell at every key), in the background; what is left is saved when the TUI quits.
- **Why there:** it is already the place for durable user data (ADR-011); SQLite in WAL mode is safe with two TUIs writing; schema changes are numbered migrations; and the document's own version lets the tree grow (free splits later) without new migrations. A JSON file in the state directory would need its own locking and versioning; the configuration file is for what the user writes, and changing it on every layout change would churn it.
- **Failure:** without the database (the Tasks view explains why), layouts work for the session only. A document of an unknown version, or one that no longer parses, is ignored in favour of the single preset.
- **Housekeeping:** removing a workspace or project removes its layouts; renaming a project carries them over (renaming is refused anyway while tasks refer to it).
- **Consequence:** an older DevDock refuses a database at migration 4 ("newer than this DevDock supports"). After upgrading, a daemon from the older build must be restarted (`devdock daemon restart`); `daemon status` already says when versions differ.

## 8. Code

- `internal/tui/workbench.go`: the layout tree, presets, ratio, geometry (rectangles per cell), focus, and the versioned document.
- The model's single-pane view state (the shown process, its logs, output scroll, screen, screen scroll, filter, wrap, info tab, about 40 references) moves into a per-cell struct; the focused cell's is what keys act on. This is done first, as its own step with no behaviour change, the existing tests passing.
- `tui.Layouts`, a small interface (`Layouts`, `SaveLayout`), implemented by `sqlite.Store` and passed in `tui.Options`; all layouts are read once when the TUI starts.
- `internal/storage/sqlite`: migration 4 and `Layouts`, `SaveLayout`, `DeleteLayouts`, `RenameLayouts`; `app.ProjectService` removes or renames layout rows with workspaces and projects through `app.LayoutStore`, best effort.

## 9. Tests

- Geometry: every preset and ratio at several sizes, minimum sizes, odd widths; rectangles never overlap and cover the main pane.
- Document: round trip, unknown version and garbage ignored, a removed process.
- Model: the focused cell follows the selection and the others keep theirs; `]`/`[`/`L`/`=`/`b`/`z`; typing and attach act on the focused cell; a click focuses the cell under it; the wheel goes to the cell under the pointer; every visible interactive cell is resized to its rectangle and refreshed.
- Storage: migration 4 on a database at version 3; save and load; removing a workspace removes its layouts.
- End to end: a two-cell layout shows a shell and a managed process at once, typing goes to the focused one, and the layout comes back after reopening the TUI.
- The existing TUI tests pass unchanged after the first (refactoring) step.

## 10. Risks

| Risk | Mitigation |
|---|---|
| The view-state refactor breaks existing behaviour | its own step first, no behaviour change, the existing tests as the guard |
| Narrow cells make Claude Code or nvim unusable | the 20×5 minimum, the ratio, `b`, and `z` |
| Four screens refreshed every 100 ms | measured in the tests; the tick refreshes visible cells only |
| Migration 4 and an older daemon | documented; `daemon status` shows the version difference |
| Key conflicts | `L`, `=`, `[`, `]`, `b` are free in the Workspaces view; the keymap test presses every listed key |

## 11. Steps

1. Per-cell view state with the single preset (no behaviour change).
2. Presets, ratio, focus, sidebar, zoom, sizes, refresh.
3. Persistence (migration 4, store, housekeeping).
4. End-to-end test, docs (ADR-027, TECHNICAL_SPEC keys, ARCHITECTURE, DATA_MODEL, README).
