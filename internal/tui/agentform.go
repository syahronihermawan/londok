package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Agent form fields, in tab order.
const (
	afName = iota
	afProvider
	afAgent
	afMode
	afPermission
	afModel
	afTools
	afBudget
	afDir
	afEnv
	afAutoStart
	afCount
)

// defaultBudget is a new headless agent's spending cap, in US dollars.
const defaultBudget = "1.00"

// agentForm adds or edits an agent.
type agentForm struct {
	project, workspace string
	original           string // the agent edited, or "" to add one
	comments           bool
	providers          []string
	// before are the warnings that needed confirmation before the edit, so
	// only new ones are confirmed.
	before []string

	name, agent, model, tools, budget, dir textinput.Model
	env                                    textarea.Model
	provider, permission                   int
	// info describes the chosen provider's options.
	info      app.ProviderInfo
	mode      domain.Mode
	autoStart bool

	focus      int
	confirming []string // warnings awaiting confirmation
	err        string
	saving     bool
}

func newAgentForm(m *model, project, ws, original string, spec app.AgentSpec, comments bool) *agentForm {
	f := &agentForm{project: project, workspace: ws, original: original, comments: comments,
		providers: m.projectMgr.AgentProviders(), mode: spec.Mode, autoStart: spec.AutoStart}
	if len(f.providers) == 0 {
		f.providers = []string{"claude"}
	}
	f.provider = max(slices.Index(f.providers, spec.Provider), 0)
	f.info = m.projectMgr.AgentProviderInfo(f.providers[f.provider])
	f.permission = max(slices.IndexFunc(f.info.PermissionModes, func(p app.PermissionMode) bool { return p.Name == spec.PermissionMode }), 0)
	if f.mode == "" {
		f.mode = domain.ModeInteractive
	}
	w := clamp(m.width-34, 20, 56)
	input := func(value, placeholder string) textinput.Model {
		in := textinput.New()
		in.Placeholder = placeholder
		in.SetWidth(w)
		in.SetValue(value)
		return in
	}
	f.name = input(spec.Name, "claude")
	f.name.CharLimit = 63
	f.agent = input(spec.ProviderAgent, "")
	f.model = input(spec.Model, "")
	f.tools = input(strings.Join(spec.AllowedTools, ", "), "")
	f.placeholders()
	budget := ""
	if spec.MaxBudgetUSD > 0 {
		budget = strconv.FormatFloat(spec.MaxBudgetUSD, 'f', -1, 64)
	}
	f.budget = input(budget, "no cap")
	f.dir = input(spec.WorkingDir, "the project root")
	f.env = envInput(spec.Env, w)
	if original != "" {
		f.before = confirmable(m.projectMgr.AgentRisks(spec))
	}
	f.applyFocus()
	return f
}

// placeholders show the chosen provider's defaults and syntax.
func (f *agentForm) placeholders() {
	f.agent.Placeholder = f.info.DefaultAgent + " (the default)"
	switch {
	case f.info.ModelRequired:
		f.model.Placeholder = "required: " + f.info.ModelExample
	case f.info.ModelExample != "":
		f.model.Placeholder = "the provider's default, or " + f.info.ModelExample
	default:
		f.model.Placeholder = "the provider's default"
	}
	f.tools.Placeholder = "none"
	if f.info.ToolsExample != "" {
		f.tools.Placeholder = "none: " + f.info.ToolsExample + ", ..."
	}
}

// permissionMode is the chosen permission mode.
func (f *agentForm) permissionMode() app.PermissionMode {
	if f.permission < len(f.info.PermissionModes) {
		return f.info.PermissionModes[f.permission]
	}
	return app.PermissionMode{}
}

func confirmable(risks []domain.AgentRisk) []string {
	var out []string
	for _, r := range risks {
		if r.Confirm {
			out = append(out, r.Message)
		}
	}
	return out
}

func (f *agentForm) failed(err string) { f.err, f.saving = err, false }

func (f *agentForm) headless() bool { return f.mode == domain.ModeHeadless }

// skip hides fields that do not apply: a budget for interactive agents and
// providers that cannot cap one, auto start for headless agents, and an
// agent for providers without their own.
func (f *agentForm) skip(field int) bool {
	return (field == afBudget && (!f.headless() || !f.info.Budget)) || (field == afAutoStart && f.headless()) ||
		(field == afAgent && f.info.DefaultAgent == "")
}

func (f *agentForm) inputs() map[int]*textinput.Model {
	return map[int]*textinput.Model{afName: &f.name, afAgent: &f.agent, afModel: &f.model, afTools: &f.tools, afBudget: &f.budget, afDir: &f.dir}
}

func (f *agentForm) applyFocus() {
	for field, in := range f.inputs() {
		if field == f.focus {
			in.Focus()
		} else {
			in.Blur()
		}
	}
	if f.focus == afEnv {
		f.env.Focus()
	} else {
		f.env.Blur()
	}
}

func (f *agentForm) move(delta int) {
	for {
		f.focus = (f.focus + delta + afCount) % afCount
		if !f.skip(f.focus) {
			break
		}
	}
	f.applyFocus()
}

func (f *agentForm) choose(m *model, delta int) {
	switch f.focus {
	case afProvider:
		f.provider = (f.provider + delta + len(f.providers)) % len(f.providers)
		// Permission modes and tools are the provider's own.
		f.info = m.projectMgr.AgentProviderInfo(f.providers[f.provider])
		f.permission = 0
		f.placeholders()
	case afMode:
		if f.headless() {
			f.mode = domain.ModeInteractive
		} else {
			f.mode = domain.ModeHeadless
			f.autoStart = false
			if f.info.Budget && f.budget.Value() == "" {
				f.budget.SetValue(defaultBudget)
			}
		}
	case afPermission:
		if n := len(f.info.PermissionModes); n > 0 {
			f.permission = (f.permission + delta + n) % n
		}
	case afAutoStart:
		f.autoStart = !f.autoStart
	}
}

func (f *agentForm) update(m *model, msg tea.Msg) tea.Cmd {
	key, isKey := msg.(tea.KeyPressMsg)
	if f.confirming != nil {
		if isKey {
			switch key.String() {
			case "y", "Y":
				f.confirming = nil
				return f.save(m, true)
			case "n", "N", "esc":
				f.confirming = nil
			}
		}
		return nil
	}
	if isKey {
		selector := f.focus == afProvider || f.focus == afMode || f.focus == afPermission || f.focus == afAutoStart
		switch key.String() {
		case "ctrl+s":
			return f.save(m, false)
		case "enter":
			if f.focus != afEnv {
				f.move(1)
				return nil
			}
		case "tab":
			f.move(1)
			return nil
		case "shift+tab":
			f.move(-1)
			return nil
		case "left", "right":
			if selector {
				f.choose(m, map[string]int{"left": -1, "right": 1}[key.String()])
				return nil
			}
		case "space":
			if selector {
				f.choose(m, 1)
				return nil
			}
		}
	}
	var cmd tea.Cmd
	if in, ok := f.inputs()[f.focus]; ok {
		*in, cmd = in.Update(msg)
	} else if f.focus == afEnv {
		f.env, cmd = f.env.Update(msg)
	}
	return cmd
}

// spec reads the form into an agent.
func (f *agentForm) spec() (app.AgentSpec, error) {
	env, err := parseEnv(f.env.Value())
	if err != nil {
		return app.AgentSpec{}, err
	}
	var tools []string
	for _, t := range strings.Split(f.tools.Value(), ",") {
		if t = strings.TrimSpace(t); t != "" {
			tools = append(tools, t)
		}
	}
	spec := app.AgentSpec{
		Name:           strings.TrimSpace(f.name.Value()),
		Provider:       f.providers[f.provider],
		Mode:           f.mode,
		WorkingDir:     strings.TrimSpace(f.dir.Value()),
		Env:            env,
		Model:          strings.TrimSpace(f.model.Value()),
		PermissionMode: f.permissionMode().Name,
		AllowedTools:   tools,
		AutoStart:      f.autoStart && !f.headless(),
	}
	if f.info.DefaultAgent != "" {
		spec.ProviderAgent = strings.TrimSpace(f.agent.Value())
	}
	if f.headless() && f.info.Budget {
		if b := strings.TrimSpace(strings.TrimPrefix(f.budget.Value(), "$")); b != "" {
			v, err := strconv.ParseFloat(b, 64)
			if err != nil || v < 0 {
				return spec, fmt.Errorf("budget: %q is not an amount in US dollars", f.budget.Value())
			}
			spec.MaxBudgetUSD = v
		}
	}
	return spec, nil
}

// save saves the agent, first asking to confirm warnings the change
// introduces unless confirmed is set.
func (f *agentForm) save(m *model, confirmed bool) tea.Cmd {
	if f.saving {
		return nil
	}
	spec, err := f.spec()
	if err != nil {
		f.err = err.Error()
		return nil
	}
	if !confirmed {
		var added []string
		for _, r := range confirmable(m.projectMgr.AgentRisks(spec)) {
			if !slices.Contains(f.before, r) {
				added = append(added, r)
			}
		}
		if len(added) > 0 {
			f.confirming = added
			return nil
		}
	}
	f.err, f.saving = "", true
	ctx, mgr := m.ctx, m.projectMgr
	project, ws, original := f.project, f.workspace, f.original
	var running domain.ProcessID
	if a, ok := m.agents[defKey(project, ws, original)]; ok && original != "" && !a.State.Terminal() {
		running = a.ProcessID
	}
	return func() tea.Msg {
		restart, err := mgr.SaveAgent(ctx, project, ws, original, spec)
		if err != nil {
			return configChangedMsg{err: err}
		}
		msg := configChangedMsg{project: project, workspace: ws, process: spec.Name}
		switch {
		case original == "":
			msg.text = "added agent " + spec.Name
		case restart:
			msg.text = "saved " + spec.Name + "; its session runs as before: stop it (d) and start it (enter) to apply the change"
			msg.restart = running
		default:
			msg.text = "saved " + spec.Name
		}
		return msg
	}
}

func (f *agentForm) render(m *model, w, h int) string {
	title := "Add agent to " + f.project + "/" + f.workspace
	if f.original != "" {
		title = "Edit agent " + f.original + " in " + f.project + "/" + f.workspace
	}
	if f.confirming != nil {
		lines := []string{lipgloss.NewStyle().Foreground(colorYellow).Bold(true).Render("This change lets the agent do more without asking you:"), ""}
		for _, r := range f.confirming {
			lines = append(lines, lipgloss.NewStyle().Foreground(colorRed).Render("! ")+r)
		}
		lines = append(lines, "", faint.Render("y save anyway · n go back"))
		return formBox(title, lines, w, h)
	}
	choice := func(field int, value string, width int, hint string) string {
		return fieldLabel(agentFieldLabels[field], f.focus == field) + choiceText(value, f.focus == field, width) + faint.Render("   "+hint)
	}
	modeHint := "you attach and answer its prompts"
	if f.headless() {
		modeHint = "one task, no terminal: nothing can be approved during a run"
	}
	perm := f.permissionMode()
	var permNames []string
	for _, p := range f.info.PermissionModes {
		permNames = append(permNames, p.Name)
	}
	lines := []string{
		fieldLabel("Name", f.focus == afName) + f.name.View(),
		choice(afProvider, f.providers[f.provider], choiceWidth(f.providers...), ""),
	}
	if !f.skip(afAgent) {
		lines = append(lines, fieldLabel("Agent", f.focus == afAgent)+f.agent.View())
	}
	lines = append(lines,
		choice(afMode, string(f.mode), choiceWidth(string(domain.ModeInteractive), string(domain.ModeHeadless)), modeHint),
		choice(afPermission, perm.Name, choiceWidth(permNames...), perm.Hint),
		fieldLabel("Model", f.focus == afModel)+f.model.View(),
		fieldLabel("Tools", f.focus == afTools)+f.tools.View(),
	)
	if !f.skip(afBudget) {
		lines = append(lines, fieldLabel("Budget (USD)", f.focus == afBudget)+f.budget.View())
	}
	lines = append(lines, fieldLabel("Working dir", f.focus == afDir)+f.dir.View(),
		fieldLabel("Env", f.focus == afEnv), f.env.View())
	if !f.headless() {
		lines = append(lines, choice(afAutoStart, yesNo(f.autoStart), 3, "start with the workspace"))
	}
	lines = append(lines, "", faint.Render("Tools are allowed without asking. Env values are written to the"),
		faint.Render("config file as they are, such as CLAUDE_CONFIG_DIR for a second account."))
	if spec, err := f.spec(); err == nil {
		for _, r := range m.projectMgr.AgentRisks(spec) {
			c := colorYellow
			if r.High {
				c = colorRed
			}
			lines = append(lines, lipgloss.NewStyle().Foreground(c).Width(formInner(w)).Render("! "+r.Message))
		}
	}
	if f.comments {
		lines = append(lines, lipgloss.NewStyle().Foreground(colorYellow).Render("Saving rewrites this agent's entry: comments inside it are dropped."))
	}
	lines = append(lines, errorLines(f.err)...)
	lines = append(lines, "", faint.Render("tab move · ←/→ choose · ctrl+s save · esc cancel"))
	return formBox(title, lines, w, h)
}

var agentFieldLabels = [afCount]string{"Name", "Provider", "Agent", "Mode", "Permissions", "Model", "Tools", "Budget (USD)", "Working dir", "Env", "Auto start"}

// openAgentForm prepares the form off the UI goroutine, since reading an
// agent reads the config file.
func (m *model) openAgentForm(project, ws, original string) tea.Cmd {
	mgr := m.projectMgr
	return func() tea.Msg {
		if original == "" {
			return agentFormMsg{project: project, workspace: ws,
				spec: app.AgentSpec{Provider: "claude", Mode: domain.ModeInteractive}}
		}
		spec, comments, err := mgr.Agent(project, ws, original)
		return agentFormMsg{project: project, workspace: ws, original: original, spec: spec, comments: comments, err: err}
	}
}

type agentFormMsg struct {
	project, workspace, original string
	spec                         app.AgentSpec
	comments                     bool
	err                          error
}

func (m *model) confirmRemoveAgent(project, ws, name string) {
	ctx, mgr := m.ctx, m.projectMgr
	m.confirm = &confirm{
		title: "Remove agent " + name + " from " + project + "/" + ws + "?",
		body:  "It is removed from the config file. Its session history is kept.",
		cmd: func() tea.Msg {
			if err := mgr.RemoveAgent(ctx, project, ws, name); err != nil {
				return configChangedMsg{err: err}
			}
			return configChangedMsg{text: "removed agent " + name, project: project, workspace: ws}
		},
	}
}
