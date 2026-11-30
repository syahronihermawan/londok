package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
)

// p sends one line to a running agent, pasted and followed by Enter, and
// every key goes into the line, even DevDock's own.
func TestPromptSendsALine(t *testing.T) {
	proc := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	svc := &fakeService{
		statuses: []domain.ProcessStatus{proc},
		agents:   []domain.AgentStatus{{ID: domain.AgentID(proc.ID), ProcessID: proc.ID, Project: "lib", Workspace: "dev", Agent: "claude", State: domain.AgentIdle}},
		screens:  map[domain.ProcessID][]string{proc.ID: {"❯ "}},
		screen:   app.TerminalScreen{AltScreen: true, Input: app.TerminalInputModes{BracketedPaste: true}},
	}
	m := newTestModel(t, svc)
	press(m, keyDown, keyDown, char('3')) // lib/dev, claude
	press(m, char('p'))
	if !m.prompting || !strings.Contains(ansi.Strip(m.render()), "claude> ") {
		t.Fatalf("p did not open the prompt: %q", m.message)
	}
	typeText(m, "quit? m")
	if m.quit != quitNone || m.popup != nil {
		t.Fatal("a key in the prompt reached DevDock")
	}
	m.Update(tea.PasteMsg{Content: " now"})
	press(m, keyEnter)
	if want := `lib/dev/claude#1 "\x1b[200~quit? m now\x1b[201~\r"`; svc.writes() != want {
		t.Errorf("written = %s\nwant      %s", svc.writes(), want)
	}
	if m.prompting || m.message != "sent to claude" {
		t.Errorf("prompting=%v message=%q", m.prompting, m.message)
	}

	// esc cancels; an empty line sends nothing.
	press(m, char('p'), char('x'), tea.KeyPressMsg{Code: tea.KeyEscape})
	press(m, char('p'), keyEnter)
	if m.prompting || strings.Count(svc.writes(), ";") != 0 {
		t.Errorf("prompting=%v written=%s", m.prompting, svc.writes())
	}
}

// Nothing is sent to an agent that asks for permission: the text could
// answer the dialog.
func TestPromptRefusedWhileAskingPermission(t *testing.T) {
	proc := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	agent := domain.AgentStatus{ID: domain.AgentID(proc.ID), ProcessID: proc.ID, Project: "lib", Workspace: "dev", Agent: "claude", State: domain.AgentWaitingForInput}
	svc := &fakeService{statuses: []domain.ProcessStatus{proc}, agents: []domain.AgentStatus{agent}}
	m := newTestModel(t, svc)
	press(m, keyDown, keyDown, char('3'))
	press(m, char('p'))
	if m.prompting || !m.messageIsErr || !strings.Contains(m.message, "asking for permission") {
		t.Errorf("prompting=%v message=%q", m.prompting, m.message)
	}

	// The agent asks while the line is typed.
	svc.agents[0].State = domain.AgentIdle
	m.refreshAgents()
	press(m, char('p'))
	typeText(m, "go")
	svc.agents[0].State = domain.AgentWaitingForInput
	m.refreshAgents()
	press(m, keyEnter)
	if svc.writes() != "" || !strings.Contains(m.message, "nothing was sent") {
		t.Errorf("written=%s message=%q", svc.writes(), m.message)
	}
}

// p needs a running interactive process.
func TestPromptNeedsARunningInteractiveProcess(t *testing.T) {
	svc := &fakeService{statuses: []domain.ProcessStatus{running("app", "dev", "web", 1, domain.ModeManaged)}}
	m := newTestModel(t, svc)
	press(m, keyTab, char('p'))
	if m.prompting || !m.messageIsErr {
		t.Errorf("prompt on a managed process: prompting=%v message=%q", m.prompting, m.message)
	}
	press(m, keyDown, char('p')) // shell, not started
	if m.prompting {
		t.Error("prompt on a process that is not running")
	}
}

// Keys DevDock uses everywhere (q, ?, m) can be typed into the filter.
func TestFilterTakesGlobalKeys(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	press(m, char('/'))
	typeText(m, "make?q")
	if m.quit != quitNone || m.popup != nil || m.search.Value() != "make?q" {
		t.Errorf("quit=%d popup=%v filter=%q", m.quit, m.popup != nil, m.search.Value())
	}
}

// Ctrl+J starts a new line; the message is pasted whole and sent once.
func TestComposerMultiLine(t *testing.T) {
	proc := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	svc := &fakeService{
		statuses: []domain.ProcessStatus{proc},
		agents:   []domain.AgentStatus{{ID: domain.AgentID(proc.ID), ProcessID: proc.ID, Project: "lib", Workspace: "dev", Agent: "claude", State: domain.AgentIdle}},
		screens:  map[domain.ProcessID][]string{proc.ID: {"❯ "}},
		screen:   app.TerminalScreen{AltScreen: true, Input: app.TerminalInputModes{BracketedPaste: true}},
	}
	m := newTestModel(t, svc)
	press(m, keyDown, keyDown, char('3'))
	press(m, char('p'))
	typeText(m, "first")
	press(m, tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl})
	typeText(m, "second")
	view := ansi.Strip(m.render())
	for _, want := range []string{"claude> ", "first", "second", "composing a message for claude (2 lines)", "ctrl+j new line", "ctrl+e editor"} {
		if !strings.Contains(view, want) {
			t.Errorf("composer missing %q:\n%s", want, view)
		}
	}
	press(m, keyEnter)
	if want := `lib/dev/claude#1 "\x1b[200~first\rsecond\x1b[201~\r"`; svc.writes() != want {
		t.Errorf("written = %s\nwant      %s", svc.writes(), want)
	}
}

// The editor's text comes back into the composer, to be sent with enter.
func TestComposerEditor(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "nvim -u NONE")
	if got := editorCommand(); strings.Join(got, " ") != "nvim -u NONE" {
		t.Errorf("editor = %q", got)
	}
	t.Setenv("EDITOR", "")
	if got := editorCommand(); strings.Join(got, " ") != "vi" {
		t.Errorf("default editor = %q", got)
	}

	proc := running("lib", "dev", "claude", 1, domain.ModeInteractive)
	svc := &fakeService{statuses: []domain.ProcessStatus{proc},
		agents: []domain.AgentStatus{{ID: domain.AgentID(proc.ID), ProcessID: proc.ID, Project: "lib", Workspace: "dev", Agent: "claude", State: domain.AgentIdle}}}
	m := newTestModel(t, svc)
	press(m, keyDown, keyDown, char('3'))
	press(m, char('p'))
	typeText(m, "draft")
	if cmd := press(m, tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl}); cmd == nil {
		t.Fatal("ctrl+e did not open the editor")
	}
	path := filepath.Join(t.TempDir(), "message.md")
	os.WriteFile(path, []byte("long\nmessage\n"), 0o600)
	m.Update(editorDoneMsg{path: path})
	if !m.prompting || m.prompt.Value() != "long\nmessage" {
		t.Errorf("composer after the editor: prompting=%v %q", m.prompting, m.prompt.Value())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("the message file was left behind")
	}
}
