package tui

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
)

// The prompt composer (p) sends a message to a running shell or agent
// without typing mode: the text is pasted and followed by Enter, as if
// typed. Ctrl+J starts a new line and Ctrl+E edits the message in $VISUAL or
// $EDITOR. It is refused while an agent asks for permission, since text sent
// to a permission dialog could be read as an answer.
//
// The composer is drawn over the bottom of the screen rather than taking
// room from the panes, so a program shown there is not resized while a
// message grows.

// composerMaxLines bounds the composer's height; longer messages scroll.
const composerMaxLines = 8

const composerHints = "enter send · ctrl+j new line · ctrl+e editor · esc cancel"

// editorDoneMsg reports that the editor opened for the composer exited.
type editorDoneMsg struct {
	path string
	err  error
}

// openPrompt opens the composer for the selected process.
func (m *model) openPrompt() {
	_, def, st, started := m.selectedProcess()
	switch {
	case def.Name == "":
		return
	case def.Mode != domain.ModeInteractive || !started || st.State != domain.StateRunning:
		m.setMessage("p sends a message to a running shell or interactive agent", true)
		return
	case m.awaitsPermission(st.ID):
		m.setMessage(def.Name+" is asking for permission; answer it with enter (type) or a (attach)", true)
		return
	}
	m.prompting, m.promptID, m.promptName = true, st.ID, def.Name
	m.prompt.Reset()
	m.prompt.Placeholder = "Message for " + def.Name
	m.prompt.Focus()
	m.sizeComposer()
}

// sizeComposer fits the composer to the screen and to its text.
func (m *model) sizeComposer() {
	m.prompt.SetWidth(max(m.width-4, 20))
	m.prompt.SetHeight(clamp(m.prompt.LineCount(), 1, composerMaxLines))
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
			if strings.TrimSpace(text) == "" {
				return nil
			}
			return m.sendLine(id, name, text)
		case "ctrl+j", "shift+enter":
			m.prompt.InsertRune('\n')
			m.sizeComposer()
			return nil
		case "ctrl+e":
			return m.openPromptEditor()
		}
	}
	var cmd tea.Cmd
	m.prompt, cmd = m.prompt.Update(msg)
	m.sizeComposer()
	return cmd
}

// openPromptEditor hands the terminal to the user's editor with the message
// so far; the composer gets the edited text back, to send with enter.
func (m *model) openPromptEditor() tea.Cmd {
	f, err := os.CreateTemp("", "devdock-message-*.md")
	if err != nil {
		m.setMessage("editor: "+err.Error(), true)
		return nil
	}
	_, werr := f.WriteString(m.prompt.Value())
	if err := f.Close(); werr != nil || err != nil {
		os.Remove(f.Name())
		m.setMessage("editor: cannot write the message", true)
		return nil
	}
	argv := editorCommand()
	path := f.Name()
	cmd := exec.Command(argv[0], append(argv[1:], path)...)
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return editorDoneMsg{path: path, err: err} })
}

// editorCommand is $VISUAL, else $EDITOR, else vi, split into words. It is
// run directly, not through a shell.
func editorCommand() []string {
	for _, v := range []string{"VISUAL", "EDITOR"} {
		if words := strings.Fields(os.Getenv(v)); len(words) > 0 {
			return words
		}
	}
	return []string{"vi"}
}

// editorDone puts the edited message back into the composer.
func (m *model) editorDone(msg editorDoneMsg) {
	data, err := os.ReadFile(msg.path)
	os.Remove(msg.path)
	switch {
	case msg.err != nil:
		m.setMessage("editor: "+msg.err.Error(), true)
	case err != nil:
		m.setMessage("editor: "+err.Error(), true)
	case m.prompting:
		m.prompt.SetValue(strings.TrimRight(string(data), "\n"))
		m.sizeComposer()
	}
}

func (m *model) closePrompt() {
	m.prompting, m.promptID, m.promptName = false, "", ""
	m.prompt.Blur()
}

// renderComposer draws the composer over the bottom of base, above the
// status lines.
func (m *model) renderComposer(base string, w, h int) string {
	title := lipgloss.NewStyle().Foreground(colorAccent).Bold(true).Render(" " + m.promptName + "> ")
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colorAccent).Width(w).
		Render(title + "\n" + m.prompt.View())
	y := max(h-2-lipgloss.Height(box), 1)
	return overlayAt(base, box, 0, y, w, h)
}

// composerFooter replaces the status lines while composing.
func (m *model) composerFooter(w int) string {
	lines := m.prompt.LineCount()
	status := "composing a message for " + m.promptName
	if lines > 1 {
		status += fmt.Sprintf(" (%d lines)", lines)
	}
	return statusLine(status, lipgloss.NewStyle().Foreground(colorAccent), w) + "\n" + faint.Render(ansi.Truncate(composerHints, w, "…"))
}

// sendLine sends text and Enter. The agent's state is checked again: it
// may have asked for permission while the message was written.
func (m *model) sendLine(id domain.ProcessID, name, text string) tea.Cmd {
	if m.awaitsPermission(id) {
		m.setMessage(name+" asked for permission meanwhile; nothing was sent", true)
		return nil
	}
	if len(text) > app.MaxPrompt {
		m.setMessage(fmt.Sprintf("the message is too long (at most %d bytes)", app.MaxPrompt), true)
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
