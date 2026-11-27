package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/helloEmsah/devdock/internal/domain"
)

// A one-line prompt (p) sends a line to a running shell or agent without
// typing mode: the text is pasted and followed by Enter, as if typed. It is
// refused while an agent asks for permission, since text sent to a
// permission dialog could be read as an answer.

// openPrompt asks for a line for the selected process.
func (m *model) openPrompt() {
	_, def, st, started := m.selectedProcess()
	switch {
	case def.Name == "":
		return
	case def.Mode != domain.ModeInteractive || !started || st.State != domain.StateRunning:
		m.setMessage("p sends a line to a running shell or interactive agent", true)
		return
	case m.awaitsPermission(st.ID):
		m.setMessage(def.Name+" is asking for permission; answer it with enter (type) or a (attach)", true)
		return
	}
	m.prompting, m.promptID, m.promptName = true, st.ID, def.Name
	m.prompt.SetValue("")
	m.prompt.Prompt = def.Name + "> "
	m.prompt.Focus()
}

// awaitsPermission reports whether the agent session running as a process
// is waiting for a permission answer.
func (m *model) awaitsPermission(id domain.ProcessID) bool {
	for _, a := range m.allAgents {
		if a.ProcessID == id {
			return a.State == domain.AgentWaitingForInput
		}
	}
	return false
}

func (m *model) handlePromptMsg(msg tea.Msg) tea.Cmd {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc":
			m.closePrompt()
			return nil
		case "enter":
			text := m.prompt.Value()
			id, name := m.promptID, m.promptName
			m.closePrompt()
			if text == "" {
				return nil
			}
			return m.sendLine(id, name, text)
		}
	}
	var cmd tea.Cmd
	m.prompt, cmd = m.prompt.Update(msg)
	return cmd
}

func (m *model) closePrompt() {
	m.prompting, m.promptID, m.promptName = false, "", ""
	m.prompt.Blur()
}

// sendLine sends text and Enter. The agent's state is checked again: it
// may have asked for permission while the line was typed.
func (m *model) sendLine(id domain.ProcessID, name, text string) tea.Cmd {
	if m.awaitsPermission(id) {
		m.setMessage(name+" asked for permission meanwhile; nothing was sent", true)
		return nil
	}
	modes := m.inputModes()
	if m.cell().screenID != id {
		modes.BracketedPaste = false
	}
	if err := m.svc.WriteTerminal(id, append(encodePaste(text, modes), '\r')); err != nil {
		m.setMessage(err.Error(), true)
		return nil
	}
	m.cell().screenScroll = 0
	m.setMessage("sent to "+name, false)
	m.refreshScreen()
	return nil
}
