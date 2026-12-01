package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/domain"
)

func agentFixture(t *testing.T) (*ProjectService, *fakeProjectConfig, *taskFixture) {
	t.Helper()
	svc, cfg, f := processFixture(t)
	svc.providers = map[string]AgentProvider{"fake": f.prov}
	return svc, cfg, f
}

var botSpec = AgentSpec{Name: "bot", Provider: "fake", Mode: domain.ModeHeadless, PermissionMode: "manual", AllowedTools: []string{"Read"}, MaxBudgetUSD: 1}

func TestSaveAgent(t *testing.T) {
	svc, cfg, _ := agentFixture(t)
	for _, tc := range []struct {
		change func(*AgentSpec)
		want   string
	}{
		{func(a *AgentSpec) { a.Name = "Bot" }, "invalid name"},
		{func(a *AgentSpec) { a.Provider = "other" }, `unsupported provider "other" (supported: fake)`},
		{func(a *AgentSpec) { a.Mode = domain.ModeManaged }, "mode must be interactive or headless"},
		{func(a *AgentSpec) { a.AutoStart = true }, "cannot auto start"},
		{func(a *AgentSpec) { a.MaxBudgetUSD = -1 }, "must not be negative"},
		{func(a *AgentSpec) { a.Mode = domain.ModeInteractive }, "headless agents only"},
		{func(a *AgentSpec) { a.Name = "tests" }, "already has a process or agent named tests"},
		{func(a *AgentSpec) { a.WorkingDir = "missing" }, "working directory"},
	} {
		a := botSpec
		tc.change(&a)
		if _, err := svc.SaveAgent(bg, "app", "dev", "", a); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", a, err, tc.want)
		}
	}
	if len(cfg.calls) != 0 {
		t.Fatalf("refused saves reached the config: %v", cfg.calls)
	}
	if restart, err := svc.SaveAgent(bg, "app", "dev", "", botSpec); err != nil || restart {
		t.Fatalf("add: %v %v", restart, err)
	}
	if cfg.calls[0] != `save agent app/dev "": bot headless manual [Read]` {
		t.Errorf("call = %q", cfg.calls[0])
	}
	if risks := svc.AgentRisks(AgentSpec{Provider: "fake", PermissionMode: "risky"}); len(risks) != 1 || !risks[0].Confirm {
		t.Errorf("risks = %+v", risks)
	}
	if risks := svc.AgentRisks(AgentSpec{Provider: "nope"}); risks != nil {
		t.Errorf("unknown provider risks = %+v", risks)
	}
}

func TestAgentRules(t *testing.T) {
	svc, cfg, f := agentFixture(t)
	// An open task assigned to claude keeps its name and keeps it.
	task := f.add(t, NewTask{Title: "x"})
	f.svc.Assign(bg, task.ID, "dev/claude")
	interactive := AgentSpec{Name: "claude", Provider: "fake", Mode: domain.ModeInteractive, PermissionMode: "manual"}
	renamed := interactive
	renamed.Name = "helper"
	if _, err := svc.SaveAgent(bg, "app", "dev", "claude", renamed); err == nil || !strings.Contains(err.Error(), "open tasks T1 are assigned to claude") {
		t.Errorf("rename with a task: %v", err)
	}
	if err := svc.RemoveAgent(bg, "app", "dev", "claude"); err == nil || !strings.Contains(err.Error(), "open tasks T1 are assigned to claude") {
		t.Errorf("remove with a task: %v", err)
	}
	// Editing without renaming is fine.
	if _, err := svc.SaveAgent(bg, "app", "dev", "claude", interactive); err != nil {
		t.Errorf("edit: %v", err)
	}
	f.svc.SetState(bg, task.ID, domain.TaskCancelled, "")

	// A running session: edits need a restart; no rename, no removal.
	id, err := f.ws.StartAgent(bg, "app", "dev", "claude", StartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if restart, err := svc.SaveAgent(bg, "app", "dev", "claude", interactive); err != nil || !restart {
		t.Errorf("edit running: %v %v", restart, err)
	}
	if _, err := svc.SaveAgent(bg, "app", "dev", "claude", renamed); err == nil || !strings.Contains(err.Error(), "stop it before renaming it") {
		t.Errorf("rename running: %v", err)
	}
	if err := svc.RemoveAgent(bg, "app", "dev", "claude"); err == nil || !strings.Contains(err.Error(), "claude is running") {
		t.Errorf("remove running: %v", err)
	}
	f.sup.setState(domain.ProcessID(id), domain.StateExited, 0)
	waitAgent(t, f.ws, id, func(st domain.AgentStatus) bool { return st.State.Terminal() })
	if err := svc.RemoveAgent(bg, "app", "dev", "claude"); err != nil {
		t.Errorf("remove: %v", err)
	}
	if got := cfg.calls[len(cfg.calls)-1]; got != "remove agent app/dev/claude" {
		t.Errorf("calls = %v", cfg.calls)
	}
	if err := svc.RemoveAgent(bg, "app", "dev", "claude"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed twice: %v", err)
	}
}

func TestRemoveLastAgent(t *testing.T) {
	svc, cfg, _ := agentFixture(t)
	cfg.projects[0].Workspaces = append(cfg.projects[0].Workspaces, domain.Workspace{Name: "bots",
		Agents: []domain.AgentDefinition{{Name: "solo", Provider: "fake", Mode: domain.ModeInteractive}}})
	svc.projects.set(cfg.projects)
	if err := svc.RemoveAgent(bg, "app", "bots", "solo"); err == nil || !strings.Contains(err.Error(), "remove the workspace instead") {
		t.Errorf("last agent: %v", err)
	}
}
