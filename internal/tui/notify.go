package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/syahronihermawan/londok/internal/domain"
)

// Notifier shows a desktop notification.
type Notifier interface {
	Notify(ctx context.Context, title, body string) error
}

// notifyTimeout bounds a desktop notification command.
const notifyTimeout = 5 * time.Second

type notifyFailedMsg struct{ err error }

// noticeAgent alerts when an agent starts waiting for input, and when a
// headless session ends.
func (m *model) noticeAgent(prev, cur domain.AgentStatus, known bool) tea.Cmd {
	if known && prev.State == cur.State {
		return nil
	}
	where := cur.Project + "/" + cur.Workspace
	switch {
	case cur.State == domain.AgentWaitingForInput:
		body := where
		if cur.Detail != "" {
			body += ": " + cur.Detail
		}
		return m.alert(cur.Agent+" is waiting for input", body)
	case cur.Mode == domain.ModeHeadless && cur.State.Terminal() && known:
		body := where
		if cur.TaskID != 0 {
			body += " · " + cur.TaskID.String()
		}
		return m.alert(fmt.Sprintf("%s %s", cur.Agent, cur.State), body+": review the work")
	}
	return nil
}

// noticeProcess alerts when a process fails without being asked to stop.
// One that restarts automatically only rings the bell; giving up on it is
// noticed by refreshRuntime.
func (m *model) noticeProcess(prev domain.ProcessStatus, known bool, cur domain.ProcessStatus) tea.Cmd {
	if !known || prev.State.Terminal() || cur.State != domain.StateFailed || cur.StopRequested {
		return nil
	}
	if def, ok := m.processDef(cur.Project, cur.Workspace, cur.Process); ok && def.Restart != domain.RestartNever {
		return m.bell()
	}
	return m.alert(cur.Process+" crashed", cur.Project+"/"+cur.Workspace+": "+shortExit(cur))
}

// refreshRuntime reads readiness and restarts, and alerts when Londok
// gives up restarting a process.
func (m *model) refreshRuntime() tea.Cmd {
	cur := m.svc.Runtime()
	var cmds []tea.Cmd
	for key, rt := range cur {
		if rt.GaveUp && !m.runtime[key].GaveUp {
			cmds = append(cmds, m.alert(key[strings.LastIndexByte(key, '/')+1:]+" keeps failing", key+": "+rt.Reason))
		}
	}
	m.runtime = cur
	return tea.Batch(cmds...)
}

func (m *model) bell() tea.Cmd {
	if m.notify == "bell" || m.notify == "both" {
		return tea.Raw("\a")
	}
	return nil
}

func (m *model) processDef(project, workspace, process string) (domain.ProcessDefinition, bool) {
	for _, p := range m.projects {
		if p.Name != project {
			continue
		}
		if ws, ok := p.Workspace(workspace); ok {
			return processDef(ws, process)
		}
	}
	return domain.ProcessDefinition{}, false
}

// alert rings the terminal bell and, when the terminal is not in front,
// shows a desktop notification, as the configuration asks.
func (m *model) alert(title, body string) tea.Cmd {
	var cmds []tea.Cmd
	if m.notify == "bell" || m.notify == "both" {
		cmds = append(cmds, tea.Raw("\a"))
	}
	if (m.notify == "desktop" || m.notify == "both") && m.notifier != nil && !m.notifyBroken && (!m.focused || m.attachedNow) {
		ctx, n := m.ctx, m.notifier
		cmds = append(cmds, func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
			defer cancel()
			if err := n.Notify(ctx, "Londok: "+title, body); err != nil {
				return notifyFailedMsg{err: err}
			}
			return nil
		})
	}
	return tea.Batch(cmds...)
}
