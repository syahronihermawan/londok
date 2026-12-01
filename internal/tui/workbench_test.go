package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Every preset at every ratio covers the area exactly, with as many cells as
// it has, none overlapping.
func TestPresetRects(t *testing.T) {
	area := rect{x: 38, y: 1, w: 83, h: 37}
	want := [presetCount]int{1, 2, 2, 3, 4}
	for p := range presetCount {
		for _, ratio := range ratios {
			rs, ok := presetRects(p, ratio, area)
			if !ok || len(rs) != want[p] {
				t.Errorf("%s %d: %d cells, fits %v", presetNames[p], ratio, len(rs), ok)
				continue
			}
			covered := 0
			for i, a := range rs {
				covered += a.w * a.h
				if a.x < area.x || a.y < area.y || a.x+a.w > area.x+area.w || a.y+a.h > area.y+area.h {
					t.Errorf("%s %d: cell %d %+v outside the area", presetNames[p], ratio, i, a)
				}
				for j, b := range rs {
					if i < j && a.x < b.x+b.w && b.x < a.x+a.w && a.y < b.y+b.h && b.y < a.y+a.h {
						t.Errorf("%s %d: cells %d and %d overlap", presetNames[p], ratio, i, j)
					}
				}
			}
			if covered != area.w*area.h {
				t.Errorf("%s %d: cells cover %d of %d", presetNames[p], ratio, covered, area.w*area.h)
			}
		}
	}
	if rs, _ := presetRects(presetSideBySide, 70, area); rs[0].w != 58 || rs[1].w != 25 {
		t.Errorf("70/30 of 83 columns: %d and %d", rs[0].w, rs[1].w)
	}
	if _, ok := presetRects(presetGrid, 50, rect{w: 40, h: 12}); ok {
		t.Error("a grid in 40×12 should not fit")
	}
}

// workbenchModel shows app/dev with web (managed) and shell (interactive)
// running.
func workbenchModel(t *testing.T) (*model, *fakeService, domain.ProcessStatus, domain.ProcessStatus) {
	t.Helper()
	web := running("app", "dev", "web", 1, domain.ModeManaged)
	shell := running("app", "dev", "shell", 1, domain.ModeInteractive)
	svc := &fakeService{
		statuses: []domain.ProcessStatus{web, shell},
		logs:     map[domain.ProcessID][]domain.LogLine{web.ID: repeatLog("web says hi", 1)},
		screens:  map[domain.ProcessID][]string{shell.ID: {"$ shell prompt"}},
	}
	m := newTestModel(t, svc)
	press(m, keyTab) // the processes pane; web is selected
	return m, svc, web, shell
}

// The focused cell shows the selection; focusing another cell selects what
// it shows, and an empty one takes the selection.
func TestWorkbenchCells(t *testing.T) {
	m, svc, web, shell := workbenchModel(t)
	press(m, char('L'))
	if b := m.bench(); b.preset != presetSideBySide || b.cellCount() != 2 || m.message != "layout: side by side" {
		t.Fatalf("after L: preset %d, message %q", b.preset, m.message)
	}
	press(m, char(']'), keyDown) // the empty second cell, then select shell
	b := m.bench()
	if b.focus != 1 || b.cells[0].entry.Name != "web" || b.cells[1].entry.Name != "shell" {
		t.Fatalf("cells: focus %d, %q and %q", b.focus, b.cells[0].entry.Name, b.cells[1].entry.Name)
	}
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "web says hi") || !strings.Contains(view, "$ shell prompt") {
		t.Errorf("both cells should show:\n%s", view)
	}

	// Focusing the first cell selects web again; keys act on it.
	press(m, char('['))
	if _, e, _, _ := m.selectedProcess(); m.bench().focus != 0 || e.Name != "web" {
		t.Errorf("after [: focus %d, selected %q", m.bench().focus, e.Name)
	}
	run(t, m, press(m, char('d')))
	if got := svc.called(); got != "stop "+string(web.ID) {
		t.Errorf("d stopped %q, want the focused cell's web", got)
	}

	// Output of a cell that is not focused still arrives in it.
	m.Update(eventMsg(domain.ProcessEvent{Type: domain.EventOutput, ID: shell.ID, Line: domain.LogLine{Text: "late shell line"}}))
	if logs := m.bench().cells[1].logs; len(logs) == 0 || logs[len(logs)-1].text != "late shell line" {
		t.Errorf("cell 1 logs = %+v", logs)
	}
	m.Update(eventMsg(domain.ProcessEvent{Type: domain.EventOutput, ID: web.ID, Line: domain.LogLine{Text: "web again"}}))
	if logs := m.bench().cells[0].logs; logs[len(logs)-1].text != "web again" {
		t.Errorf("cell 0 logs = %+v", logs)
	}
}

// Each shown interactive process is fitted to its cell; one shown twice
// takes the focused cell's size only.
func TestWorkbenchResizesCells(t *testing.T) {
	m, svc, _, shell := workbenchModel(t)
	press(m, char('L'), char('L'), char('L')) // main + 2
	press(m, keyDown)                         // shell in the main cell
	press(m, char(']'), keyDown)              // the second cell gets web; select shell there too
	svc.resized = nil
	m.Update(screenTickMsg{})
	rs := m.cellRects()
	want := fmt.Sprintf("%s %dx%d", shell.ID, rs[1].w-2, rs[1].h-2)
	if !slices.Equal(svc.resized, []string{want}) {
		t.Errorf("resized = %q, want only %q (the focused cell)", svc.resized, want)
	}

	press(m, char('='))
	if m.bench().ratio != 60 || rs[0].w >= m.cellRects()[0].w {
		t.Errorf("ratio %d: main cell %d wide, was %d", m.bench().ratio, m.cellRects()[0].w, rs[0].w)
	}

	// Hiding the left panes widens the cells; zoom shows the focused one.
	before := m.mainArea().w
	press(m, char('b'))
	if !m.sidebarHidden || m.mainArea().w <= before || m.mainArea().x != 0 {
		t.Errorf("b: hidden %v, main area %+v", m.sidebarHidden, m.mainArea())
	}
	press(m, char('z'))
	if rs := m.cellRects(); len(rs) != 1 || rs[1].w != m.mainArea().w {
		t.Errorf("zoom: %+v", rs)
	}
}

// Each workspace has its own workbench.
func TestWorkbenchPerWorkspace(t *testing.T) {
	m, _, _, _ := workbenchModel(t)
	press(m, char('L'), keyDown) // side by side; shell in the first cell
	press(m, char('1'), keyDown) // app/ci
	if b := m.bench(); b.preset != presetSingle {
		t.Errorf("app/ci starts with %s", presetNames[b.preset])
	}
	press(m, keyUp) // back to app/dev
	b := m.bench()
	if _, e, _, _ := m.selectedProcess(); b.preset != presetSideBySide || e.Name != "shell" {
		t.Errorf("app/dev again: %s, selected %q", presetNames[b.preset], e.Name)
	}
}

// A click focuses the cell under it; the wheel scrolls the cell under it.
func TestWorkbenchMouse(t *testing.T) {
	m, _, _, _ := workbenchModel(t)
	press(m, char('L'))
	second := m.cellRects()[1]
	m.Update(tea.MouseClickMsg{X: second.x + 3, Y: second.y + 3, Button: tea.MouseLeft})
	if m.bench().focus != 1 {
		t.Errorf("click: focus %d", m.bench().focus)
	}
	m.stopTyping() // the click typed into the shell it filled the cell with
	first := m.cellRects()[0]
	m.Update(tea.MouseWheelMsg{X: first.x + 3, Y: first.y + 3, Button: tea.MouseWheelUp})
	if m.bench().focus != 0 {
		t.Errorf("wheel: focus %d", m.bench().focus)
	}
}

// A layout that does not fit is skipped.
func TestWorkbenchTooSmall(t *testing.T) {
	m, _, _, _ := workbenchModel(t)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 14})
	press(m, char('L'))
	if b := m.bench(); b.preset != presetSingle || !m.messageIsErr {
		t.Errorf("preset %s, message %q", presetNames[b.preset], m.message)
	}
}

type fakeLayouts struct {
	saved map[string]app.Layout
	list  []app.Layout
}

func (f *fakeLayouts) Layouts(context.Context) ([]app.Layout, error) { return f.list, nil }

func (f *fakeLayouts) SaveLayout(_ context.Context, l app.Layout) error {
	if f.saved == nil {
		f.saved = map[string]app.Layout{}
	}
	f.saved[l.Project+"/"+l.Workspace] = l
	return nil
}

func TestLayoutDocument(t *testing.T) {
	b := newWorkbench()
	b.preset, b.ratio, b.focus = presetMainTwo, 60, 2
	b.cells[0].entry = cellEntry{Name: "nvim"}
	b.cells[1].entry = cellEntry{Name: "claude", Agent: true}
	b.cells[3].entry = cellEntry{Name: "beyond the layout"}
	doc := b.document()
	if want := `{"version":1,"preset":"main-two","ratio":60,"focus":2,"cells":[{"name":"nvim"},{"name":"claude","agent":true},{"name":""}]}`; doc != want {
		t.Errorf("document = %s", doc)
	}
	got, ok := decodeWorkbench("app", "dev", doc)
	if !ok || got.preset != presetMainTwo || got.ratio != 60 || got.focus != 2 || got.cells[1].entry != b.cells[1].entry || got.project != "app" {
		t.Errorf("decoded %+v, %v", got, ok)
	}
	for _, bad := range []string{`{"version":2,"preset":"grid"}`, `{"version":1,"preset":"spiral"}`, `not json`} {
		if _, ok := decodeWorkbench("app", "dev", bad); ok {
			t.Errorf("%s was accepted", bad)
		}
	}
	if got, _ := decodeWorkbench("app", "dev", `{"version":1,"preset":"grid","ratio":33,"focus":9}`); got.ratio != 50 || got.focus != 3 {
		t.Errorf("odd ratio and focus: ratio %d focus %d", got.ratio, got.focus)
	}
}

// Saved workbenches come back; a change is saved once it settles, and
// whatever is left when quitting.
func TestLayoutsSavedAndRestored(t *testing.T) {
	m, _, _, _ := workbenchModel(t)
	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	store := &fakeLayouts{list: []app.Layout{{Project: "app", Workspace: "dev",
		Document: `{"version":1,"preset":"side-by-side","ratio":70,"focus":1,"cells":[{"name":"web"},{"name":"shell"}]}`}}}
	m.layouts = store
	if err := m.loadLayouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := m.bench()
	if _, e, _, _ := m.selectedProcess(); b.preset != presetSideBySide || b.ratio != 70 || b.focus != 1 || e.Name != "shell" {
		t.Fatalf("restored: %s %d focus %d, selected %q", presetNames[b.preset], b.ratio, b.focus, e.Name)
	}
	if b.cells[0].logID == "" {
		t.Error("the other cell was not loaded")
	}

	press(m, char('='))
	if due := m.saveLayouts(now.Add(500 * time.Millisecond)); len(due) != 0 {
		t.Errorf("saved before the change settled: %v", due)
	}
	cmd := m.saveLayoutsCmd()
	if cmd != nil {
		t.Error("nothing should be due yet")
	}
	now = now.Add(layoutSaveDelay)
	if cmd := m.saveLayoutsCmd(); cmd == nil {
		t.Fatal("the change was not saved")
	} else {
		cmd()
	}
	if l := store.saved["app/dev"]; !strings.Contains(l.Document, `"ratio":50`) || !l.ChangedAt.Equal(now.Add(-layoutSaveDelay)) {
		t.Errorf("saved %+v", l)
	}

	// Quitting saves what changed even if it did not settle.
	press(m, char('L'))
	if due := m.saveLayouts(time.Time{}); len(due) != 1 || !strings.Contains(due[0].Document, `"preset":"stacked"`) {
		t.Errorf("on quit: %+v", due)
	}
	if due := m.saveLayouts(time.Time{}); len(due) != 0 {
		t.Errorf("saved twice: %+v", due)
	}
}

// Enter on a running managed process says how to type into it.
func TestEnterOnManagedProcess(t *testing.T) {
	m, _, _, _ := workbenchModel(t) // web, managed, is selected
	if cmd := press(m, keyEnter); cmd != nil || !strings.Contains(m.message, "make it interactive (e)") {
		t.Errorf("cmd %v, message %q", cmd, m.message)
	}
}

// Cells do not repeat one another by accident: an empty cell focused with ]
// or a click gets a process no cell shows yet, and the wheel never moves the
// focus to an empty cell. (Regression: a 2×2 grid showed one shell four
// times.)
func TestWorkbenchCellsDoNotRepeat(t *testing.T) {
	m, _, _, _ := workbenchModel(t)
	press(m, keyDown) // shell
	for range 4 {
		press(m, char('L')) // the grid
	}
	press(m, char(']'))
	b := m.bench()
	if b.cells[0].entry.Name != "shell" || b.cells[1].entry.Name != "web" {
		t.Fatalf("after ]: %q and %q", b.cells[0].entry.Name, b.cells[1].entry.Name)
	}
	press(m, char(']')) // nothing is left to show
	if !strings.Contains(m.message, "every process and agent of this workspace is shown") {
		t.Errorf("message = %q", m.message)
	}

	// The wheel over an empty cell leaves the focus where it is.
	m2, _, _, _ := workbenchModel(t)
	for range 4 {
		press(m2, char('L'))
	}
	for i := 1; i < 4; i++ {
		r := m2.cellRects()[i]
		m2.Update(tea.MouseWheelMsg{X: r.x + 3, Y: r.y + 3, Button: tea.MouseWheelDown})
	}
	if b := m2.bench(); b.focus != 0 || b.cells[1].entry.Name != "" || b.cells[2].entry.Name != "" || b.cells[3].entry.Name != "" {
		t.Errorf("the wheel filled cells: focus %d, %+v", b.focus, b.cells[1].entry)
	}
}

// A saved layout that shows a process twice shows it once.
func TestLayoutDocumentDropsRepeats(t *testing.T) {
	b, ok := decodeWorkbench("app", "dev", `{"version":1,"preset":"grid","ratio":50,"focus":0,"cells":[{"name":"shell"},{"name":"shell"},{"name":"web"},{"name":"shell"}]}`)
	if !ok || b.cells[0].entry.Name != "shell" || b.cells[1].entry.Name != "" || b.cells[2].entry.Name != "web" || b.cells[3].entry.Name != "" {
		t.Errorf("decoded %+v %+v %+v %+v", b.cells[0].entry, b.cells[1].entry, b.cells[2].entry, b.cells[3].entry)
	}
}
