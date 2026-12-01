package tui

import (
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/domain"
)

func keyFor(name string) tea.KeyPressMsg {
	codes := map[string]rune{
		"up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
		"tab": tea.KeyTab, "enter": tea.KeyEnter, "esc": tea.KeyEscape,
		"pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "home": tea.KeyHome, "end": tea.KeyEnd,
	}
	if c, ok := codes[name]; ok {
		return tea.KeyPressMsg{Code: c}
	}
	switch name {
	case "ctrl+c":
		return keyCtrlC
	case "shift+tab":
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	}
	return char([]rune(name)[0])
}

// TestEveryHelpKeyIsHandled presses every key the help lists, in its view,
// and checks that the view handled it.
func TestEveryHelpKeyIsHandled(t *testing.T) {
	views := map[string]struct {
		sections []helpSection
		model    func() *model
	}{
		"workspaces": {workspaceHelp, func() *model { return newTestModel(t, &fakeService{}) }},
		"tasks":      {taskHelp, func() *model { return taskModel(t, &fakeTasks{list: sampleTasks()}) }},
		"run":        {runHelp, func() *model { m, _, _ := runModel(t); return m }},
	}
	for name, v := range views {
		for _, s := range v.sections {
			for _, b := range s.bindings {
				for _, k := range b.keys {
					msg := keyFor(k)
					if msg.String() != k {
						t.Fatalf("%s: key %q reads as %q", name, k, msg.String())
					}
					if k == "q" || k == "ctrl+c" {
						continue // quits
					}
					m := v.model()
					m.Update(msg)
					if m.unhandledKey != "" {
						t.Errorf("%s: %q (%s) is in the help but not handled", name, k, b.desc)
					}
				}
			}
		}
	}
	// And an unlisted key is reported as unhandled, so the check works.
	m := newTestModel(t, &fakeService{})
	m.Update(char('y'))
	if m.unhandledKey != "y" {
		t.Errorf("unhandled = %q", m.unhandledKey)
	}
}

func TestHelpPopup(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	press(m, char('?'))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Keys: Workspaces", "Navigation", "add a project, workspace, process, or agent", "edit the selected process or agent", "esc close", "[1] Projects"} {
		if !strings.Contains(view, want) {
			t.Errorf("popup view missing %q:\n%s", want, view)
		}
	}
	// q closes the popup rather than quitting.
	if cmd := press(m, char('q')); cmd != nil || m.popup != nil {
		t.Error("q should close the popup")
	}

	tm := taskModel(t, &fakeTasks{list: sampleTasks()})
	press(tm, char('?'))
	if view := ansi.Strip(tm.render()); !strings.Contains(view, "Keys: Tasks") || !strings.Contains(view, "check or uncheck a criterion") {
		t.Errorf("tasks help:\n%s", view)
	}
	rm, _, _ := runModel(t)
	press(rm, char('?'))
	if view := ansi.Strip(rm.render()); !strings.Contains(view, "Keys: Multi-agent run") {
		t.Errorf("run help:\n%s", view)
	}

	// In a short terminal the popup scrolls and still fits.
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	press(m, char('?'))
	first := ansi.Strip(m.render())
	if !strings.Contains(first, "j/k scroll") || strings.Contains(first, "Ctrl-]") {
		t.Errorf("short popup:\n%s", first)
	}
	press(m, keyFor("end"))
	if last := ansi.Strip(m.render()); !strings.Contains(last, "show the last message in full") {
		t.Errorf("scrolled popup:\n%s", last)
	}
	for _, l := range strings.Split(m.render(), "\n") {
		if lipgloss.Width(l) > 60 {
			t.Errorf("line too wide: %q", ansi.Strip(l))
		}
	}
	if n := len(strings.Split(m.render(), "\n")); n != 20 {
		t.Errorf("%d lines", n)
	}
}

func TestMessagePopup(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	m.setMessage("start app/dev: 2 problems:\n  - web: executable not found\n  - shell: working directory missing", true)
	if view := ansi.Strip(m.render()); !strings.Contains(view, "start app/dev: 2 problems:  (m: more)") {
		t.Errorf("footer:\n%s", view)
	}
	press(m, char('m'))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Error", "web: executable not found", "shell: working directory missing"} {
		if !strings.Contains(view, want) {
			t.Errorf("message popup missing %q:\n%s", want, view)
		}
	}
	press(m, keyFor("esc"))
	if m.popup != nil {
		t.Error("esc did not close")
	}
	m.setMessage("", false)
	press(m, char('m'))
	if m.popup != nil || m.message != "no message to show" {
		t.Errorf("empty message: %q", m.message)
	}
}

func TestLogScroll(t *testing.T) {
	svc := &fakeService{statuses: []domain.ProcessStatus{running("app", "dev", "web", 1, domain.ModeManaged)}}
	id := svc.statuses[0].ID
	svc.logs = map[domain.ProcessID][]domain.LogLine{}
	for i := range 100 {
		svc.logs[id] = append(svc.logs[id], domain.LogLine{Text: "line " + strconv.Itoa(i)})
	}
	m := newTestModel(t, svc)
	press(m, keyTab) // select web
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "line 99") || strings.Contains(view, "newer lines") {
		t.Fatalf("not following:\n%s", view)
	}
	page := m.logHeight() - 1
	press(m, keyFor("pgup"))
	view = ansi.Strip(m.render())
	if strings.Contains(view, "line 99") || !strings.Contains(view, strconv.Itoa(page)+" newer lines (end: follow)") {
		t.Fatalf("pgup:\n%s", view)
	}
	// New output keeps the scrolled view in place.
	m.Update(eventMsg(domain.ProcessEvent{Type: domain.EventOutput, ID: id, Line: domain.LogLine{Text: "line 100"}}))
	if view := ansi.Strip(m.render()); !strings.Contains(view, strconv.Itoa(page+1)+" newer lines") {
		t.Errorf("after output:\n%s", view)
	}
	press(m, keyFor("home"))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "line 0") {
		t.Errorf("home:\n%s", view)
	}
	press(m, keyFor("end"))
	if view := ansi.Strip(m.render()); !strings.Contains(view, "line 100") || strings.Contains(view, "newer lines") {
		t.Errorf("end:\n%s", view)
	}
	press(m, keyFor("pgup"), keyFor("pgdown"))
	if m.cell().logScroll != 0 {
		t.Errorf("pgdown back = %d", m.cell().logScroll)
	}
}
