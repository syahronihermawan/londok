package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// fakeEditor records task edits made through the form.
type fakeEditor struct {
	*fakeTasks
	added  []app.NewTask
	edits  []app.TaskEdit
	addErr error
	deps   domain.Dependencies
}

func (f *fakeEditor) AddTask(_ context.Context, n app.NewTask) (domain.Task, error) {
	if f.addErr != nil {
		return domain.Task{}, f.addErr
	}
	f.added = append(f.added, n)
	return domain.Task{ID: domain.TaskID(10 + len(f.added)), Title: n.Title}, nil
}

func (f *fakeEditor) EditTask(_ context.Context, id domain.TaskID, e app.TaskEdit) (domain.Task, error) {
	f.edits = append(f.edits, e)
	return domain.Task{ID: id}, nil
}

func (f *fakeEditor) Assign(_ context.Context, id domain.TaskID, a string) (domain.Task, error) {
	f.record(fmt.Sprintf("assign %s %q", id, a))
	return domain.Task{}, nil
}

func (f *fakeEditor) Depend(_ context.Context, task, on domain.TaskID) error {
	f.record(fmt.Sprintf("depend %s %s", task, on))
	return nil
}

func (f *fakeEditor) Undepend(_ context.Context, task, on domain.TaskID) error {
	f.record(fmt.Sprintf("undepend %s %s", task, on))
	return nil
}

func (f *fakeEditor) Dependencies(context.Context) (domain.Dependencies, error) { return f.deps, nil }

func editorModel(t *testing.T) (*model, *fakeEditor) {
	t.Helper()
	ed := &fakeEditor{fakeTasks: &fakeTasks{list: sampleTasks()}, deps: domain.Dependencies{1: {5, 6}}}
	m := taskModel(t, ed.fakeTasks)
	m.tasks, m.editor = ed, ed
	return m, ed
}

// typeText sends each rune as a key press.
func typeText(m *model, s string) {
	for _, r := range s {
		if r == '\n' {
			m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			continue
		}
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func save(t *testing.T, m *model) tea.Msg {
	t.Helper()
	_, cmd := m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if cmd == nil {
		return nil
	}
	msg := cmd()
	m.Update(msg)
	return msg
}

func TestNewTaskForm(t *testing.T) {
	m, ed := editorModel(t)
	press(m, char('n'))
	if m.form == nil {
		t.Fatal("n did not open the form")
	}
	view := ansi.Strip(m.render())
	for _, want := range []string{"New task", "Project", "app", "Workspace", "(none)", "Title", "ctrl+s save"} { // app has two workspaces: none preselected
		if !strings.Contains(view, want) {
			t.Errorf("form missing %q:\n%s", want, view)
		}
	}

	// Choose project lib (it has an agent), workspace dev; the title is
	// focused first, so go back to the selectors.
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}) // workspace
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}) // project
	m.Update(tea.KeyPressMsg{Code: tea.KeyRight})                  // lib, whose only workspace dev is preselected
	m.Update(keyTab)                                               // workspace
	if view := ansi.Strip(m.render()); !strings.Contains(view, "‹ dev ›") {
		t.Errorf("workspace selector:\n%s", view)
	}
	m.Update(keyTab) // title
	typeText(m, "Add login")
	m.Update(keyTab) // description
	typeText(m, "Use OAuth.\nKeep it small.")
	m.Update(keyTab) // criteria
	typeText(m, "has tests\nrun:web suite passes\n\n")
	m.Update(keyTab) // assignee
	m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	m.Update(keyTab) // depends on
	typeText(m, "t1, T2")
	if view := ansi.Strip(m.render()); !strings.Contains(view, "dev/claude") {
		t.Errorf("assignee:\n%s", view)
	}

	save(t, m)
	if m.form != nil {
		t.Fatalf("form still open: %q", m.form.err)
	}
	want := app.NewTask{Project: "lib", Workspace: "dev", Title: "Add login", Description: "Use OAuth.\nKeep it small.",
		Criteria: []domain.Criterion{{Text: "has tests"}, {Text: "suite passes", Process: "web"}}}
	if len(ed.added) != 1 || fmt.Sprintf("%+v", ed.added[0]) != fmt.Sprintf("%+v", want) {
		t.Errorf("added = %+v\nwant %+v", ed.added, want)
	}
	if got := ed.called(); got != `assign T11 "dev/claude"; depend T11 T1; depend T11 T2` {
		t.Errorf("calls = %q", got)
	}
	if m.message != "created T11: Add login" {
		t.Errorf("message = %q", m.message)
	}
}

func TestFormErrorsKeepItOpen(t *testing.T) {
	m, ed := editorModel(t)
	press(m, char('n'))
	m.Update(keyTab)
	m.Update(keyTab)
	typeText(m, "run:web")
	save(t, m)
	if m.form == nil || !strings.Contains(m.form.err, "expected run:<process> <text>") {
		t.Fatalf("criteria error: %+v", m.form)
	}
	m.form.criteria.SetValue("")
	ed.addErr = errors.New("title is required")
	save(t, m)
	if m.form == nil || m.form.err != "title is required" || !strings.Contains(ansi.Strip(m.render()), "title is required") {
		t.Fatalf("service error not shown: %+v", m.form)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.form != nil || len(ed.added) != 0 {
		t.Error("esc should close without saving")
	}
}

func TestEditTaskForm(t *testing.T) {
	m, ed := editorModel(t)
	ed.list[0].Description = "Use OAuth."
	m.Update(m.loadTasks()()) // reload the edited list
	m.Update(press(m, char('e'))())
	if m.form == nil || !m.form.isEdit() {
		t.Fatal("e did not open an edit form")
	}
	view := ansi.Strip(m.render())
	for _, want := range []string{"Edit T1", "Add login", "1. has tests", "2. suite passes (run:web)", "T5, T6"} {
		if !strings.Contains(view, want) {
			t.Errorf("edit form missing %q:\n%s", want, view)
		}
	}
	// Project and workspace are fixed: tab from the title wraps past them.
	for range fieldCount {
		m.Update(keyTab)
		if m.form.focus == fieldProject || m.form.focus == fieldWorkspace {
			t.Fatal("focused a fixed field")
		}
	}
	m.form.focus = fieldTitle
	m.form.applyFocus()
	typeText(m, " v2")
	m.form.deps.SetValue("T6, T7")
	m.form.focus = fieldCriteria
	m.form.applyFocus()
	typeText(m, "reviewed")
	save(t, m)
	if m.form != nil {
		t.Fatalf("form error: %s", m.form.err)
	}
	if len(ed.edits) != 1 || ed.edits[0].Title == nil || *ed.edits[0].Title != "Add login v2" || ed.edits[0].Description != nil ||
		len(ed.edits[0].AddCriteria) != 1 || ed.edits[0].AddCriteria[0].Text != "reviewed" {
		t.Errorf("edits = %+v", ed.edits)
	}
	if got := ed.called(); got != "depend T1 T7; undepend T1 T5" {
		t.Errorf("calls = %q (assignee unchanged, so no assign)", got)
	}
}

func TestParseCriteriaAndDeps(t *testing.T) {
	got, err := parseCriteria("  a  \n\nrun:tests  b c \n")
	if err != nil || !slices.Equal(got, []domain.Criterion{{Text: "a"}, {Text: "b c", Process: "tests"}}) {
		t.Errorf("parseCriteria = %+v, %v", got, err)
	}
	if _, err := parseCriteria("run: x"); err == nil {
		t.Error("missing process accepted")
	}
	ids, err := parseDeps("T1, t2 3,T1")
	if err != nil || !slices.Equal(ids, []domain.TaskID{1, 2, 3}) {
		t.Errorf("parseDeps = %v, %v", ids, err)
	}
	if _, err := parseDeps("T1, nope"); err == nil {
		t.Error("bad id accepted")
	}
}

func TestFormFitsTerminal(t *testing.T) {
	m, _ := editorModel(t)
	press(m, char('n'))
	for _, size := range [][2]int{{120, 40}, {80, 24}, {60, 20}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(m.render(), "\n")
		if len(lines) > size[1] {
			t.Errorf("%dx%d: %d lines", size[0], size[1], len(lines))
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > size[0] {
				t.Errorf("%dx%d: line %d is %d wide", size[0], size[1], i, w)
			}
		}
	}
}

// The field in focus is explained: criteria are conditions for done.
func TestTaskFormHints(t *testing.T) {
	m, _ := editorModel(t)
	press(m, char('n'))
	m.form.focus = fieldCriteria
	view := ansi.Strip(m.render())
	for _, want := range []string{"conditions for done", "not questions for the agent", "run:test Tests pass"} {
		if !strings.Contains(strings.Join(strings.Fields(view), " "), want) {
			t.Errorf("criteria hint missing %q:\n%s", want, view)
		}
	}
	m.form.focus = fieldDescription
	if view := ansi.Strip(m.render()); !strings.Contains(view, "Say the goal") || strings.Contains(view, "conditions for done") {
		t.Errorf("description hint:\n%s", view)
	}
}
