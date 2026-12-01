package tui

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// ProjectManager changes projects, workspaces, and processes in the
// configuration while the TUI runs; the services use the changes at once.
type ProjectManager interface {
	Add(ctx context.Context, p app.NewProject) (app.NewProject, []string, error)
	Remove(ctx context.Context, name string) (int, error)
	Projects() []domain.Project
	AddWorkspace(ctx context.Context, project string, w app.NewWorkspace) error
	RemoveWorkspace(ctx context.Context, project, workspace string) error
	SaveProcess(ctx context.Context, project, workspace, original string, p app.ProcessSpec) (bool, error)
	RemoveProcess(ctx context.Context, project, workspace, process string) error
	Process(project, workspace, process string) (app.ProcessSpec, bool, error)
	Suggestions(project, workspace string) []app.ProcessSuggestion
	SaveAgent(ctx context.Context, project, workspace, original string, a app.AgentSpec) (bool, error)
	RemoveAgent(ctx context.Context, project, workspace, agent string) error
	Agent(project, workspace, agent string) (app.AgentSpec, bool, error)
	AgentRisks(a app.AgentSpec) []domain.AgentRisk
	AgentProviders() []string
	AgentProviderInfo(provider string) app.ProviderInfo
	// Conversations lists an agent's earlier conversations (ADR-030).
	Conversations(ctx context.Context, project, workspace, agent string) ([]app.Conversation, error)
	// InstalledTools lists the tools a new workspace offers.
	InstalledTools() []string
}

// configChangedMsg reports a change to the configuration, and what to
// select afterwards.
type configChangedMsg struct {
	text               string
	err                error
	project, workspace string
	process            string
	restart            domain.ProcessID // a running process that now differs from its definition
}

// configForm is a form that changes the configuration.
type configForm interface {
	update(m *model, msg tea.Msg) tea.Cmd
	render(m *model, w, h int) string
	failed(err string)
}

// buildRows lists each workspace, and projects without workspaces as a row
// of their own so they can be seen and removed.
func buildRows(projects []domain.Project, collapsed map[string]bool) []wsRow {
	var rows []wsRow
	for _, p := range projects {
		if collapsed[p.Name] && len(p.Workspaces) > 0 {
			rows = append(rows, wsRow{project: p, collapsed: true})
			continue
		}
		if len(p.Workspaces) == 0 {
			rows = append(rows, wsRow{project: p})
		}
		for _, w := range p.Workspaces {
			rows = append(rows, wsRow{project: p, workspace: w})
		}
	}
	return rows
}

// setProjects shows a new list of projects. It selects the given project,
// workspace, and process if set, and otherwise keeps the selection.
func (m *model) setProjects(projects []domain.Project, project, workspace, process string) {
	cur, hadRow := m.selectedRow()
	_, curEntry, _, _ := m.selectedProcess()
	if project == "" && hadRow {
		project, workspace, process = cur.project.Name, cur.workspace.Name, curEntry.Name
	}
	m.projects = projects
	m.rows = buildRows(projects, m.collapsed)
	m.wsCursor = clamp(m.wsCursor, 0, len(m.rows)-1)
	m.procCursor, m.agentCursor = 0, 0
	for i, r := range m.rows {
		if r.project.Name == project && (workspace == "" || r.workspace.Name == workspace) {
			m.wsCursor = i
			if j := slices.IndexFunc(r.processEntries(), func(e entry) bool { return e.Name == process }); j >= 0 {
				m.procCursor = j
			} else if j := slices.IndexFunc(r.agentEntries(), func(e entry) bool { return e.Name == process }); j >= 0 {
				m.agentCursor = j
			}
			break
		}
	}
	m.loadLogs()
}

func (m *model) applyConfigChange(msg configChangedMsg) tea.Cmd {
	if msg.err != nil {
		m.setMessage(msg.err.Error(), true)
		return nil
	}
	if msg.restart != "" {
		m.stale[msg.restart] = true
	}
	m.setProjects(m.projectMgr.Projects(), msg.project, msg.workspace, msg.process)
	m.setMessage(msg.text, false)
	return m.loadTasks()
}

// menu is a short list of actions, each chosen with a key.
type menu struct {
	title string
	items []menuItem
}

type menuItem struct {
	key, label string
	run        func() tea.Cmd
}

func (m *model) handleMenuKey(key string) tea.Cmd {
	menu := m.menu
	if key == "esc" || key == "q" {
		m.menu = nil
		return nil
	}
	for _, it := range menu.items {
		if it.key == key {
			m.menu = nil
			return it.run()
		}
	}
	return nil
}

func (m *model) renderMenu() string {
	var lines []string
	for _, it := range m.menu.items {
		lines = append(lines, lipgloss.NewStyle().Foreground(colorCyan).Render(it.key)+"  "+it.label)
	}
	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorCyan).
		Padding(0, 1).
		Render(bold.Render(m.menu.title) + "\n\n" + strings.Join(lines, "\n") + "\n\n" + faint.Render("esc close"))
}

// openMenu shows a menu, or runs its only item directly.
func (m *model) openMenu(title string, items []menuItem) tea.Cmd {
	if len(items) == 1 {
		return items[0].run()
	}
	m.menu = &menu{title: title, items: items}
	return nil
}

// addMenu offers to add a project, or a workspace or process where the
// selection is.
func (m *model) addMenu() tea.Cmd {
	if m.projectMgr == nil {
		m.setMessage("adding projects is not available", true)
		return nil
	}
	items := []menuItem{{"p", "project", func() tea.Cmd {
		m.cform = newProjectForm(m.workDir, m.width)
		return nil
	}}}
	if row, ok := m.selectedRow(); ok {
		project := row.project.Name
		items = append(items, menuItem{"w", "workspace in " + project, func() tea.Cmd {
			m.cform = newWorkspaceForm(project, m.shell, m.projectMgr.InstalledTools(), m.width)
			return nil
		}})
		if row.workspace.Name != "" {
			ws := row.workspace.Name
			items = append(items, menuItem{"r", "process in " + project + "/" + ws, func() tea.Cmd {
				return m.openProcessForm(project, ws, "")
			}}, menuItem{"a", "agent in " + project + "/" + ws, func() tea.Cmd {
				return m.openAgentForm(project, ws, "")
			}})
		}
	}
	return m.openMenu("Add", items)
}

// removeMenu offers to remove the selected process, workspace, or project.
func (m *model) removeMenu() tea.Cmd {
	row, ok := m.selectedRow()
	if !ok {
		return nil
	}
	if m.projectMgr == nil {
		m.setMessage("removing projects is not available", true)
		return nil
	}
	p, ws := row.project, row.workspace.Name
	var items []menuItem
	if _, e, _, _ := m.selectedProcess(); e.Name != "" && m.focus == paneProcesses && !e.Agent {
		items = append(items, menuItem{"r", "process " + e.Name, func() tea.Cmd { m.confirmRemoveProcess(p.Name, ws, e.Name); return nil }})
	}
	if _, e, _, _ := m.selectedProcess(); e.Name != "" && m.focus == paneAgents && e.Agent {
		items = append(items, menuItem{"a", "agent " + e.Name, func() tea.Cmd { m.confirmRemoveAgent(p.Name, ws, e.Name); return nil }})
	}
	if ws != "" {
		items = append(items, menuItem{"w", "workspace " + p.Name + "/" + ws, func() tea.Cmd { m.confirmRemoveWorkspace(p.Name, ws); return nil }})
	}
	items = append(items, menuItem{"p", "project " + p.Name, func() tea.Cmd { m.confirmRemoveProject(p); return nil }})
	return m.openMenu("Remove", items)
}

func (m *model) confirmRemoveProject(p domain.Project) {
	ctx, mgr := m.ctx, m.projectMgr
	m.confirm = &confirm{
		title: "Remove project " + p.Name + "?",
		body:  "It is removed from the config file.\nIts files at " + p.RootPath + " are not touched.",
		cmd: func() tea.Msg {
			closed, err := mgr.Remove(ctx, p.Name)
			if err != nil {
				return configChangedMsg{err: err}
			}
			text := "removed project " + p.Name + "; its files were not touched"
			if closed > 0 {
				text += fmt.Sprintf(", and its %d closed task(s) stay in the history", closed)
			}
			return configChangedMsg{text: text}
		},
	}
}

func (m *model) confirmRemoveWorkspace(project, ws string) {
	ctx, mgr := m.ctx, m.projectMgr
	m.confirm = &confirm{
		title: "Remove workspace " + project + "/" + ws + "?",
		body:  "Its processes and agents are removed from the config file.\nNo files are touched.",
		cmd: func() tea.Msg {
			if err := mgr.RemoveWorkspace(ctx, project, ws); err != nil {
				return configChangedMsg{err: err}
			}
			return configChangedMsg{text: "removed workspace " + project + "/" + ws, project: project}
		},
	}
}

func (m *model) confirmRemoveProcess(project, ws, name string) {
	ctx, mgr := m.ctx, m.projectMgr
	m.confirm = &confirm{
		title: "Remove process " + name + " from " + project + "/" + ws + "?",
		body:  "It is removed from the config file. Its logs are kept.",
		cmd: func() tea.Msg {
			if err := mgr.RemoveProcess(ctx, project, ws, name); err != nil {
				return configChangedMsg{err: err}
			}
			return configChangedMsg{text: "removed process " + name, project: project, workspace: ws}
		},
	}
}

// editSelected opens the form for the selected process.
func (m *model) editSelected() tea.Cmd {
	row, e, _, _ := m.selectedProcess()
	switch {
	case e.Name == "":
		m.setMessage("select a process to edit", true)
		return nil
	case m.projectMgr == nil:
		m.setMessage("editing processes is not available", true)
		return nil
	case e.Agent:
		return m.openAgentForm(row.project.Name, row.workspace.Name, e.Name)
	}
	return m.openProcessForm(row.project.Name, row.workspace.Name, e.Name)
}

// formOpenedMsg carries a form prepared off the UI goroutine, since it
// reads files.
type formOpenedMsg struct {
	form configForm
	err  error
}

func (m *model) openProcessForm(project, ws, original string) tea.Cmd {
	mgr, width := m.projectMgr, m.width
	return func() tea.Msg {
		if original == "" {
			return formOpenedMsg{form: newProcessForm(project, ws, "", app.ProcessSpec{Mode: domain.ModeManaged}, false, mgr.Suggestions(project, ws), width)}
		}
		spec, comments, err := mgr.Process(project, ws, original)
		if err != nil {
			return formOpenedMsg{err: err}
		}
		return formOpenedMsg{form: newProcessForm(project, ws, original, spec, comments, nil, width)}
	}
}

// formStyle draws a form's box.
// formWidth is a form's width, whatever its fields show, so choosing a
// value or showing a warning does not resize it; longer lines wrap. Inputs
// are at most 60 columns, after a 13-column label.
const formWidth = 92

// formInner is the width inside a form's box on a w-column screen.
func formInner(w int) int { return min(formWidth, w) - 4 }

func formBox(title string, lines []string, w, h int) string {
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(colorCyan).
		Padding(0, 1).
		Width(min(formWidth, w)).
		MaxHeight(h).
		Render(bold.Render(title) + "\n\n" + strings.Join(lines, "\n"))
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}

// labelWidth is a field label's width, its value starting after it.
const labelWidth = 13

func fieldLabel(label string, focused bool) string {
	style := faint
	if focused {
		style = lipgloss.NewStyle().Foreground(colorCyan).Bold(true)
	}
	// The label is padded, and always followed by a space: "Claude agent"
	// fills the 12 columns.
	return style.Render(fmt.Sprintf("%-*s", labelWidth-1, label)) + " "
}

func errorLines(err string) []string {
	if err == "" {
		return nil
	}
	return []string{"", lipgloss.NewStyle().Foreground(colorRed).Render(err)}
}

// projectForm adds a project.
type projectForm struct {
	inputs [3]textinput.Model // name, path, workspace
	focus  int
	err    string
	saving bool
}

var projectFieldLabels = [3]string{"Name", "Path", "Workspace"}

// newProjectForm starts with the directory Londok was opened in, a likely
// project.
func newProjectForm(workDir string, width int) *projectForm {
	f := &projectForm{}
	w := clamp(width-30, 20, 60)
	for i := range f.inputs {
		in := textinput.New()
		in.SetWidth(w)
		f.inputs[i] = in
	}
	f.inputs[0].Placeholder = "shop"
	f.inputs[0].CharLimit = 64
	f.inputs[1].Placeholder = "~/code/shop"
	f.inputs[2].Placeholder = "leave empty for none"
	if workDir != "" {
		f.inputs[0].SetValue(filepath.Base(workDir))
		f.inputs[1].SetValue(workDir)
	}
	f.inputs[2].SetValue("dev")
	f.inputs[0].Focus()
	return f
}

func (f *projectForm) failed(err string) { f.err, f.saving = err, false }

func (f *projectForm) move(delta int) {
	f.inputs[f.focus].Blur()
	f.focus = (f.focus + delta + len(f.inputs)) % len(f.inputs)
	f.inputs[f.focus].Focus()
}

func (f *projectForm) update(m *model, msg tea.Msg) tea.Cmd {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "ctrl+s":
			return f.save(m)
		case "tab", "down":
			f.move(1)
			return nil
		case "shift+tab", "up":
			f.move(-1)
			return nil
		case "enter":
			if f.focus == len(f.inputs)-1 {
				return f.save(m)
			}
			f.move(1)
			return nil
		}
	}
	var cmd tea.Cmd
	f.inputs[f.focus], cmd = f.inputs[f.focus].Update(msg)
	return cmd
}

func (f *projectForm) save(m *model) tea.Cmd {
	if f.saving {
		return nil
	}
	f.err, f.saving = "", true
	p := app.NewProject{
		Name:      strings.TrimSpace(f.inputs[0].Value()),
		Path:      strings.TrimSpace(f.inputs[1].Value()),
		Workspace: strings.TrimSpace(f.inputs[2].Value()),
		Shell:     m.shell,
	}
	ctx, mgr := m.ctx, m.projectMgr
	return func() tea.Msg {
		added, warnings, err := mgr.Add(ctx, p)
		if err != nil {
			return configChangedMsg{err: err}
		}
		text := fmt.Sprintf("added project %s (%s)", added.Name, added.Path)
		if added.Workspace == "" {
			text += "; it has no workspaces yet"
		}
		for _, w := range warnings {
			text += "\nwarning: " + w
		}
		return configChangedMsg{text: text, project: added.Name}
	}
}

func (f *projectForm) render(_ *model, w, h int) string {
	var lines []string
	for i, in := range f.inputs {
		lines = append(lines, fieldLabel(projectFieldLabels[i], f.focus == i)+in.View())
	}
	lines = append(lines, "",
		faint.Render("The path must be an existing directory; ~/ and relative paths work."),
		faint.Render("A workspace starts with a shell and a Claude Code agent (manual"),
		faint.Render("permissions); add processes to it with n."))
	lines = append(lines, errorLines(f.err)...)
	lines = append(lines, "", faint.Render("tab move · enter next/save · ctrl+s save · esc cancel"))
	return formBox("Add project", lines, w, h)
}

// workspaceForm adds a workspace to a project.
type workspaceForm struct {
	project string
	name    textinput.Model
	agent   bool
	shell   string
	// tools are the installed WorkspaceTools, each added if its use is set.
	tools  []string
	use    []bool
	focus  int // 0 name, 1 agent, then the tools
	err    string
	saving bool
}

func newWorkspaceForm(project, shell string, tools []string, width int) *workspaceForm {
	f := &workspaceForm{project: project, agent: true, shell: shell, tools: tools, use: make([]bool, len(tools))}
	for i := range f.use {
		f.use[i] = true
	}
	f.name = textinput.New()
	f.name.Placeholder = "dev"
	f.name.CharLimit = 63
	f.name.SetWidth(clamp(width-30, 20, 40))
	f.name.Focus()
	return f
}

func (f *workspaceForm) failed(err string) { f.err, f.saving = err, false }

func (f *workspaceForm) fields() int { return 2 + len(f.tools) }

func (f *workspaceForm) move(delta int) {
	f.focus = (f.focus + delta + f.fields()) % f.fields()
	if f.focus == 0 {
		f.name.Focus()
	} else {
		f.name.Blur()
	}
}

func (f *workspaceForm) update(m *model, msg tea.Msg) tea.Cmd {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "ctrl+s":
			return f.save(m)
		case "tab", "down":
			f.move(1)
			return nil
		case "shift+tab", "up":
			f.move(-1)
			return nil
		case "enter":
			if f.focus == f.fields()-1 {
				return f.save(m)
			}
			f.move(1)
			return nil
		case "left", "right", "space":
			switch {
			case f.focus == 1:
				f.agent = !f.agent
				return nil
			case f.focus > 1:
				f.use[f.focus-2] = !f.use[f.focus-2]
				return nil
			}
		}
	}
	if f.focus != 0 {
		return nil
	}
	var cmd tea.Cmd
	f.name, cmd = f.name.Update(msg)
	return cmd
}

func (f *workspaceForm) save(m *model) tea.Cmd {
	if f.saving {
		return nil
	}
	f.err, f.saving = "", true
	w := app.NewWorkspace{Name: strings.TrimSpace(f.name.Value()), Shell: f.shell, NoAgent: !f.agent}
	for i, t := range f.tools {
		if f.use[i] {
			w.Tools = append(w.Tools, t)
		}
	}
	ctx, mgr, project := m.ctx, m.projectMgr, f.project
	return func() tea.Msg {
		if err := mgr.AddWorkspace(ctx, project, w); err != nil {
			return configChangedMsg{err: err}
		}
		return configChangedMsg{text: "added workspace " + project + "/" + w.Name + "; add processes to it with n", project: project, workspace: w.Name}
	}
}

func (f *workspaceForm) render(_ *model, w, h int) string {
	lines := []string{
		fieldLabel("Name", f.focus == 0) + f.name.View(),
		fieldLabel("Claude agent", f.focus == 1) + choiceText(yesNo(f.agent), f.focus == 1, 3),
	}
	for i, t := range f.tools {
		lines = append(lines, fieldLabel(t, f.focus == i+2)+choiceText(yesNo(f.use[i]), f.focus == i+2, 3))
	}
	lines = append(lines, "",
		faint.Render("The workspace starts with a shell, and optionally a Claude Code"),
		faint.Render("agent whose permission prompts you answer."))
	if len(f.tools) > 0 {
		lines = append(lines, faint.Render("Installed tools are added as interactive processes, to review"),
			faint.Render("an agent's work beside it in the Workbench."))
	}
	lines = append(lines, errorLines(f.err)...)
	lines = append(lines, "", faint.Render("tab move · ←/→ choose · enter next/save · ctrl+s save · esc cancel"))
	return formBox("Add workspace to "+f.project, lines, w, h)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// choiceText shows a choice's value, padded to width (its longest option),
// between the arrows that mark it focused; unfocused, spaces take their
// place, so neither the line nor what follows moves when the value or the
// focus changes. The two leading columns line up with a text input's prompt.
func choiceText(value string, focused bool, width int) string {
	value += strings.Repeat(" ", max(width-lipgloss.Width(value), 0))
	if focused {
		return "‹ " + value + " ›"
	}
	return "  " + value + "  "
}

// choiceWidth is the width of the longest option.
func choiceWidth(options ...string) int {
	w := 0
	for _, o := range options {
		w = max(w, lipgloss.Width(o))
	}
	return w
}

// Process form fields, in tab order.
const (
	pfSuggestion = iota
	pfName
	pfCommand
	pfMode
	pfDir
	pfEnv
	pfAutoStart
	pfColor
	pfDeps
	pfReady
	pfRestart
	pfCount
)

// restartChoices are the restart policies, as the form shows them.
var restartChoices = []domain.RestartPolicy{domain.RestartNever, domain.RestartOnFailure, domain.RestartAlways}

// processForm adds or edits a process.
type processForm struct {
	project, workspace string
	original           string // the process edited, or "" to add one
	comments           bool   // saving drops comments inside the entry
	suggestions        []app.ProcessSuggestion
	suggestion         int // 0 is none; i+1 is suggestions[i]

	name, command, dir textinput.Model
	env                textarea.Model
	mode               domain.Mode
	autoStart          bool
	color              bool
	deps, ready        textinput.Model
	restart            int

	focus  int
	err    string
	saving bool
}

func newProcessForm(project, ws, original string, spec app.ProcessSpec, comments bool, suggestions []app.ProcessSuggestion, width int) *processForm {
	f := &processForm{project: project, workspace: ws, original: original, comments: comments,
		suggestions: suggestions, mode: spec.Mode, autoStart: spec.AutoStart, color: !spec.NoColor}
	w := clamp(width-30, 20, 60)
	f.name = textinput.New()
	f.name.Placeholder = "web"
	f.name.CharLimit = 63
	f.name.SetWidth(w)
	f.name.SetValue(spec.Name)
	f.command = textinput.New()
	f.command.Placeholder = "pnpm run dev --port 5007"
	f.command.SetWidth(w)
	if spec.Executable != "" {
		f.command.SetValue(app.JoinCommand(append([]string{spec.Executable}, spec.Args...)))
	}
	f.dir = textinput.New()
	f.dir.Placeholder = "the project root"
	f.dir.SetWidth(w)
	f.dir.SetValue(spec.WorkingDir)
	f.env = envInput(spec.Env, w)
	f.deps = textinput.New()
	f.deps.Placeholder = "none: names of processes to start first"
	f.deps.SetWidth(w)
	f.deps.SetValue(strings.Join(spec.DependsOn, ", "))
	f.ready = textinput.New()
	f.ready.Placeholder = "port 5432 · http http://localhost:3000/health · log ready in"
	f.ready.SetWidth(w)
	if !spec.Ready.IsZero() {
		text := spec.Ready.String()
		if spec.Ready.Timeout > 0 {
			text += " timeout " + spec.Ready.Timeout.String()
		}
		f.ready.SetValue(text)
	}
	f.restart = max(slices.Index(restartChoices, spec.Restart), 0)
	f.focus = pfName
	if len(suggestions) > 0 {
		f.focus = pfSuggestion
	}
	f.applyFocus()
	return f
}

func (f *processForm) failed(err string) { f.err, f.saving = err, false }

func (f *processForm) skip(field int) bool {
	return (field == pfSuggestion && len(f.suggestions) == 0) || (field == pfRestart && f.mode != domain.ModeManaged)
}

func (f *processForm) applyFocus() {
	f.name.Blur()
	f.command.Blur()
	f.dir.Blur()
	f.env.Blur()
	f.deps.Blur()
	f.ready.Blur()
	switch f.focus {
	case pfDeps:
		f.deps.Focus()
	case pfReady:
		f.ready.Focus()
	case pfName:
		f.name.Focus()
	case pfCommand:
		f.command.Focus()
	case pfDir:
		f.dir.Focus()
	case pfEnv:
		f.env.Focus()
	}
}

func (f *processForm) move(delta int) {
	for {
		f.focus = (f.focus + delta + pfCount) % pfCount
		if !f.skip(f.focus) {
			break
		}
	}
	f.applyFocus()
}

func (f *processForm) choose(delta int) {
	switch f.focus {
	case pfSuggestion:
		n := len(f.suggestions) + 1
		f.suggestion = (f.suggestion + delta + n) % n
		if f.suggestion > 0 {
			s := f.suggestions[f.suggestion-1].Spec
			f.name.SetValue(s.Name)
			f.command.SetValue(app.JoinCommand(append([]string{s.Executable}, s.Args...)))
			f.mode = s.Mode
		}
	case pfMode:
		if f.mode == domain.ModeManaged {
			f.mode = domain.ModeInteractive
		} else {
			f.mode = domain.ModeManaged
		}
	case pfAutoStart:
		f.autoStart = !f.autoStart
	case pfColor:
		f.color = !f.color
	case pfRestart:
		f.restart = (f.restart + delta + len(restartChoices)) % len(restartChoices)
	}
}

func (f *processForm) update(m *model, msg tea.Msg) tea.Cmd {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		selector := f.focus == pfSuggestion || f.focus == pfMode || f.focus == pfAutoStart || f.focus == pfColor || f.focus == pfRestart
		switch key.String() {
		case "ctrl+s":
			return f.save(m)
		case "tab":
			f.move(1)
			return nil
		case "shift+tab":
			f.move(-1)
			return nil
		case "enter":
			if f.focus != pfEnv {
				f.move(1)
				return nil
			}
		case "left", "right":
			if selector {
				f.choose(map[string]int{"left": -1, "right": 1}[key.String()])
				return nil
			}
		case "space":
			if selector {
				f.choose(1)
				return nil
			}
		}
	}
	var cmd tea.Cmd
	switch f.focus {
	case pfName:
		f.name, cmd = f.name.Update(msg)
	case pfCommand:
		f.command, cmd = f.command.Update(msg)
	case pfDir:
		f.dir, cmd = f.dir.Update(msg)
	case pfEnv:
		f.env, cmd = f.env.Update(msg)
	case pfDeps:
		f.deps, cmd = f.deps.Update(msg)
	case pfReady:
		f.ready, cmd = f.ready.Update(msg)
	}
	return cmd
}

// envInput is a form's env field: KEY=VALUE lines, sorted by name.
func envInput(env map[string]string, w int) textarea.Model {
	in := textarea.New()
	in.Placeholder = "KEY=VALUE, one per line"
	in.ShowLineNumbers = false
	in.SetWidth(w)
	in.SetHeight(3)
	var lines []string
	for _, k := range slices.Sorted(maps.Keys(env)) {
		lines = append(lines, k+"="+env[k])
	}
	in.SetValue(strings.Join(lines, "\n"))
	return in
}

// parseEnv reads an env field's KEY=VALUE lines, skipping blank ones.
func parseEnv(text string) (map[string]string, error) {
	env := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("env line %d: expected KEY=VALUE", i+1)
		}
		env[strings.TrimSpace(k)] = v
	}
	return env, nil
}

// spec reads the form into a process.
func (f *processForm) spec() (app.ProcessSpec, error) {
	words, err := app.SplitCommand(f.command.Value())
	if err != nil {
		return app.ProcessSpec{}, fmt.Errorf("command: %w", err)
	}
	env, err := parseEnv(f.env.Value())
	if err != nil {
		return app.ProcessSpec{}, err
	}
	ready, err := app.ParseReadyCheck(f.ready.Value())
	if err != nil {
		return app.ProcessSpec{}, err
	}
	var deps []string
	for _, d := range strings.Split(f.deps.Value(), ",") {
		if d = strings.TrimSpace(d); d != "" {
			deps = append(deps, d)
		}
	}
	restart := restartChoices[f.restart]
	if f.mode != domain.ModeManaged {
		restart = domain.RestartNever
	}
	return app.ProcessSpec{
		Name:       strings.TrimSpace(f.name.Value()),
		Mode:       f.mode,
		Executable: words[0],
		Args:       words[1:],
		WorkingDir: strings.TrimSpace(f.dir.Value()),
		Env:        env,
		AutoStart:  f.autoStart,
		NoColor:    !f.color,
		DependsOn:  deps,
		Ready:      ready,
		Restart:    restart,
	}, nil
}

func (f *processForm) save(m *model) tea.Cmd {
	if f.saving {
		return nil
	}
	spec, err := f.spec()
	if err != nil {
		f.err = err.Error()
		return nil
	}
	f.err, f.saving = "", true
	ctx, mgr := m.ctx, m.projectMgr
	project, ws, original := f.project, f.workspace, f.original
	running := m.runningID(project, ws, original)
	return func() tea.Msg {
		restart, err := mgr.SaveProcess(ctx, project, ws, original, spec)
		if err != nil {
			return configChangedMsg{err: err}
		}
		msg := configChangedMsg{project: project, workspace: ws, process: spec.Name}
		switch {
		case original == "":
			msg.text = "added process " + spec.Name + "; press enter to start it"
		case restart:
			msg.text = "saved " + spec.Name + "; it is still running as before: stop it (d) and start it (enter) to apply the change"
			msg.restart = running
		default:
			msg.text = "saved " + spec.Name
		}
		return msg
	}
}

// runningID returns the ID of a process's running instance, if any.
func (m *model) runningID(project, ws, process string) domain.ProcessID {
	if st, ok := m.statuses[defKey(project, ws, process)]; ok && !st.State.Terminal() {
		return st.ID
	}
	return ""
}

func (f *processForm) render(_ *model, w, h int) string {
	var lines []string
	if len(f.suggestions) > 0 {
		value := "(none: type your own)"
		detail := ""
		if f.suggestion > 0 {
			s := f.suggestions[f.suggestion-1]
			value = app.JoinCommand(append([]string{s.Spec.Executable}, s.Spec.Args...))
			detail = s.Source + ": " + s.Detail
		}
		lines = append(lines, fieldLabel("Suggestion", f.focus == pfSuggestion)+choiceText(value, f.focus == pfSuggestion, 0)+
			faint.Render(fmt.Sprintf("  %d/%d", f.suggestion, len(f.suggestions))))
		if detail != "" {
			lines = append(lines, strings.Repeat(" ", labelWidth+2)+faint.Render(detail))
		}
		lines = append(lines, "")
	}
	lines = append(lines,
		fieldLabel("Name", f.focus == pfName)+f.name.View(),
		fieldLabel("Command", f.focus == pfCommand)+f.command.View(),
	)
	if hint := app.ShellHint(f.command.Value()); hint != "" {
		lines = append(lines, lipgloss.NewStyle().Foreground(colorYellow).Width(formInner(w)).Render("! "+hint))
	}
	lines = append(lines,
		fieldLabel("Mode", f.focus == pfMode)+choiceText(string(f.mode), f.focus == pfMode, choiceWidth("managed", "interactive"))+faint.Render("   (managed: output shown here · interactive: you attach to it)"),
		fieldLabel("Working dir", f.focus == pfDir)+f.dir.View(),
		fieldLabel("Env", f.focus == pfEnv),
		f.env.View(),
		fieldLabel("Auto start", f.focus == pfAutoStart)+choiceText(yesNo(f.autoStart), f.focus == pfAutoStart, 3)+faint.Render("   (start with the workspace: s)"),
		fieldLabel("Color", f.focus == pfColor)+choiceText(yesNo(f.color), f.focus == pfColor, 3)+faint.Render("   (ask the program for colored output)"),
		fieldLabel("Depends on", f.focus == pfDeps)+f.deps.View(),
		fieldLabel("Ready check", f.focus == pfReady)+f.ready.View(),
	)
	// The restart line is always there, so changing the mode does not
	// change the form's height.
	if f.mode == domain.ModeManaged {
		policy := string(restartChoices[f.restart])
		if policy == "" {
			policy = "never"
		}
		lines = append(lines, fieldLabel("Restart", f.focus == pfRestart)+choiceText(policy, f.focus == pfRestart, choiceWidth("never", "on-failure", "always"))+
			faint.Render("   (on-failure: after a crash · always: whenever it ends)"))
	} else {
		lines = append(lines, fieldLabel("Restart", false)+faint.Render("  never: interactive processes are not restarted"))
	}
	lines = append(lines,
		"",
		faint.Render("The command runs directly, not through a shell. Env values are"),
		faint.Render("written to the config file as they are."),
	)
	if f.comments {
		lines = append(lines, lipgloss.NewStyle().Foreground(colorYellow).Render("Saving rewrites this process's entry: comments inside it are dropped."))
	}
	lines = append(lines, errorLines(f.err)...)
	lines = append(lines, "", faint.Render("tab move · ←/→ choose · ctrl+s save · esc cancel"))
	title := "Add process to " + f.project + "/" + f.workspace
	if f.original != "" {
		title = "Edit process " + f.original + " in " + f.project + "/" + f.workspace
	}
	return formBox(title, lines, w, h)
}
