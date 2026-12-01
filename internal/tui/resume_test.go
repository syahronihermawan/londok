package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// r lists the selected agent's conversations; enter resumes one, f a copy.
func TestResumePicker(t *testing.T) {
	svc := &fakeService{}
	m := newTestModel(t, svc)
	now := time.Now()
	pm := &fakeProjects{list: testProjects, conversations: []app.Conversation{
		{ID: "conv-new", Title: "Londok", UpdatedAt: now, Size: 6 << 20},
		{ID: "conv-old", Title: "", UpdatedAt: now.Add(-time.Hour), Size: 300 << 10},
	}}
	m.projectMgr = pm
	press(m, keyDown, keyDown, char('3')) // lib/dev, the Agents pane: claude
	if !strings.Contains(ansi.Strip(m.render()), "r resume") {
		t.Errorf("the Agents pane's keys do not name r")
	}

	run(t, m, press(m, char('r')))
	view := ansi.Strip(m.render())
	for _, want := range []string{"Resume a conversation of claude (2)", "› ", "Londok", "conv-old", "6 MiB", "enter resume · f resume a copy"} {
		if !strings.Contains(view, want) {
			t.Errorf("picker missing %q:\n%s", want, view)
		}
	}
	if got := strings.Join(pm.calls, ";"); got != "conversations lib/dev/claude" {
		t.Errorf("project calls = %q", got)
	}
	press(m, char('j'))
	run(t, m, press(m, char('f')))
	if m.resume != nil || svc.called() != "start-agent lib/dev/claude 80x36 resume=conv-old fork" {
		t.Errorf("picker %v, calls %q", m.resume != nil, svc.called())
	}
	if !strings.Contains(m.message, "resumed a copy of conv in claude") {
		t.Errorf("message = %q", m.message)
	}

	run(t, m, press(m, char('r')))
	run(t, m, press(m, keyEnter))
	if !strings.HasSuffix(svc.called(), "; start-agent lib/dev/claude 80x36 resume=conv-new") || !strings.Contains(m.message, `resumed "Londok" in claude`) {
		t.Errorf("calls %q, message %q", svc.called(), m.message)
	}
	run(t, m, press(m, char('r')))
	press(m, keyFor("esc"))
	if m.resume != nil {
		t.Error("esc should close the picker")
	}

	// Nothing to resume.
	pm.conversations = nil
	run(t, m, press(m, char('r')))
	if m.resume != nil || !strings.Contains(m.message, "no earlier conversations of claude") {
		t.Errorf("empty: picker %v, message %q", m.resume != nil, m.message)
	}

	// A running agent is stopped first.
	proc := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	m.Update(eventMsg{Type: domain.EventState, ID: proc.ID, Status: proc})
	if cmd := press(m, char('r')); cmd != nil || !strings.Contains(m.message, "claude is running: stop it (d)") {
		t.Errorf("running: message %q", m.message)
	}
}
