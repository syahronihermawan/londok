package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

type fakeOrch struct {
	mu      sync.Mutex
	plan    app.RunPlan
	steps   int
	cleared int
}

func (f *fakeOrch) Plan(context.Context) (app.RunPlan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.plan, nil
}

func (f *fakeOrch) Step(context.Context, domain.TerminalSize) ([]domain.TaskID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps++
	return []domain.TaskID{1}, nil
}

func (f *fakeOrch) ClearErrors() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared++
}

func samplePlan(now time.Time) app.RunPlan {
	running := domain.AgentStatus{ID: "lib/dev/claude.t3#1", ProcessID: "lib/dev/claude.t3#1", Agent: "claude", TaskID: 3,
		State: domain.AgentWaitingForInput, Detail: "Write needs permission", LastEventAt: now.Add(-20 * time.Second)}
	return app.RunPlan{Max: 2, Running: 1, Items: []app.RunItem{
		{Task: domain.Task{ID: 1, Project: "lib", Title: "schema", Assignee: "dev/claude"}, Readiness: domain.ReadyToStart,
			Warnings: []string{"T0's branch x is not merged"}},
		{Task: domain.Task{ID: 2, Project: "lib", Title: "docs", Assignee: "dev/claude"}, Readiness: domain.ReadyToStart},
		{Task: domain.Task{ID: 3, Project: "lib", Title: "api"}, Readiness: domain.ReadyRunning, Agent: &running},
		{Task: domain.Task{ID: 4, Title: "page"}, Readiness: domain.ReadyWaiting, Reason: "waiting for T3"},
		{Task: domain.Task{ID: 5, Title: "flaky"}, Readiness: domain.ReadyNeedsAttention, Reason: "the agent session failed"},
	}}
}

func runModel(t *testing.T) (*model, *fakeOrch, *fakeService) {
	t.Helper()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	orch := &fakeOrch{plan: samplePlan(now)}
	svc := &fakeService{agents: []domain.AgentStatus{*orch.plan.Items[2].Agent}}
	m := newTestModel(t, svc)
	m.now = func() time.Time { return now }
	m.orch = orch
	m.Update(agentTickMsg{}) // loads agents for the inbox
	cmd := press(m, char('o'))
	m.Update(cmd())
	return m, orch, svc
}

func TestRunView(t *testing.T) {
	m, _, _ := runModel(t)
	if m.view != viewRun {
		t.Fatal("o did not open the run view")
	}
	view := ansi.Strip(m.render())
	for _, want := range []string{
		"Inbox (1)", "⚑ T3 claude · Write needs permission · 20s",
		"Run paused · agents 1/2 · 2 ready · 1 waiting · 0 needs review · 0 blocked · 1 needs attention",
		"T1", "ready", "warning: T0's branch x is not merged",
		"T3", "running", "agent waiting for input",
		"T4", "waiting", "waiting for T3",
		"T5", "needs attention", "the agent session failed",
		"R start run",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("run view missing %q:\n%s", want, view)
		}
	}
}

func TestRunStartRequiresConfirmation(t *testing.T) {
	m, orch, _ := runModel(t)
	cmd := press(m, char('R'))
	m.Update(cmd())
	if m.confirm == nil {
		t.Fatal("no confirmation")
	}
	view := ansi.Strip(m.render())
	for _, want := range []string{
		"Start a multi-agent run?", "Up to 2 agents run at a time (1 running now)", "nothing is merged",
		"T1 schema — dev/claude, permission mode manual, starts now", "warning: T0's branch x is not merged",
		"T2 docs — dev/claude, permission mode manual, waits for a free slot",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("confirmation missing %q:\n%s", want, view)
		}
	}
	if orch.steps != 0 {
		t.Fatal("stepped before confirmation")
	}

	// n cancels; y starts the run, clearing old start errors.
	press(m, char('n'))
	if m.runActive {
		t.Fatal("n started the run")
	}
	m.Update(press(m, char('R'))())
	_, step := m.Update(press(m, char('y'))())
	runBatch(t, m, step)
	if !m.runActive || orch.cleared != 1 || orch.steps != 1 || !strings.Contains(m.message, "run started agents on T1") {
		t.Fatalf("active=%v cleared=%d steps=%d message=%q", m.runActive, orch.cleared, orch.steps, m.message)
	}

	// Every agent poll steps again while the run is active, one at a time.
	_, tick := m.Update(agentTickMsg{})
	runBatch(t, m, tick)
	if orch.steps != 2 {
		t.Errorf("steps = %d after a tick", orch.steps)
	}
	m.stepping = true
	if m.step() != nil {
		t.Error("a second concurrent step was started")
	}
	m.stepping = false

	// R pauses; running agents are left alone.
	press(m, char('R'))
	if m.runActive || !strings.Contains(m.message, "agents already running keep running") {
		t.Errorf("pause: active=%v message=%q", m.runActive, m.message)
	}
	_, tick = m.Update(agentTickMsg{})
	runBatch(t, m, tick)
	if orch.steps != 2 {
		t.Error("a paused run stepped")
	}
}

func TestRunAttach(t *testing.T) {
	m, _, svc := runModel(t)
	if msg := press(m, char('i'))(); msg == nil {
		t.Fatal("i did not attach")
	}
	press(m, keyDown, keyDown) // T3
	if msg := press(m, keyEnter)(); msg == nil {
		t.Fatal("enter did not attach")
	}
	if got := svc.called(); got != "attach lib/dev/claude.t3#1 120x40; attach lib/dev/claude.t3#1 120x40" {
		t.Errorf("calls = %q", got)
	}
	press(m, keyUp) // T2, not running
	if cmd := press(m, keyEnter); cmd != nil || !strings.Contains(m.message, "T2 has no running agent") {
		t.Errorf("enter on idle task: %q", m.message)
	}
}

func TestRunViewWithoutTasks(t *testing.T) {
	m := newTestModel(t, &fakeService{})
	m.taskErr = "database is locked"
	press(m, char('o'))
	if !strings.Contains(m.render(), "Multi-agent runs need the task database: database is locked") {
		t.Errorf("view:\n%s", m.render())
	}
}

func TestRunLayoutFits(t *testing.T) {
	m, _, _ := runModel(t)
	for _, size := range [][2]int{{120, 40}, {80, 24}, {40, 12}, {200, 60}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(m.render(), "\n")
		if len(lines) != size[1] {
			t.Errorf("%dx%d: %d lines", size[0], size[1], len(lines))
		}
		for i, l := range lines {
			if w := lipgloss.Width(l); w > size[0] {
				t.Errorf("%dx%d: line %d is %d wide", size[0], size[1], i, w)
			}
		}
	}
}

func TestRunConfirmationShowsHeadlessTerms(t *testing.T) {
	m, orch, _ := runModel(t)
	m.projects = append(m.projects, domain.Project{Name: "ops", Workspaces: []domain.Workspace{{Name: "dev",
		Agents: []domain.AgentDefinition{{Name: "bot", Mode: domain.ModeHeadless, PermissionMode: "acceptEdits", MaxBudgetUSD: 0.5}}}}})
	orch.plan.Items = append(orch.plan.Items, app.RunItem{Task: domain.Task{ID: 9, Project: "ops", Title: "cleanup", Assignee: "dev/bot"}, Readiness: domain.ReadyToStart})
	m.Update(press(m, char('R'))())
	if view := ansi.Strip(m.render()); !strings.Contains(view, "T9 cleanup — dev/bot, headless, permission mode acceptEdits, budget $0.5") {
		t.Errorf("confirmation:\n%s", view)
	}
}

// guardedOrch refuses to begin while busy.
type guardedOrch struct {
	*fakeOrch
	busy         bool
	begun, ended int
}

func (g *guardedOrch) BeginRun() error {
	if g.busy {
		return errors.New("a multi-agent run is going on in another Londok")
	}
	g.begun++
	return nil
}

func (g *guardedOrch) EndRun() { g.ended++ }

// A run starts only if no other Londok runs one, and pausing lets another
// start.
func TestRunGuard(t *testing.T) {
	m, orch, _ := runModel(t)
	g := &guardedOrch{fakeOrch: orch, busy: true}
	m.orch = g
	m.Update(runStartMsg{})
	if m.runActive || !m.messageIsErr || !strings.Contains(m.message, "another Londok") || orch.cleared != 0 {
		t.Fatalf("started while another run goes on: active=%v message=%q", m.runActive, m.message)
	}
	g.busy = false
	m.Update(runStartMsg{})
	if !m.runActive || g.begun != 1 {
		t.Fatalf("did not start: active=%v begun=%d", m.runActive, g.begun)
	}
	press(m, char('R'))
	if m.runActive || g.ended != 1 {
		t.Errorf("pause: active=%v ended=%d", m.runActive, g.ended)
	}
}
