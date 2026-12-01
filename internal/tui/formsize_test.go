package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// formSize returns the width and height of the form box on the screen.
func formSize(t *testing.T, m *model) (int, int) {
	t.Helper()
	w, h := 0, 0
	for _, line := range strings.Split(ansi.Strip(m.render()), "\n") {
		if i := strings.Index(line, "╭"); i >= 0 && w == 0 {
			j := strings.LastIndex(line, "╮")
			w = ansi.StringWidth(line[i : j+len("╮")])
		}
		if w > 0 && (strings.Contains(line, "│") || strings.Contains(line, "╰") || strings.Contains(line, "╭")) {
			h++
		}
	}
	if w == 0 {
		t.Fatalf("no form on screen:\n%s", ansi.Strip(m.render()))
	}
	return w, h
}

// Choosing values, in add forms and edit forms alike, never resizes the
// form, even with a warning shown.
func TestFormsKeepTheirSize(t *testing.T) {
	m, _ := projectModel(t)
	right := keyFor("right")

	// Process form: mode, then each restart policy.
	press(m, char('n'))
	openForm(t, m, press(m, char('r')))
	f := m.cform.(*processForm)
	w0, h0 := formSize(t, m)
	f.focus = pfMode
	for range 2 {
		press(m, right)
		if w, h := formSize(t, m); w != w0 || h != h0 {
			t.Errorf("process form, mode %s: %dx%d, was %dx%d", f.mode, w, h, w0, h0)
		}
	}
	f.focus = pfRestart
	for range 3 {
		press(m, right)
		if w, h := formSize(t, m); w != w0 || h != h0 {
			t.Errorf("process form, restart %d: %dx%d, was %dx%d", f.restart, w, h, w0, h0)
		}
	}
	m.cform = nil

	// The edit form is the same form.
	edit := newProcessForm("app", "dev", "web", app.ProcessSpec{Name: "web", Mode: domain.ModeManaged, Executable: "pnpm"}, false, nil, m.width)
	m.cform = edit
	ew, eh := formSize(t, m)
	edit.focus = pfMode
	press(m, right)
	edit.focus = pfRestart
	if w, h := formSize(t, m); w != ew || h != eh || !strings.Contains(ansi.Strip(m.render()), "Edit process web") {
		t.Errorf("edit form after changing the mode: %dx%d, was %dx%d", w, h, ew, eh)
	}
	m.cform = nil

	// Agent form: every permission mode, including those with warnings.
	press(m, char('n'))
	openForm(t, m, press(m, char('a')))
	a := m.cform.(*agentForm)
	a.focus = afPermission
	aw, _ := formSize(t, m)
	for range len(a.info.PermissionModes) {
		press(m, right)
		if w, _ := formSize(t, m); w != aw {
			t.Errorf("agent form, permission %s: width %d, was %d", a.permissionMode().Name, w, aw)
		}
	}
	a.focus = afMode
	press(m, right)
	if w, _ := formSize(t, m); w != aw {
		t.Errorf("agent form, headless: width %d, was %d", w, aw)
	}
	if aw >= m.width-4 {
		t.Errorf("the agent form is %d wide on a %d-column screen", aw, m.width)
	}
}

// A label never runs into its value.
func TestFieldLabelIsSeparated(t *testing.T) {
	m, _ := projectModel(t)
	press(m, char('n'), char('w'))
	view := ansi.Strip(m.render())
	if !strings.Contains(view, "Claude agent   yes") || strings.Contains(view, "Claude agentyes") {
		t.Errorf("label and value:\n%s", view)
	}
	press(m, keyTab)
	if view := ansi.Strip(m.render()); !strings.Contains(view, "Claude agent ‹ yes ›") {
		t.Errorf("focused:\n%s", view)
	}
}
