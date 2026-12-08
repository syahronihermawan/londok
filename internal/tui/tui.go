// Package tui implements Londok's interactive terminal UI with Bubble Tea.
//
// All state lives in the model and changes only in Update. Blocking work
// (starting and stopping processes) runs in tea.Cmds, and supervisor events
// arrive as messages, so the UI stays responsive while processes start,
// stop, or produce output.
package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/terminal"
)

// Service is the part of the application layer the TUI uses.
type Service interface {
	Processes() []domain.ProcessStatus
	StartWorkspace(ctx context.Context, project, workspace string, opts app.StartOptions) (app.StartResult, error)
	StopWorkspace(ctx context.Context, project, workspace string, opts app.StopOptions) ([]app.StopResult, error)
	StartProcess(ctx context.Context, project, workspace, process string, opts app.StartOptions) (domain.ProcessID, error)
	StopProcess(ctx context.Context, id domain.ProcessID, opts app.StopOptions) error
	Logs(id domain.ProcessID, maxLines int) ([]domain.LogLine, error)
	Attach(ctx context.Context, id domain.ProcessID, size domain.TerminalSize) (app.TerminalSession, error)
	Screen(id domain.ProcessID, scroll int) (app.TerminalScreen, error)
	ResizeTerminal(id domain.ProcessID, size domain.TerminalSize) error
	WriteTerminal(id domain.ProcessID, p []byte) error
	StartAgent(ctx context.Context, project, workspace, agent string, opts app.StartOptions) (domain.AgentID, error)
	Agents() []domain.AgentStatus
	// Runtime is what Londok does around each process (readiness,
	// restarts), keyed by "project/workspace/process".
	Runtime() map[string]domain.ProcessRuntime
	CancelRestart(project, workspace, process string) bool
	Subscribe(buffer int) app.Subscription
	Shutdown(ctx context.Context) error
}

// Options are what the TUI works with besides the workspace service.
type Options struct {
	Projects []domain.Project
	// Tasks may be nil, for example when the task database cannot be
	// opened; TasksErr then explains why in the Tasks view.
	Tasks        Tasks
	TasksErr     error
	Orchestrator Orchestrator
	// ProjectManager adds and removes projects; nil disables that.
	ProjectManager ProjectManager
	// ConfigPath is the configuration file, named in hints.
	ConfigPath string
	// WorkDir is where Londok was opened, suggested for a new project.
	WorkDir string
	// Shell is the starter workspace's shell for new projects.
	Shell string
	// Sampler measures processes' CPU and memory; nil hides the graphs.
	Sampler Sampler
	// GitInfo reads a project's branch and changes; nil hides them.
	GitInfo GitInfo
	// Theme is "auto" (from the terminal's background), "dark", or "light".
	Theme string
	// Mouse turns on mouse support.
	Mouse bool
	// Notify is "bell", "desktop", "both", or "off".
	Notify string
	// Notifier shows desktop notifications; nil disables them.
	Notifier Notifier
	// Notice is shown as the first message, for example about processes a
	// daemon that ended left running.
	Notice string
	// Layouts keeps the Workbench layouts; nil keeps them for the session.
	Layouts Layouts
	// TrueColor uses 24-bit color whatever the terminal's name suggests;
	// without it, the profile is detected from the environment, which
	// takes tmux for 256 colors even when it passes 24-bit color on.
	TrueColor bool
}

// Run shows the TUI until the user quits or ctx is cancelled. When the user
// quits with processes running, they are stopped first. The caller should
// still shut the service down afterwards for the other exit paths.
func Run(ctx context.Context, svc Service, opts Options, in *os.File, out *os.File) error {
	sub := svc.Subscribe(4096)
	defer sub.Close()
	m := newModel(ctx, svc, opts.Projects, sub)
	m.tasks = opts.Tasks
	m.orch = opts.Orchestrator
	if e, ok := opts.Tasks.(TaskEditor); ok {
		m.editor = e
	}
	if opts.TasksErr != nil {
		m.taskErr = opts.TasksErr.Error()
	}
	m.projectMgr = opts.ProjectManager
	m.configPath, m.workDir, m.shell = opts.ConfigPath, opts.WorkDir, opts.Shell
	m.sampler, m.gitInfo = opts.Sampler, opts.GitInfo
	m.theme, m.mouse, m.notify, m.notifier = opts.Theme, opts.Mouse, opts.Notify, opts.Notifier
	if opts.Notice != "" {
		m.setMessage(opts.Notice, true)
	}
	if opts.Layouts != nil {
		m.layouts = opts.Layouts
		if err := m.loadLayouts(ctx); err != nil {
			m.setMessage("layouts are kept for this session only: "+err.Error(), true)
		}
	}
	if m.theme == "light" {
		applyTheme(false)
	}
	progOpts := []tea.ProgramOption{tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out)}
	if opts.TrueColor {
		progOpts = append(progOpts, tea.WithColorProfile(colorprofile.TrueColor))
	}
	p := tea.NewProgram(m, progOpts...)
	_, err := p.Run()
	// Changes not saved yet are saved now.
	for _, l := range m.saveLayouts(time.Time{}) {
		m.layouts.SaveLayout(context.WithoutCancel(ctx), l)
	}
	if errors.Is(err, tea.ErrProgramKilled) && ctx.Err() != nil {
		return nil
	}
	return err
}

const (
	logLines = 500
	// Panes of the Workspaces view, numbered 1-4 on screen.
	paneWorkspaces = 0
	paneProcesses  = 1
	paneAgents     = 2
	paneTasks      = 3
	paneCount      = 4
	quitNone       = 0
	quitConfirm    = 1
	quitStopping   = 2
)

type (
	eventMsg     domain.ProcessEvent
	eventsClosed struct{}
	opDoneMsg    struct {
		text string
		err  error
	}
	attachReadyMsg struct {
		name string
		sess app.TerminalSession
	}
	attachDoneMsg struct {
		name   string
		result terminal.Result
		err    error
	}
	shutdownDoneMsg struct{ err error }
	agentTickMsg    struct{}
)

// agentPoll is how often agent states are refreshed. Agent state comes from
// the agent's own event files, which are not part of the supervisor's event
// stream.
const agentPoll = 500 * time.Millisecond

// wsRow is a selectable workspace in the left pane.
type wsRow struct {
	project   domain.Project
	workspace domain.Workspace
	// collapsed marks a folded project, shown as one row.
	collapsed bool
}

// entry is a row in the process pane: a process or an agent definition.
// Agents run as interactive processes, so most actions treat both alike.
type entry struct {
	Name      string
	Mode      domain.Mode
	AutoStart bool
	// Agent is set for agents; Provider names their provider.
	Agent    bool
	Provider string
}

// entries lists the workspace's processes followed by its agents.
func (r wsRow) entries() []entry {
	return append(r.processEntries(), r.agentEntries()...)
}

func (r wsRow) processEntries() []entry {
	var list []entry
	for _, def := range r.workspace.Processes {
		list = append(list, entry{Name: def.Name, Mode: def.Mode, AutoStart: def.AutoStart})
	}
	return list
}

func (r wsRow) agentEntries() []entry {
	var list []entry
	for _, def := range r.workspace.Agents {
		list = append(list, entry{Name: def.Name, Mode: def.Mode, AutoStart: def.AutoStart, Agent: true, Provider: def.Provider})
	}
	return list
}

type model struct {
	ctx      context.Context
	svc      Service
	sub      app.Subscription
	projects []domain.Project
	rows     []wsRow

	focus          int
	subject        int // paneProcesses or paneAgents: what the output shows
	wsCursor       int
	procCursor     int
	agentCursor    int
	taskPaneCursor int
	collapsed      map[string]bool

	theme    string
	mouse    bool
	notify   string
	notifier Notifier
	// focused is whether the terminal is in front; attachedNow whether a
	// session has the terminal. Desktop notifications wait for either.
	focused, attachedNow bool
	notifyBroken         bool
	click                lastClick
	// lastAgents is each session's state at the previous refresh.
	lastAgents map[domain.AgentID]domain.AgentStatus
	// runtime is each process's readiness and restarts, by defKey.
	runtime map[string]domain.ProcessRuntime

	sampler   Sampler
	sampleErr string
	usage     map[domain.ProcessID]*usageHistory
	gitInfo   GitInfo
	git       map[string]gitStatus
	ticks     int

	zoom      bool
	searching bool
	search    textinput.Model
	// prompting is set while a one-line prompt for promptID is typed
	// (prompt.go).
	prompting  bool
	prompt     textarea.Model
	promptID   domain.ProcessID
	promptName string

	// statuses holds the latest run of each process definition, keyed by
	// "project/workspace/process".
	statuses map[string]domain.ProcessStatus
	procByID map[domain.ProcessID]domain.ProcessStatus
	// agents holds the latest session of each agent definition, keyed like
	// statuses.
	agents map[string]domain.AgentStatus
	now    func() time.Time
	// benches are each workspace's Workbench layout and cells, by
	// "project/workspace/" (workbench.go).
	benches map[string]*workbench
	// sidebarHidden hides the left panes, giving the cells the width.
	sidebarHidden bool
	// layouts keeps the workbenches across sessions; nil keeps them for the
	// session only.
	layouts Layouts
	// typing is the process keys are sent to, in typing mode (typing.go);
	// typeArmed marks a single Ctrl-] press, the armSeq-th.
	typing    domain.ProcessID
	typeArmed bool
	// mouseDown is the button pressed on a program's screen and passed on
	// to it, whose release and motion follow it there; nil otherwise.
	mouseDown *mouseDown
	armSeq    int

	width, height int
	message       string
	messageIsErr  bool
	messageAt     time.Time
	quit          int
	popup         *popup
	resume        *resumePicker // r: an agent's conversations
	// unhandledKey is the last key no view used; tests check that every
	// key in the help is handled.
	unhandledKey string

	projectMgr ProjectManager
	cform      configForm
	menu       *menu
	// stale marks running processes whose definition changed since they
	// started; they run as before until restarted.
	stale      map[domain.ProcessID]bool
	configPath string
	workDir    string
	shell      string

	view     int
	tasks    Tasks
	taskErr  string
	taskList []domain.Task
	// allTasks are the loaded tasks; taskList shows them, without closed
	// ones unless showClosed (closedHidden counts those left out).
	allTasks     []domain.Task
	showClosed   bool
	closedHidden int
	taskCursor   int
	confirm      *confirm
	// reviews caches each task's worktree summary; a nil entry means the
	// task has no worktree.
	reviews   map[domain.TaskID]*app.WorktreeReview
	reviewErr map[domain.TaskID]string

	editor TaskEditor
	form   *taskForm

	orch      Orchestrator
	runActive bool
	stepping  bool
	runPlan   app.RunPlan
	runCursor int
	// allAgents is every known agent session, for the inbox.
	allAgents []domain.AgentStatus
}

func newModel(ctx context.Context, svc Service, projects []domain.Project, sub app.Subscription) *model {
	m := &model{ctx: ctx, svc: svc, sub: sub, projects: projects, statuses: map[string]domain.ProcessStatus{},
		procByID: map[domain.ProcessID]domain.ProcessStatus{},
		agents:   map[string]domain.AgentStatus{}, now: time.Now, stale: map[domain.ProcessID]bool{},
		subject: paneProcesses, collapsed: map[string]bool{}, focused: true,
		lastAgents: map[domain.AgentID]domain.AgentStatus{}, runtime: map[string]domain.ProcessRuntime{},
		usage: map[domain.ProcessID]*usageHistory{}, git: map[string]gitStatus{},
		reviews: map[domain.TaskID]*app.WorktreeReview{}, reviewErr: map[domain.TaskID]string{},
		benches: map[string]*workbench{}}
	m.rows = buildRows(projects, m.collapsed)
	m.search = textinput.New()
	m.search.Prompt = "/"
	m.prompt = textarea.New()
	m.prompt.ShowLineNumbers = false
	m.prompt.CharLimit = 0 // the service bounds a message
	m.prompt.MaxHeight = 0
	m.refreshStatuses()
	m.refreshAgents()
	m.loadLogs()
	return m
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(m.waitEvent(), agentTick(), screenTick(), tea.RequestBackgroundColor, m.refreshGit(), m.loadTasks())
}

func agentTick() tea.Cmd {
	return tea.Tick(agentPoll, func(time.Time) tea.Msg { return agentTickMsg{} })
}

func (m *model) refreshAgents() tea.Cmd {
	clear(m.agents)
	m.allAgents = m.svc.Agents()
	var cmds []tea.Cmd
	seen := map[domain.AgentID]domain.AgentStatus{}
	for _, st := range m.allAgents {
		prev, known := m.lastAgents[st.ID]
		cmds = append(cmds, m.noticeAgent(prev, st, known))
		seen[st.ID] = st
		key := defKey(st.Project, st.Workspace, st.Agent)
		// Sessions of task instances have their own run numbers, so the
		// latest session is the most recently started one.
		if cur, ok := m.agents[key]; ok && cur.StartedAt.After(st.StartedAt) {
			continue
		}
		m.agents[key] = st
	}
	m.lastAgents = seen
	return tea.Batch(cmds...)
}

func (m *model) waitEvent() tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-m.sub.Events()
		if !ok {
			return eventsClosed{}
		}
		return eventMsg(ev)
	}
}

func defKey(project, workspace, process string) string {
	return project + "/" + workspace + "/" + process
}

func statusKey(st domain.ProcessStatus) string {
	return defKey(st.Project, st.Workspace, st.Process)
}

func (m *model) refreshStatuses() {
	clear(m.statuses)
	clear(m.procByID)
	for _, st := range m.svc.Processes() {
		m.recordStatus(st)
	}
}

// recordStatus keeps the latest run per process name, and every run by ID.
func (m *model) recordStatus(st domain.ProcessStatus) {
	m.procByID[st.ID] = st
	key := statusKey(st)
	if cur, ok := m.statuses[key]; ok && cur.Run > st.Run {
		return
	}
	m.statuses[key] = st
}

func (m *model) selectedRow() (wsRow, bool) {
	if m.wsCursor < 0 || m.wsCursor >= len(m.rows) {
		return wsRow{}, false
	}
	return m.rows[m.wsCursor], true
}

// selectedProcess returns the selected entry and the status of its latest
// process run.
func (m *model) selectedProcess() (wsRow, entry, domain.ProcessStatus, bool) {
	row, ok := m.selectedRow()
	entries, cursor := row.processEntries(), m.procCursor
	if m.subject == paneAgents {
		entries, cursor = row.agentEntries(), m.agentCursor
	}
	if !ok || cursor < 0 || cursor >= len(entries) {
		return wsRow{}, entry{}, domain.ProcessStatus{}, false
	}
	def := entries[cursor]
	st, started := m.entryStatus(row, def)
	return row, def, st, started
}

// entryStatus returns the latest process run of an entry. An agent's latest
// session may run under a task instance name ("claude.t3"), so agents are
// looked up through their session's process ID.
func (m *model) entryStatus(row wsRow, e entry) (domain.ProcessStatus, bool) {
	key := defKey(row.project.Name, row.workspace.Name, e.Name)
	if e.Agent {
		if a, ok := m.agents[key]; ok {
			if st, ok := m.procByID[a.ProcessID]; ok {
				return st, true
			}
		}
	}
	st, ok := m.statuses[key]
	return st, ok
}

// loadLogs shows the selection in the focused cell (workbench.go).
func (m *model) loadLogs() {
	c := m.cell()
	c.logs, c.logScroll, c.screenScroll = nil, 0, 0
	defer m.refreshScreen()
	_, def, st, ok := m.selectedProcess()
	if e := (cellEntry{Name: def.Name, Agent: def.Agent}); e != c.entry {
		c.entry = e
		m.markChanged()
	}
	if !ok {
		c.logID = ""
		return
	}
	c.logID = st.ID
	lines, err := m.svc.Logs(st.ID, logLines)
	if err != nil {
		return
	}
	for _, l := range lines {
		c.logs = append(c.logs, newLogLine(l))
	}
}

// workspaceChanged shows the newly selected workspace's workbench: its
// focused cell's process is selected again, and its other cells loaded.
func (m *model) workspaceChanged() {
	m.stopTyping()
	m.procCursor, m.agentCursor = 0, 0
	b := m.bench()
	m.selectEntry(b.cells[b.focus].entry)
	m.loadLogs()
	m.loadCells()
}

func (m *model) running() []domain.ProcessStatus {
	var list []domain.ProcessStatus
	for _, st := range m.statuses {
		if !st.State.Terminal() {
			list = append(list, st)
		}
	}
	slices.SortFunc(list, func(a, b domain.ProcessStatus) int { return cmp.Compare(a.ID, b.ID) })
	return list
}

func (m *model) terminalSize() domain.TerminalSize {
	size := domain.TerminalSize{Cols: m.width, Rows: m.height}
	if !size.Valid() {
		return domain.DefaultTerminalSize
	}
	return size
}

func (m *model) setMessage(text string, isErr bool) {
	m.message, m.messageIsErr, m.messageAt = text, isErr, m.now()
}

// messageShown is how long the Workspaces view's status line shows a
// message before the keys come back; m shows the last message later.
const messageShown = 8 * time.Second

// recentMessage reports whether the status message is recent enough to
// show in place of the keys.
func (m *model) recentMessage() bool {
	return m.message != "" && m.now().Sub(m.messageAt) < messageShown
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if cmd, ok := m.handleRunMsg(msg); ok {
		return m, cmd
	}
	if m.typing != "" {
		switch msg := msg.(type) {
		case tea.KeyPressMsg:
			return m.typeKey(msg)
		case tea.PasteMsg:
			return m, m.typePaste(msg.Content)
		case typeArmedMsg:
			if m.typeArmed && msg.seq == m.armSeq {
				m.stopTyping()
			}
			return m, nil
		}
	}
	if m.cform != nil {
		switch msg := msg.(type) {
		case configChangedMsg:
			if msg.err != nil {
				m.cform.failed(msg.err.Error())
				return m, nil
			}
			m.cform = nil
		case tea.KeyPressMsg:
			if f, ok := m.cform.(*agentForm); msg.String() == "esc" && !(ok && f.confirming != nil) {
				m.cform = nil
				return m, nil
			}
			return m, m.cform.update(m, msg)
		case tea.PasteMsg:
			return m, m.cform.update(m, msg)
		}
	}
	if paste, ok := msg.(tea.PasteMsg); ok && m.prompting {
		return m, m.handlePromptMsg(paste)
	}
	if m.form != nil {
		switch msg := msg.(type) {
		case formSavedMsg:
			m.form.saving = false
			if msg.err != nil {
				m.form.err = msg.err.Error()
				return m, nil
			}
			m.form = nil
			m.setMessage(msg.text, false)
			return m, tea.Batch(m.loadTasks(), m.loadReview())
		case tea.KeyPressMsg, tea.PasteMsg:
			return m, m.updateForm(msg)
		}
	}
	switch msg := msg.(type) {
	case runStartMsg:
		if g, ok := m.orch.(RunGuard); ok {
			if err := g.BeginRun(); err != nil {
				m.setMessage(err.Error(), true)
				return m, nil
			}
		}
		m.orch.ClearErrors()
		m.runActive = true
		m.setMessage("run started", false)
		return m, m.step()

	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height

	case eventMsg:
		notice := m.handleEvent(domain.ProcessEvent(msg))
		if m.quit == quitConfirm && len(m.running()) == 0 {
			// The last process ended while the user was asked whether to
			// stop it: nothing is left to stop.
			return m, tea.Quit
		}
		return m, tea.Batch(m.waitEvent(), notice)

	case eventsClosed:
		// The daemon went away (or shut down while stopping everything);
		// nothing more will happen.
		if m.quit == quitStopping {
			return m, nil
		}
		m.setMessage("lost the connection to the Londok daemon; quit and open Londok again", true)

	case depsNeededMsg:
		row, e := msg.row, msg.entry
		m.setMessage("", false)
		m.confirm = &confirm{
			title: "Start " + strings.Join(msg.err.Missing, ", ") + " too?",
			body:  msg.err.Error() + ".\nThey start first, and " + e.Name + " once they are ready.",
			cmd:   m.startEntry(row, e, true),
		}

	case opDoneMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
		} else if msg.text != "" {
			m.setMessage(msg.text, false)
		}

	case attachReadyMsg:
		m.attachedNow = true
		cmd := &attachCommand{ctx: m.ctx, sess: msg.sess}
		return m, tea.Exec(cmd, func(err error) tea.Msg {
			// Bubble Tea calls this after Run has returned.
			return attachDoneMsg{name: msg.name, result: cmd.result, err: err}
		})

	case conversationsMsg:
		m.conversationsLoaded(msg)

	case editorDoneMsg:
		m.editorDone(msg)

	case attachDoneMsg:
		m.attachedNow = false
		switch {
		case msg.err != nil:
			m.setMessage(fmt.Sprintf("attach to %s: %v", msg.name, msg.err), true)
		case msg.result == terminal.Exited:
			m.setMessage(msg.name+" exited", false)
		default:
			m.setMessage("detached from "+msg.name+"; it is still running", false)
		}
		m.refreshStatuses()
		m.loadLogs()

	case shutdownDoneMsg:
		return m, tea.Quit

	case agentTickMsg:
		m.ticks++
		cmds := []tea.Cmd{agentTick(), m.runTick(), m.refreshAgents(), m.refreshRuntime(), m.saveLayoutsCmd()}
		// Every tick (500ms) in the Tasks view, every 2s for the Tasks
		// pane; usage every second; Git every 10s.
		if m.view == viewTasks || m.ticks%4 == 0 {
			cmds = append(cmds, m.loadTasks())
		}
		if m.ticks%2 == 0 {
			cmds = append(cmds, m.sampleUsage())
		}
		if m.ticks%20 == 0 {
			cmds = append(cmds, m.refreshGit())
		}
		return m, tea.Batch(cmds...)

	case screenTickMsg:
		m.refreshScreen()
		return m, screenTick()

	case typeRefreshMsg:
		m.refreshScreen()

	case layoutSaveFailedMsg:
		m.setMessage("could not save the layout: "+msg.err.Error(), true)

	case usageMsg:
		m.recordUsage(msg)

	case tea.FocusMsg:
		m.focused = true

	case tea.BlurMsg:
		m.focused = false

	case notifyFailedMsg:
		m.notifyBroken = true
		m.setMessage("desktop notifications are off: "+msg.err.Error(), true)

	case gitMsg:
		m.git = msg.status

	case tea.BackgroundColorMsg:
		if m.theme == "" || m.theme == "auto" {
			applyTheme(msg.IsDark())
		}

	case diffMsg:
		m.showDiff(msg)

	case tasksLoadedMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
			return m, nil
		}
		first := len(m.allTasks) == 0
		m.allTasks = msg.tasks
		m.filterTasks()
		if first {
			return m, m.loadReview()
		}

	case configChangedMsg:
		return m, m.applyConfigChange(msg)

	case agentFormMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
			return m, nil
		}
		m.cform = newAgentForm(m, msg.project, msg.workspace, msg.original, msg.spec, msg.comments)
		return m, nil

	case formOpenedMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
			return m, nil
		}
		m.cform = msg.form

	case editFormMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
			return m, nil
		}
		m.form = editTaskForm(m.projects, m.width, msg.task, msg.deps)

	case reviewMsg:
		delete(m.reviewErr, msg.id)
		m.reviews[msg.id] = msg.review
		if msg.err != nil {
			m.reviewErr[msg.id] = msg.err.Error()
		}

	case worktreePlanMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
			return m, nil
		}
		t, plan := msg.task, msg.plan
		body := fmt.Sprintf("path:   %s\nbranch: %s (from %s)", plan.Path, plan.Branch, plan.BaseRef)
		if plan.ReuseBranch {
			body = fmt.Sprintf("path:   %s\nbranch: %s (existing branch, checked out again)", plan.Path, plan.Branch)
		}
		m.confirm = &confirm{
			title: "Create a worktree for " + t.ID.String() + "?",
			body:  body + "\n\nThe task's criteria and agent will then run there.",
			cmd: m.taskOp("created a worktree for "+t.ID.String(), func(ctx context.Context) error {
				_, err := m.tasks.CreateWorktree(ctx, t.ID, "")
				return err
			}),
		}

	case taskChangedMsg:
		if msg.err != nil {
			m.setMessage(msg.err.Error(), true)
		} else {
			m.setMessage(msg.text, false)
		}
		return m, tea.Batch(m.loadTasks(), m.loadReview())

	case unmetMsg:
		nums := make([]string, len(msg.unmet))
		for i, n := range msg.unmet {
			nums[i] = fmt.Sprint(n)
		}
		id := msg.task.ID
		m.confirm = &confirm{
			title: "Complete " + id.String() + " with unmet criteria?",
			body:  fmt.Sprintf("Criteria %s are neither checked nor passed.\nThe history will record that they were unmet.", strings.Join(nums, ", ")),
			cmd: m.taskOp(id.String()+" completed", func(ctx context.Context) error {
				_, err := m.tasks.Complete(ctx, id, "", true)
				return err
			}),
		}

	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.MouseClickMsg, tea.MouseReleaseMsg, tea.MouseMotionMsg, tea.MouseWheelMsg:
		return m, m.handleMouse(msg)
	}
	return m, nil
}

func (m *model) handleEvent(ev domain.ProcessEvent) tea.Cmd {
	var cmd tea.Cmd
	switch ev.Type {
	case domain.EventState:
		prev, known := m.procByID[ev.Status.ID]
		cmd = m.noticeProcess(prev, known, ev.Status)
		m.recordStatus(ev.Status)
		b := m.bench()
		for i := range m.cellRects() {
			// A new run of what a cell shows replaces the one it showed.
			if _, _, st, ok := m.target(i); ok && st.ID != b.cells[i].logID {
				if i == b.focus {
					m.loadLogs()
				} else {
					m.loadCell(i)
				}
			}
		}
	case domain.EventOutput:
		b := m.bench()
		for i := range m.cellRects() {
			if c := &b.cells[i]; ev.ID == c.logID {
				if c.logScroll > 0 {
					c.logScroll++ // keep the scrolled view where it is
				}
				c.logs = append(c.logs, newLogLine(ev.Line))
				if len(c.logs) > logLines {
					c.logs = slices.Delete(c.logs, 0, len(c.logs)-logLines)
				}
			}
		}
	case domain.EventLagged:
		m.refreshStatuses()
		m.loadLogs()
		m.loadCells()
	}
	return cmd
}

func (m *model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	m.unhandledKey = ""
	if m.popup != nil && m.quit == quitNone {
		return m, m.handlePopupKey(key)
	}
	if m.resume != nil && m.quit == quitNone {
		return m, m.handleResumeKey(key)
	}
	if m.menu != nil && m.quit == quitNone {
		return m, m.handleMenuKey(key)
	}
	if m.confirm != nil {
		c := m.confirm
		switch key {
		case "y", "Y":
			m.confirm = nil
			return m, c.cmd
		case "n", "N", "esc", "q":
			m.confirm = nil
		}
		return m, nil
	}
	switch m.quit {
	case quitConfirm:
		switch key {
		case "enter", "l":
			return m, tea.Quit // the daemon keeps them running
		case "s", "S":
			m.quit = quitStopping
			return m, m.shutdown()
		case "n", "N", "esc", "q":
			m.quit = quitNone
		}
		return m, nil
	case quitStopping:
		if key == "q" || key == "ctrl+c" {
			m.setMessage("killing remaining processes", true)
			return m, m.forceStopAll()
		}
		return m, nil
	}
	// Text inputs take every key, including the global ones below.
	if m.searching && m.view == viewWorkspaces {
		return m, m.handleSearchKey(msg)
	}
	if m.prompting && m.view == viewWorkspaces {
		return m, m.handlePromptMsg(msg)
	}

	switch key {
	case "q", "ctrl+c":
		if len(m.running()) == 0 {
			return m, tea.Quit
		}
		m.quit = quitConfirm
		return m, nil
	case "?":
		m.openHelp()
		return m, nil
	case "m":
		m.openMessage()
		return m, nil
	}
	if m.view == viewTasks {
		if key == "o" {
			m.view = viewRun
			return m, m.loadPlan()
		}
		return m.handleTaskKey(key)
	}
	if m.view == viewRun {
		return m.handleRunKey(key)
	}
	switch key {
	case "t":
		m.view = viewTasks
		return m, m.loadTasks()
	case "o":
		m.view = viewRun
		return m, m.loadPlan()
	case "n":
		return m, m.addMenu()
	case "e":
		return m, m.editSelected()
	case "D":
		return m, m.removeMenu()
	case "1", "2", "3", "4":
		m.setFocus(int(key[0] - '1'))
	case "tab":
		m.cycleFocus(1)
	case "shift+tab":
		m.cycleFocus(-1)
	case "left", "h":
		if m.focus == paneWorkspaces {
			m.collapse(true)
		} else {
			m.cycleFocus(-1)
		}
	case "right", "l":
		if row, ok := m.selectedRow(); ok && m.focus == paneWorkspaces && row.collapsed {
			m.collapse(false)
		} else {
			m.cycleFocus(1)
		}
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		if !m.scrollScreen(m.logHeight() - 1) {
			m.scrollLogs(m.logHeight() - 1)
		}
	case "pgdown":
		if !m.scrollScreen(-(m.logHeight() - 1)) {
			m.scrollLogs(-(m.logHeight() - 1))
		}
	case "home":
		if !m.scrollScreen(scrollbackTop) {
			m.scrollLogs(m.outputCount())
		}
	case "end", "G":
		m.cell().logScroll, m.cell().screenScroll = 0, 0
		m.refreshScreen()
	case "z":
		m.zoom = !m.zoom
		m.refreshScreen()
	case "L":
		m.cycleLayout()
	case "=":
		m.cycleRatio()
	case "]":
		m.cycleCell(1)
	case "[":
		m.cycleCell(-1)
	case "b":
		m.sidebarHidden = !m.sidebarHidden
		m.refreshScreen()
	case "r":
		return m, m.openResume()
	case "i":
		m.cell().showInfo = !m.cell().showInfo
	case "w":
		m.cell().out.wrap = !m.cell().out.wrap
		m.cell().logScroll = 0
	case "/":
		m.startSearch()
	case "esc":
		m.cell().out.filter, m.zoom, m.cell().logScroll, m.cell().screenScroll = "", false, 0, 0
	case "s":
		return m, m.startWorkspace()
	case "x":
		return m, m.stopWorkspace()
	case "enter":
		switch m.focus {
		case paneWorkspaces:
			if row, ok := m.selectedRow(); ok && row.collapsed {
				m.collapse(false)
			} else {
				m.setFocus(paneProcesses)
			}
			return m, nil
		case paneTasks:
			return m, m.openSelectedTask()
		}
		return m, m.activate()
	case "a":
		return m, m.attach()
	case "p":
		m.openPrompt()
	case "d":
		return m, m.stopProcess()
	default:
		m.unhandledKey = key
	}
	return m, nil
}

// scrollLogs scrolls the output up by n lines (down if negative).
func (m *model) scrollLogs(n int) {
	m.cell().logScroll = clamp(m.cell().logScroll+n, 0, max(m.outputCount()-m.logHeight(), 0))
}

func (m *model) move(delta int) {
	row, ok := m.selectedRow()
	switch m.focus {
	case paneWorkspaces:
		if ws := clamp(m.wsCursor+delta, 0, len(m.rows)-1); ws != m.wsCursor {
			m.wsCursor = ws
			m.workspaceChanged()
		}
		return
	case paneProcesses:
		if ok {
			m.procCursor = clamp(m.procCursor+delta, 0, len(row.processEntries())-1)
		}
	case paneAgents:
		if ok {
			m.agentCursor = clamp(m.agentCursor+delta, 0, len(row.agentEntries())-1)
		}
	case paneTasks:
		m.taskPaneCursor = clamp(m.taskPaneCursor+delta, 0, len(m.projectTasks())-1)
		return
	}
	m.loadLogs()
}

// setFocus focuses a pane of the Workspaces view. The output shows the
// selected process or agent of whichever of those lists was used last.
func (m *model) setFocus(p int) {
	if !m.paneVisible(p) {
		m.setMessage("make the terminal taller to show that pane", true)
		return
	}
	m.focus = p
	if (p == paneProcesses || p == paneAgents) && m.subject != p {
		m.subject = p
		m.loadLogs()
	}
}

func (m *model) cycleFocus(delta int) {
	for p := (m.focus + delta + paneCount) % paneCount; p != m.focus; p = (p + delta + paneCount) % paneCount {
		if m.paneVisible(p) {
			m.setFocus(p)
			return
		}
	}
}

// collapse folds or unfolds the selected row's project.
func (m *model) collapse(fold bool) {
	row, ok := m.selectedRow()
	if !ok || row.collapsed == fold {
		return
	}
	m.collapsed[row.project.Name] = fold
	m.setProjects(m.projects, row.project.Name, "", "")
}

// hasWorkspace reports whether a row is a workspace, and says so if not.
func (m *model) hasWorkspace(row wsRow) bool {
	switch {
	case row.collapsed:
		m.setMessage("expand "+row.project.Name+" (→) and select a workspace", true)
		return false
	case row.workspace.Name == "":
		m.setMessage("project "+row.project.Name+" has no workspaces yet; add one with n", true)
		return false
	}
	return true
}

func clamp(v, lo, hi int) int {
	return max(lo, min(v, hi))
}

func (m *model) startWorkspace() tea.Cmd {
	row, ok := m.selectedRow()
	if !ok || !m.hasWorkspace(row) {
		return nil
	}
	name := row.project.Name + "/" + row.workspace.Name
	m.setMessage("starting "+name+"…", false)
	ctx, svc, size := m.ctx, m.svc, m.screenSize()
	return func() tea.Msg {
		res, err := svc.StartWorkspace(ctx, row.project.Name, row.workspace.Name, app.StartOptions{TerminalSize: size})
		if err != nil {
			return opDoneMsg{err: err}
		}
		if len(res.Problems) > 0 {
			text := fmt.Sprintf("started %s (%d processes); %d did not start or ended:", name, len(res.Started), len(res.Problems))
			for _, p := range res.Problems {
				text += "\n" + p.Process + ": " + p.Err.Error()
			}
			return opDoneMsg{err: errors.New(text)}
		}
		if len(res.Started) == 0 {
			return opDoneMsg{text: "nothing to start in " + name + " (no process has auto_start enabled)"}
		}
		return opDoneMsg{text: fmt.Sprintf("started %s (%d processes)", name, len(res.Started))}
	}
}

func (m *model) stopWorkspace() tea.Cmd {
	row, ok := m.selectedRow()
	if !ok || !m.hasWorkspace(row) {
		return nil
	}
	name := row.project.Name + "/" + row.workspace.Name
	m.setMessage("stopping "+name+"…", false)
	ctx, svc := m.ctx, m.svc
	return func() tea.Msg {
		results, err := svc.StopWorkspace(ctx, row.project.Name, row.workspace.Name, app.StopOptions{})
		if err != nil {
			return opDoneMsg{err: err}
		}
		if len(results) == 0 {
			return opDoneMsg{text: "nothing running in " + name}
		}
		return opDoneMsg{text: "stopped " + name}
	}
}

// activate starts the selected process, or types into it if it is a
// running interactive process.
func (m *model) activate() tea.Cmd {
	row, def, st, started := m.selectedProcess()
	if def.Name == "" {
		return nil
	}
	if started && !st.State.Terminal() {
		if def.Mode == domain.ModeInteractive {
			if m.startTyping() {
				return nil
			}
			return m.attach()
		}
		if def.Mode == domain.ModeHeadless {
			m.setMessage(def.Name+" is headless: it runs without a terminal; its output is shown", false)
		} else {
			m.setMessage(def.Name+" is running as a managed process, with no terminal to type into; "+
				"its output is shown. To type into it, make it interactive (e).", false)
		}
		return nil
	}
	m.setMessage("starting "+def.Name+"…", false)
	return m.startEntry(row, def, false)
}

// startEntry starts a process or agent. A process whose dependencies are
// not running asks first whether to start them too.
func (m *model) startEntry(row wsRow, def entry, withDeps bool) tea.Cmd {
	ctx, svc := m.ctx, m.svc
	opts := app.StartOptions{TerminalSize: m.screenSize(), WithDependencies: withDeps}
	return func() tea.Msg {
		var err error
		if def.Agent {
			_, err = svc.StartAgent(ctx, row.project.Name, row.workspace.Name, def.Name, opts)
		} else {
			_, err = svc.StartProcess(ctx, row.project.Name, row.workspace.Name, def.Name, opts)
		}
		var derr *app.DependenciesError
		if errors.As(err, &derr) {
			return depsNeededMsg{row: row, entry: def, err: derr}
		}
		if err != nil {
			return opDoneMsg{err: err}
		}
		return opDoneMsg{text: "started " + def.Name}
	}
}

type depsNeededMsg struct {
	row   wsRow
	entry entry
	err   *app.DependenciesError
}

func (m *model) attach() tea.Cmd {
	_, def, st, started := m.selectedProcess()
	switch {
	case def.Name == "":
		return nil
	case def.Mode == domain.ModeHeadless:
		m.setMessage(def.Name+" is headless: it runs without a terminal; its output is shown below", false)
		return nil
	case def.Mode != domain.ModeInteractive:
		m.setMessage(def.Name+" is not interactive; its output is shown below", true)
		return nil
	case !started || st.State != domain.StateRunning:
		m.setMessage(def.Name+" is not running; press enter to start it", true)
		return nil
	}
	ctx, svc, size := m.ctx, m.svc, m.terminalSize()
	return func() tea.Msg {
		sess, err := svc.Attach(ctx, st.ID, size)
		if err != nil {
			return opDoneMsg{err: err}
		}
		return attachReadyMsg{name: def.Name, sess: sess}
	}
}

func (m *model) stopProcess() tea.Cmd {
	row, def, st, started := m.selectedProcess()
	if rt := m.runtime[defKey(row.project.Name, row.workspace.Name, def.Name)]; !rt.RestartAt.IsZero() {
		if m.svc.CancelRestart(row.project.Name, row.workspace.Name, def.Name) {
			m.setMessage("cancelled the restart of "+def.Name, false)
			m.refreshRuntime()
			return nil
		}
	}
	if !started || st.State.Terminal() {
		if def.Name != "" {
			m.setMessage(def.Name+" is not running", true)
		}
		return nil
	}
	m.setMessage("stopping "+def.Name+"…", false)
	ctx, svc := m.ctx, m.svc
	return func() tea.Msg {
		if err := svc.StopProcess(ctx, st.ID, app.StopOptions{}); err != nil {
			return opDoneMsg{err: err}
		}
		return opDoneMsg{text: "stopped " + def.Name}
	}
}

func (m *model) shutdown() tea.Cmd {
	ctx, svc := context.WithoutCancel(m.ctx), m.svc
	return func() tea.Msg {
		return shutdownDoneMsg{err: svc.Shutdown(ctx)}
	}
}

func (m *model) forceStopAll() tea.Cmd {
	ctx, svc, running := context.WithoutCancel(m.ctx), m.svc, m.running()
	return func() tea.Msg {
		for _, st := range running {
			_ = svc.StopProcess(ctx, st.ID, app.StopOptions{Force: true})
		}
		return nil
	}
}

// attachCommand runs an attach session while Bubble Tea has released the
// terminal.
type attachCommand struct {
	ctx    context.Context
	sess   app.TerminalSession
	in     io.Reader
	out    io.Writer
	result terminal.Result
}

func (c *attachCommand) SetStdin(r io.Reader)  { c.in = r }
func (c *attachCommand) SetStdout(w io.Writer) { c.out = w }
func (c *attachCommand) SetStderr(io.Writer)   {}

func (c *attachCommand) Run() error {
	in, ok := c.in.(*os.File)
	if !ok {
		in = os.Stdin
	}
	out := c.out
	if out == nil {
		out = os.Stdout
	}
	// Start from a clean screen; full-screen programs switch to the
	// alternate screen themselves via the session's initial bytes.
	fmt.Fprintf(out, "\x1b[2J\x1b[H\x1b[2m[londok] attached; press %s to detach\x1b[0m\r\n", terminal.DetachKeyName)
	var err error
	c.result, err = terminal.Attach(c.ctx, in, out, c.sess)
	return err
}
