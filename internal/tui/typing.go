package tui

import (
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/terminal"
)

// Typing mode sends keys and pastes to the interactive process shown in the
// main pane, without handing it the whole terminal as attach does. Every key
// goes to the program except Ctrl-], which leaves: pressed twice quickly it
// is sent instead, and another key soon after leaves and acts as usual, so
// Ctrl-] then 3 goes to the Agents pane.

// typedRefresh is how soon after a key the screen is read again, so typing
// shows without waiting for the next screen tick.
const typedRefresh = 20 * time.Millisecond

type (
	// typeArmedMsg ends a single Ctrl-] press that no second press followed.
	typeArmedMsg   struct{ seq int }
	typeRefreshMsg struct{}
)

// startTyping types into the selected process, if it is a running
// interactive one.
func (m *model) startTyping() bool {
	_, def, st, started := m.selectedProcess()
	if !started || def.Mode != domain.ModeInteractive || st.State != domain.StateRunning || st.Attached || m.attachedNow {
		return false
	}
	// The screen is shown while typing, whatever the output showed.
	m.cell().logScroll, m.cell().out.filter, m.cell().showInfo = 0, "", false
	m.typing, m.typeArmed = st.ID, false
	m.refreshScreen()
	return true
}

func (m *model) stopTyping() {
	m.typing, m.typeArmed = "", false
}

// typingName names the process typed into, for the status line.
func (m *model) typingName() string {
	if st, ok := m.procByID[m.typing]; ok {
		return st.Process
	}
	return string(m.typing)
}

func (m *model) typeKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+]" {
		if m.typeArmed {
			m.typeArmed = false
			return m, m.sendInput([]byte{terminal.DetachByte})
		}
		m.typeArmed = true
		m.armSeq++
		seq := m.armSeq
		return m, tea.Tick(terminal.DoubleTapWindow, func(time.Time) tea.Msg { return typeArmedMsg{seq} })
	}
	if m.typeArmed {
		m.stopTyping()
		return m.handleKey(msg)
	}
	b := encodeKey(tea.Key(msg), m.inputModes())
	if b == nil {
		return m, nil
	}
	return m, m.sendInput(b)
}

func (m *model) typePaste(text string) tea.Cmd {
	if m.typeArmed {
		m.stopTyping()
		return nil
	}
	return m.sendInput(encodePaste(text, m.inputModes()))
}

func (m *model) inputModes() app.TerminalInputModes {
	if m.cell().screen == nil {
		return app.TerminalInputModes{}
	}
	return m.cell().screen.Input
}

// sendInput writes to the process typed into. Writes are small and fail
// quickly when the program does not read, so they run in Update, which
// keeps keys in order.
func (m *model) sendInput(p []byte) tea.Cmd {
	m.cell().screenScroll = 0 // as in a terminal, typing shows the bottom again
	if err := m.svc.WriteTerminal(m.typing, p); err != nil {
		m.stopTyping()
		m.setMessage(err.Error(), true)
		return nil
	}
	return tea.Tick(typedRefresh, func(time.Time) tea.Msg { return typeRefreshMsg{} })
}
