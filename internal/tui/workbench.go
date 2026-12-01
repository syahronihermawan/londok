package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// The Workbench (M18): the main pane holds one to four cells, each showing a
// process or an agent of the selected workspace. The focused cell always
// shows the selection in the left panes, so the keys about a process (enter,
// a, d, e, p, scrolling) act on it; focusing another cell selects what it
// shows. Layouts come from presets but are trees inside, so free splits can
// follow without a rewrite.

// maxCells bounds the cells of a layout.
const maxCells = 4

// Minimum inside of a cell; presets that would make cells smaller are
// skipped, and a smaller window shows the focused cell alone.
const (
	minCellCols = 20
	minCellRows = 5
)

// cellView is what one cell shows, and how.
type cellView struct {
	// entry is what the cell shows: a process or agent of the workspace;
	// the zero value is an empty cell.
	entry cellEntry
	// logID is the run whose output the cell shows, and logs its lines.
	logID domain.ProcessID
	logs  []logLine
	// logScroll is how many lines the output is scrolled up from the
	// newest; 0 follows new output.
	logScroll int
	// screen is the terminal screen of screenID, when the cell shows one
	// (screen.go); screenScroll is how far it is scrolled back into its
	// scrollback, 0 showing it as the program draws it.
	screen       *app.TerminalScreen
	screenID     domain.ProcessID
	screenScroll int
	out          outputView
	showInfo     bool
}

// cellEntry names a process or an agent by definition, so a cell shows its
// latest run.
type cellEntry struct {
	Name  string `json:"name"`
	Agent bool   `json:"agent,omitempty"`
}

// Presets, in the order L cycles through them.
const (
	presetSingle = iota
	presetSideBySide
	presetStacked
	presetMainTwo
	presetGrid
	presetCount
)

var presetNames = [presetCount]string{"single", "side by side", "stacked", "main + 2", "grid"}

// ratios are the main split's shares of its first side, in the order =
// cycles through them.
var ratios = []int{50, 60, 70}

// workbench is a workspace's layout and cells.
type workbench struct {
	project, workspace string
	preset             int
	ratio              int // percent of the main split's first side
	focus              int
	cells              [maxCells]cellView
	// dirty marks a change not saved yet, made at changedAt.
	dirty     bool
	changedAt time.Time
}

func newWorkbench() *workbench { return &workbench{ratio: ratios[0]} }

// cellCount is how many cells the preset has.
func (b *workbench) cellCount() int { return len(presetTree(b.preset, b.ratio).leaves()) }

// layoutNode is a layout tree: a leaf is a cell, any other node splits its
// area in two, side by side or stacked, giving ratio percent to first.
type layoutNode struct {
	cell          int
	sideBySide    bool
	ratio         int
	first, second *layoutNode
}

func leaf(cell int) *layoutNode { return &layoutNode{cell: cell} }

func split(sideBySide bool, ratio int, first, second *layoutNode) *layoutNode {
	return &layoutNode{sideBySide: sideBySide, ratio: ratio, first: first, second: second}
}

// presetTree builds a preset's tree. Cells are numbered in reading order:
// left to right, then top to bottom.
func presetTree(preset, ratio int) *layoutNode {
	switch preset {
	case presetSideBySide:
		return split(true, ratio, leaf(0), leaf(1))
	case presetStacked:
		return split(false, ratio, leaf(0), leaf(1))
	case presetMainTwo:
		return split(true, ratio, leaf(0), split(false, 50, leaf(1), leaf(2)))
	case presetGrid:
		return split(true, ratio, split(false, 50, leaf(0), leaf(2)), split(false, 50, leaf(1), leaf(3)))
	}
	return leaf(0)
}

func (n *layoutNode) leaves() []int {
	if n.first == nil {
		return []int{n.cell}
	}
	return append(n.first.leaves(), n.second.leaves()...)
}

// rect is an area of the screen.
type rect struct{ x, y, w, h int }

func (r rect) contains(x, y int) bool { return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h }

// place sets the rectangle of each cell of the tree within r.
func (n *layoutNode) place(r rect, out map[int]rect) {
	if n.first == nil {
		out[n.cell] = r
		return
	}
	a, b := r, r
	if n.sideBySide {
		a.w = r.w * n.ratio / 100
		b.x, b.w = r.x+a.w, r.w-a.w
	} else {
		a.h = r.h * n.ratio / 100
		b.y, b.h = r.y+a.h, r.h-a.h
	}
	n.first.place(a, out)
	n.second.place(b, out)
}

// presetRects returns the cells' rectangles within area, and whether every
// cell is at least the minimum size.
func presetRects(preset, ratio int, area rect) (map[int]rect, bool) {
	out := map[int]rect{}
	presetTree(preset, ratio).place(area, out)
	for _, r := range out {
		if r.w-2 < minCellCols || r.h-2 < minCellRows {
			return out, false
		}
	}
	return out, true
}

// bench is the selected workspace's workbench, made on first use.
func (m *model) bench() *workbench {
	var project, workspace string
	if row, ok := m.selectedRow(); ok {
		project, workspace = row.project.Name, row.workspace.Name
	}
	key := defKey(project, workspace, "")
	b, ok := m.benches[key]
	if !ok {
		b = newWorkbench()
		b.project, b.workspace = project, workspace
		m.benches[key] = b
	}
	return b
}

// cell is the focused cell.
func (m *model) cell() *cellView {
	b := m.bench()
	return &b.cells[b.focus]
}

// mainArea is the main pane's area on the screen.
func (m *model) mainArea() rect {
	g := m.geometry()
	if m.zoom {
		return rect{w: g.mainW, h: g.bodyH} // no header
	}
	return rect{x: g.leftW, y: 1, w: g.mainW, h: g.bodyH}
}

// cellRects returns the rectangles of the cells shown: all of the layout's,
// or the focused cell alone when zoomed or when the layout does not fit.
func (m *model) cellRects() map[int]rect {
	b, area := m.bench(), m.mainArea()
	if b.preset != presetSingle && !m.zoom {
		if rs, ok := presetRects(b.preset, b.ratio, area); ok {
			return rs
		}
	}
	return map[int]rect{b.focus: area}
}

// cellAt returns the shown cell at a screen position.
func (m *model) cellAt(x, y int) (int, rect, bool) {
	for i, r := range m.cellRects() {
		if r.contains(x, y) {
			return i, r, true
		}
	}
	return 0, rect{}, false
}

// target returns what cell i shows: for the focused cell, the selection.
func (m *model) target(i int) (wsRow, entry, domain.ProcessStatus, bool) {
	b := m.bench()
	if i == b.focus {
		return m.selectedProcess()
	}
	row, ok := m.selectedRow()
	want := b.cells[i].entry
	if !ok || want.Name == "" {
		return wsRow{}, entry{}, domain.ProcessStatus{}, false
	}
	for _, e := range row.entries() {
		if e.Name == want.Name && e.Agent == want.Agent {
			st, started := m.entryStatus(row, e)
			return row, e, st, started
		}
	}
	return row, entry{}, domain.ProcessStatus{}, false
}

// focusCell moves the focus to cell i and selects what it shows. An empty
// cell gets the first process or agent no cell shows yet, so cells do not
// repeat one another; when every one is shown already, it shows the
// selection, as the focused cell always does, and says so.
func (m *model) focusCell(i int) {
	b := m.bench()
	if i == b.focus || i < 0 || i >= b.cellCount() {
		return
	}
	m.stopTyping()
	b.focus = i
	m.markChanged()
	e := b.cells[i].entry
	if e.Name == "" {
		var ok bool
		if e, ok = m.unshownEntry(); !ok {
			m.setMessage("every process and agent of this workspace is shown; select one for this cell", false)
		}
	}
	m.selectEntry(e)
	m.loadLogs()
}

// unshownEntry returns the first process or agent of the workspace, in
// configuration order, that no shown cell other than the focused one shows.
func (m *model) unshownEntry() (cellEntry, bool) {
	row, ok := m.selectedRow()
	if !ok {
		return cellEntry{}, false
	}
	b := m.bench()
	shown := map[cellEntry]bool{}
	for i := range m.cellRects() {
		if i != b.focus {
			shown[b.cells[i].entry] = true
		}
	}
	for _, e := range row.entries() {
		if ce := (cellEntry{Name: e.Name, Agent: e.Agent}); !shown[ce] {
			return ce, true
		}
	}
	return cellEntry{}, false
}

// selectEntry selects a process or agent of the workspace in the left
// panes, if it is there.
func (m *model) selectEntry(e cellEntry) {
	row, ok := m.selectedRow()
	if !ok || e.Name == "" {
		return
	}
	list, cursor, subject := row.processEntries(), &m.procCursor, paneProcesses
	if e.Agent {
		list, cursor, subject = row.agentEntries(), &m.agentCursor, paneAgents
	}
	for j, x := range list {
		if x.Name == e.Name {
			*cursor, m.subject = j, subject
			if m.focus == paneProcesses || m.focus == paneAgents {
				m.focus = subject
			}
			return
		}
	}
}

// cycleLayout moves to the next preset that fits the main pane.
func (m *model) cycleLayout() {
	b, area := m.bench(), m.mainArea()
	for p := (b.preset + 1) % presetCount; p != b.preset; p = (p + 1) % presetCount {
		if _, ok := presetRects(p, b.ratio, area); ok || p == presetSingle {
			b.preset = p
			m.markChanged()
			if b.focus >= b.cellCount() {
				m.focusCell(0)
			}
			m.zoom = false
			m.setMessage("layout: "+presetNames[p], false)
			m.loadCells()
			return
		}
	}
	m.setMessage("the main pane is too small for more cells; make the terminal larger, or hide the left panes (b)", true)
}

// cycleRatio moves the main split to its next ratio.
func (m *model) cycleRatio() {
	b := m.bench()
	if b.preset == presetSingle {
		m.setMessage("one cell has nothing to share; press L for a layout with more", true)
		return
	}
	for i, r := range ratios {
		if r == b.ratio {
			b.ratio = ratios[(i+1)%len(ratios)]
			m.markChanged()
			break
		}
	}
	m.setMessage(fmtRatio(b.ratio), false)
	m.refreshScreen()
}

func fmtRatio(r int) string { return fmt.Sprintf("main split: %d/%d", r, 100-r) }

// cycleCell focuses the next (delta 1) or previous (-1) cell of the layout.
func (m *model) cycleCell(delta int) {
	b := m.bench()
	n := b.cellCount()
	if n == 1 {
		return
	}
	m.focusCell(((b.focus+delta)%n + n) % n)
}

// loadCells loads what every shown cell other than the focused one shows.
func (m *model) loadCells() {
	b := m.bench()
	for i := range m.cellRects() {
		if i != b.focus {
			m.loadCell(i)
		}
	}
	m.refreshScreen()
}

// loadCell loads the output of what cell i shows (not the focused cell,
// which loadLogs loads from the selection).
func (m *model) loadCell(i int) {
	c := &m.bench().cells[i]
	c.logs, c.logScroll, c.screenScroll = nil, 0, 0
	_, _, st, ok := m.target(i)
	if !ok {
		c.logID = ""
		return
	}
	c.logID = st.ID
	lines, err := m.svc.Logs(st.ID, logLines)
	if err != nil {
		return
	}
	for _, l := range lines {
		c.logs = append(c.logs, newLogLine(l))
	}
}

// Layouts keeps workbenches across sessions, one document per workspace
// (the task database, ADR-027).
type Layouts interface {
	Layouts(ctx context.Context) ([]app.Layout, error)
	SaveLayout(ctx context.Context, l app.Layout) error
}

// layoutSaveDelay is how long a workbench stays unchanged before it is
// saved: moving through processes changes the focused cell at every key.
const layoutSaveDelay = time.Second

// layoutVersion is the layout document's version. A later one (free splits,
// say) adds fields or a tree; documents of other versions are ignored.
const layoutVersion = 1

// presetIDs name presets in layout documents; they never change.
var presetIDs = [presetCount]string{"single", "side-by-side", "stacked", "main-two", "grid"}

type layoutDoc struct {
	Version int         `json:"version"`
	Preset  string      `json:"preset"`
	Ratio   int         `json:"ratio"`
	Focus   int         `json:"focus"`
	Cells   []cellEntry `json:"cells"`
}

func (b *workbench) document() string {
	doc := layoutDoc{Version: layoutVersion, Preset: presetIDs[b.preset], Ratio: b.ratio, Focus: b.focus}
	for i := range b.cellCount() {
		doc.Cells = append(doc.Cells, b.cells[i].entry)
	}
	data, _ := json.Marshal(doc)
	return string(data)
}

// decodeWorkbench reads a layout document, or reports that it cannot.
func decodeWorkbench(project, workspace, document string) (*workbench, bool) {
	var doc layoutDoc
	if json.Unmarshal([]byte(document), &doc) != nil || doc.Version != layoutVersion {
		return nil, false
	}
	b := newWorkbench()
	b.project, b.workspace = project, workspace
	b.preset = slices.Index(presetIDs[:], doc.Preset)
	if b.preset < 0 {
		return nil, false
	}
	if slices.Contains(ratios, doc.Ratio) {
		b.ratio = doc.Ratio
	}
	// A process in two cells is shown in the first only: duplicates came
	// from a fault in the first Workbench (an empty cell took the focused
	// one's process); an empty cell is filled again when focused.
	seen := map[cellEntry]bool{}
	for i, e := range doc.Cells {
		if i < maxCells && !seen[e] {
			b.cells[i].entry = e
			seen[e] = e.Name != ""
		}
	}
	b.focus = clamp(doc.Focus, 0, b.cellCount()-1)
	return b, true
}

// loadLayouts restores the saved workbenches. One that cannot be read is
// left out: its workspace starts with a single cell.
func (m *model) loadLayouts(ctx context.Context) error {
	list, err := m.layouts.Layouts(ctx)
	if err != nil {
		return err
	}
	for _, l := range list {
		if b, ok := decodeWorkbench(l.Project, l.Workspace, l.Document); ok {
			m.benches[defKey(l.Project, l.Workspace, "")] = b
		}
	}
	m.workspaceChanged()
	return nil
}

// markChanged notes that the selected workspace's workbench changed.
func (m *model) markChanged() {
	b := m.bench()
	if b.workspace == "" {
		return // no workspace selected; nothing to keep
	}
	b.dirty, b.changedAt = true, m.now()
}

// saveLayouts saves the workbenches that changed and then stayed unchanged
// for layoutSaveDelay, or all that changed if now is zero (when quitting).
func (m *model) saveLayouts(now time.Time) []app.Layout {
	if m.layouts == nil {
		return nil
	}
	var due []app.Layout
	for _, b := range m.benches {
		if b.dirty && (now.IsZero() || now.Sub(b.changedAt) >= layoutSaveDelay) {
			b.dirty = false
			due = append(due, app.Layout{Project: b.project, Workspace: b.workspace, Document: b.document(), ChangedAt: b.changedAt})
		}
	}
	return due
}

type layoutSaveFailedMsg struct{ err error }

// saveLayoutsCmd saves the workbenches that are due, in the background.
func (m *model) saveLayoutsCmd() tea.Cmd {
	due := m.saveLayouts(m.now())
	if len(due) == 0 {
		return nil
	}
	ctx, store := m.ctx, m.layouts
	return func() tea.Msg {
		for _, l := range due {
			if err := store.SaveLayout(ctx, l); err != nil {
				return layoutSaveFailedMsg{err}
			}
		}
		return nil
	}
}
