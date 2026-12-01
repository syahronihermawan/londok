package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/terminal"
)

// The key tables below are the single source for the help popup and the
// footers, so neither can drift from the other.

// binding is a key, or keys, and what it does.
type binding struct {
	// keys are Bubble Tea key names; the help test presses each of them.
	keys  []string
	label string // how the keys are shown
	desc  string
}

type helpSection struct {
	title    string
	bindings []binding
}

func bind(label, desc string, keys ...string) binding {
	return binding{keys: keys, label: label, desc: desc}
}

var generalHelp = helpSection{"General", []binding{
	{label: "mouse", desc: "click to select (twice to open), scroll to move; hold Shift to select text"},
	bind("?", "show or hide this help", "?"),
	bind("m", "show the last message in full", "m"),
	bind("q ctrl+c", "quit", "q", "ctrl+c"),
}}

var workspaceHelp = []helpSection{
	{"Navigation", []binding{
		bind("↑/↓ j/k", "move", "up", "down", "j", "k"),
		bind("tab shift+tab", "next or previous pane", "tab", "shift+tab"),
		bind("1-4", "go to a pane: projects, processes, agents, tasks", "1", "2", "3", "4"),
		bind("←/→ h/l", "fold or unfold a project; elsewhere, previous or next pane", "left", "right", "h", "l"),
		bind("enter", "on a task: open it in the Tasks view", "enter"),
	}},
	{"Workspace", []binding{
		bind("s", "start workspace (its auto_start processes)", "s"),
		bind("x", "stop workspace", "x"),
	}},
	{"Process", []binding{
		bind("enter", "start; if interactive and running, type into it in the main pane", "enter"),
		bind("a", "attach, with the whole terminal", "a"),
		bind("p", "send a message to a running shell or agent: ctrl+j new line, ctrl+e $EDITOR (not while it asks for permission)", "p"),
		bind("d", "stop process", "d"),
	}},
	{"Output", []binding{
		bind("pgup/pgdn", "scroll the output; a shell's screen scrolls back through its scrollback", "pgup", "pgdown"),
		bind("home", "oldest output, or the top of the scrollback", "home"),
		bind("end G", "follow new output", "end", "G"),
		bind("/", "filter lines", "/"),
		bind("w", "wrap long lines", "w"),
		bind("i", "details, with CPU and memory (Linux)", "i"),
		bind("z", "zoom the focused cell to the whole screen, without header or border", "z"),
		bind("esc", "clear the filter and zoom", "esc"),
	}},
	{"Configuration", []binding{
		bind("n", "add a project, workspace, process, or agent", "n"),
		bind("e", "edit the selected process or agent", "e"),
		bind("r", "resume an earlier conversation of the selected agent, or a copy of it (f)", "r"),
		bind("D", "remove a process, agent, workspace, or project (no files are touched)", "D"),
	}},
	{"Workbench", []binding{
		bind("L", "next layout: single, side by side, stacked, main + 2, grid", "L"),
		bind("=", "next ratio of the main split: 50/50, 60/40, 70/30", "="),
		bind("] [", "focus the next or previous cell; it shows what you select", "]", "["),
		bind("b", "hide or show the left panes", "b"),
	}},
	{"Views", []binding{
		bind("t", "tasks", "t"),
		bind("o", "multi-agent run", "o"),
	}},
	{"While typing or attached", []binding{
		{label: terminal.DetachKeyName, desc: "leave or detach; press twice to send it to the program"},
		{label: terminal.DetachKeyName + " key", desc: "while typing: leave, then use the key (" + terminal.DetachKeyName + " 3: the Agents pane)"},
	}},
	generalHelp,
}

var taskHelp = []helpSection{
	{"Navigation", []binding{
		bind("↑/↓ j/k", "move", "up", "down", "j", "k"),
		bind("a", "show or hide closed tasks", "a"),
		bind("r", "refresh the worktree summary", "r"),
	}},
	{"Task", []binding{
		bind("n", "new task", "n"),
		bind("e", "edit task", "e"),
		bind("s", "mark in progress", "s"),
		bind("b", "mark blocked", "b"),
		bind("f", "mark failed", "f"),
		bind("d", "complete (done)", "d"),
		bind("c", "cancel", "c"),
		bind("D", "delete a task created by mistake", "D"),
	}},
	{"Criteria", []binding{
		bind("1-9", "check or uncheck a criterion", "1"),
		bind("v", "verify: run the process criteria", "v"),
	}},
	{"Work", []binding{
		bind("w", "work on the task with its agent", "w"),
		bind("enter", "show the diff of the task's worktree", "enter"),
		bind("g", "create the task's worktree", "g"),
		bind("x", "remove the task's worktree", "x"),
	}},
	{"Views", []binding{
		bind("t esc", "workspaces", "t", "esc"),
		bind("o", "multi-agent run", "o"),
	}},
	generalHelp,
}

var runHelp = []helpSection{
	{"Navigation", []binding{
		bind("↑/↓ j/k", "move", "up", "down", "j", "k"),
	}},
	{"Run", []binding{
		bind("R", "start or pause the run", "R"),
		bind("enter a", "attach to the task's agent", "enter", "a"),
		bind("i", "attach to the agent waiting longest (inbox)", "i"),
	}},
	{"Views", []binding{
		bind("t", "tasks", "t"),
		bind("o esc", "workspaces", "o", "esc"),
	}},
	generalHelp,
}

// Footer hints: the most used keys of each view.
var taskHints = "n new · e edit · d done · w work · v verify · t workspaces · ? help · q quit"

func runHints(active bool) string {
	if active {
		return "R pause run · enter attach · i inbox · t tasks · ? help · q quit"
	}
	return "R start run · enter attach · i inbox · t tasks · ? help · q quit"
}

func (m *model) helpFor() (string, []helpSection) {
	switch m.view {
	case viewTasks:
		return "Tasks", taskHelp
	case viewRun:
		return "Multi-agent run", runHelp
	}
	return "Workspaces", workspaceHelp
}

// popup is a scrollable box shown over the current view.
type popup struct {
	title  string
	lines  []string
	scroll int
	// wide popups use the screen's width, for content such as diffs.
	wide bool
}

func (m *model) openHelp() {
	view, sections := m.helpFor()
	labelW := 0
	for _, s := range sections {
		for _, b := range s.bindings {
			labelW = max(labelW, lipgloss.Width(b.label))
		}
	}
	var lines []string
	for i, s := range sections {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, bold.Render(s.title))
		for _, b := range s.bindings {
			pad := strings.Repeat(" ", labelW-lipgloss.Width(b.label))
			lines = append(lines, "  "+lipgloss.NewStyle().Foreground(colorCyan).Render(b.label)+pad+"  "+b.desc)
		}
	}
	m.popup = &popup{title: "Keys: " + view, lines: lines}
}

func (m *model) openMessage() {
	if m.message == "" {
		m.setMessage("no message to show", false)
		return
	}
	title := "Message"
	if m.messageIsErr {
		title = "Error"
	}
	w := m.popupWidth() - 4
	var lines []string
	for _, l := range strings.Split(m.message, "\n") {
		lines = append(lines, strings.Split(ansi.Wordwrap(l, w, " /,"), "\n")...)
	}
	m.popup = &popup{title: title, lines: lines}
}

func (m *model) popupWidth() int {
	w := m.width
	if w == 0 {
		w = 100
	}
	if m.popup != nil && m.popup.wide {
		return max(w-4, 20)
	}
	return clamp(w-4, 20, 80)
}

// popupHeight is how many lines of the popup fit on the screen.
func (m *model) popupHeight() int {
	h := m.height
	if h == 0 {
		h = 30
	}
	return max(h-6, 3) // border, title, blank line, hint
}

func (m *model) handlePopupKey(key string) tea.Cmd {
	p := m.popup
	page := m.popupHeight()
	last := max(len(p.lines)-page, 0)
	switch key {
	case "esc", "q", "?", "m", "enter":
		m.popup = nil
	case "up", "k":
		p.scroll--
	case "down", "j":
		p.scroll++
	case "pgup":
		p.scroll -= page
	case "pgdown", "space":
		p.scroll += page
	case "home", "g":
		p.scroll = 0
	case "end", "G":
		p.scroll = last
	}
	if m.popup != nil {
		p.scroll = clamp(p.scroll, 0, last)
	}
	return nil
}

func (m *model) renderPopup() string {
	p := m.popup
	w := m.popupWidth()
	page := m.popupHeight()
	lines := p.lines
	more := len(lines) > page
	if more {
		lines = lines[p.scroll:min(p.scroll+page, len(lines))]
	}
	lines = slices.Clone(lines)
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, w-4, "…")
	}
	hint := "esc close"
	if more {
		hint = "j/k scroll · " + hint
	}
	body := bold.Render(p.title) + "\n\n" + strings.Join(lines, "\n") + "\n\n" + faint.Render(hint)
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorCyan).
		Padding(0, 1).
		Width(w).
		Render(body)
}

// overlay draws top centered over base, a w×h screen.
func overlay(base, top string, w, h int) string {
	x := max((w-lipgloss.Width(top))/2, 0)
	y := max((h-lipgloss.Height(top))/2, 0)
	c := lipgloss.NewCanvas(w, h)
	c.Compose(lipgloss.NewCompositor(
		lipgloss.NewLayer(base),
		lipgloss.NewLayer(top).X(x).Y(y).Z(1),
	))
	return c.Render()
}

// overlayAt draws top over base, a w×h screen, with its corner at x, y.
func overlayAt(base, top string, x, y, w, h int) string {
	c := lipgloss.NewCanvas(w, h)
	c.Compose(lipgloss.NewCompositor(
		lipgloss.NewLayer(base),
		lipgloss.NewLayer(top).X(x).Y(y).Z(1),
	))
	return c.Render()
}

// statusLine renders a message's first line, noting when there is more.
func statusLine(msg string, style lipgloss.Style, w int) string {
	first, rest, multi := strings.Cut(msg, "\n")
	more := multi && strings.TrimSpace(rest) != ""
	hint := faint.Render("  (m: more)")
	if more || lipgloss.Width(first) > w {
		return style.Render(ansi.Truncate(first, max(w-lipgloss.Width(hint), 10), "…")) + hint
	}
	return style.Render(first)
}
