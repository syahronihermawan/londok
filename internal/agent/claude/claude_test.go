package claude

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// parseFixture parses a hook payload log recorded from Claude Code
// VerifiedVersion (paths anonymized).
func parseFixture(t *testing.T, name string) []domain.AgentEvent {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var events []domain.AgentEvent
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		ev, err := Provider{}.ParseEvent(scanner.Bytes())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		events = append(events, ev)
	}
	return events
}

func kinds(events []domain.AgentEvent) []string {
	var out []string
	for _, ev := range events {
		k := string(ev.Kind)
		if ev.Subagent {
			k += "(subagent)"
		}
		out = append(out, k)
	}
	return out
}

func replay(events []domain.AgentEvent) []domain.AgentState {
	state := domain.AgentStarting
	var states []domain.AgentState
	for _, ev := range events {
		state = domain.NextAgentState(state, ev)
		states = append(states, state)
	}
	return states
}

func TestRecordedApprovedTurn(t *testing.T) {
	events := parseFixture(t, "hooks-2.1.311-approve.jsonl")
	wantKinds := []string{
		"session_started", "prompt_submitted", "tool_started", "permission_required",
		"tool_finished", "turn_finished", "other(subagent)", "idle", "session_ended",
	}
	if got := kinds(events); !slices.Equal(got, wantKinds) {
		t.Fatalf("kinds = %v\nwant %v", got, wantKinds)
	}
	wantStates := []domain.AgentState{
		domain.AgentIdle, domain.AgentWorking, domain.AgentWorking, domain.AgentWaitingForInput,
		domain.AgentWorking, domain.AgentIdle, domain.AgentIdle, domain.AgentIdle, domain.AgentStopped,
	}
	if got := replay(events); !slices.Equal(got, wantStates) {
		t.Errorf("states = %v\nwant %v", got, wantStates)
	}
	if events[3].Tool != "Write" || events[0].Detail != "startup" || events[8].Detail != "prompt_input_exit" {
		t.Errorf("details: %+v", events)
	}
	for _, ev := range events {
		if ev.SessionID != "158d3ae3-9eee-43c8-9767-6092d5b0efb6" {
			t.Errorf("session id = %q", ev.SessionID)
		}
	}
}

// TestRecordedDeniedPermission documents a verified limitation: after the
// user denies a permission request, Claude Code sends no hook event, so the
// agent stays waiting_for_input until the next prompt or the session ends.
func TestRecordedDeniedPermission(t *testing.T) {
	events := parseFixture(t, "hooks-2.1.311-deny.jsonl")
	wantStates := []domain.AgentState{
		domain.AgentIdle, domain.AgentWorking, domain.AgentWorking, domain.AgentWaitingForInput, domain.AgentStopped,
	}
	if got := replay(events); !slices.Equal(got, wantStates) {
		t.Errorf("states = %v\nwant %v", got, wantStates)
	}
	// The request says what the tool would act on.
	if ev := events[3]; ev.Tool != "Write" || ev.Target != "/work/project/hello.txt" {
		t.Errorf("permission request = %+v", ev)
	}
	ev, _ := Provider{}.ParseEvent([]byte(`{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"git push\n  origin"}}`))
	if ev.Target != "git push origin" {
		t.Errorf("Bash target = %q", ev.Target)
	}
}

func TestParseEventEdgeCases(t *testing.T) {
	tests := []struct {
		line    string
		kind    domain.AgentEventKind
		wantErr bool
	}{
		{`{"hook_event_name":"SomeFutureEvent","session_id":"s"}`, domain.AgentEventOther, false},
		{`{"hook_event_name":"Notification","notification_type":"something_new"}`, domain.AgentEventOther, false},
		{`{"hook_event_name":"Notification","notification_type":"permission_prompt","message":"Claude needs your permission"}`, domain.AgentEventPermissionRequired, false},
		{`{"hook_event_name":"Notification","notification_type":"idle_prompt"}`, domain.AgentEventIdle, false},
		{`{"hook_event_name":"Stop","new_field":{"nested":true}}`, domain.AgentEventTurnFinished, false},
		{`{"session_id":"s"}`, "", true},
		{`not json`, "", true},
		{``, "", true},
	}
	for _, tt := range tests {
		ev, err := Provider{}.ParseEvent([]byte(tt.line))
		if (err != nil) != tt.wantErr || (!tt.wantErr && ev.Kind != tt.kind) {
			t.Errorf("ParseEvent(%q) = %+v, %v", tt.line, ev, err)
		}
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		def     domain.AgentDefinition
		wantErr string
	}{
		{domain.AgentDefinition{}, ""},
		{domain.AgentDefinition{PermissionMode: "plan", Model: "haiku", AllowedTools: []string{"Read", "Bash(git *)"}}, ""},
		{domain.AgentDefinition{PermissionMode: "bypassPermissions"}, "not allowed"},
		{domain.AgentDefinition{PermissionMode: "yolo"}, "unsupported permission_mode"},
		{domain.AgentDefinition{Model: "--dangerously-skip-permissions"}, "invalid model"},
		{domain.AgentDefinition{AllowedTools: []string{"-x"}}, "invalid allowed_tools"},
		{domain.AgentDefinition{AllowedTools: []string{""}}, "invalid allowed_tools"},
	}
	for _, tt := range tests {
		err := Validate(tt.def)
		if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
			t.Errorf("Validate(%+v) = %v, want %q", tt.def, err, tt.wantErr)
		}
	}
}

func TestLaunch(t *testing.T) {
	hook := []string{"/opt/dev dock/londok", "internal", "agent-hook", "--events", "/state/it's.events.jsonl"}
	def := domain.AgentDefinition{Model: "haiku", AllowedTools: []string{"Read", "Bash(git *)"}}
	launch, err := Provider{}.Launch(def, app.LaunchRequest{SessionID: "sess-1", Hook: hook})
	if err != nil {
		t.Fatal(err)
	}
	args := launch.Args
	value := func(flag string) string {
		i := slices.Index(args, flag)
		if i < 0 || i+1 >= len(args) {
			return ""
		}
		return args[i+1]
	}
	if value("--session-id") != "sess-1" || value("--permission-mode") != "manual" || value("--model") != "haiku" {
		t.Errorf("args = %q", args)
	}
	if launch.SessionID != "sess-1" {
		t.Errorf("session ID = %q, want the one Londok chose", launch.SessionID)
	}
	if got := args[len(args)-3:]; !slices.Equal(got, []string{"--allowed-tools", "Read", "Bash(git *)"}) {
		t.Errorf("allowed tools must come last: %q", got)
	}
	for _, a := range args {
		for _, forbidden := range []string{"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "bypassPermissions", "--tmux", "--bg", "--background"} {
			if a == forbidden {
				t.Errorf("forbidden argument %q", a)
			}
		}
	}

	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(value("--settings")), &settings); err != nil {
		t.Fatal(err)
	}
	for _, ev := range hookEvents {
		entries := settings.Hooks[ev]
		if len(entries) != 1 || len(entries[0].Hooks) != 1 || entries[0].Hooks[0].Type != "command" {
			t.Fatalf("hook for %s = %+v", ev, entries)
		}
	}

	// Claude Code runs the command through a shell: it must yield exactly
	// the original arguments, whatever characters they contain.
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	command := settings.Hooks["Stop"][0].Hooks[0].Command
	probe := append([]string{"printf", "%s\\n"}, hook...)
	quoted := strings.Replace(command, shellQuote(hook[0]), strings.Join([]string{shellQuote(probe[0]), shellQuote(probe[1]), shellQuote(hook[0])}, " "), 1)
	out, err := exec.Command("sh", "-c", quoted).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, hook) {
		t.Errorf("shell split the hook command into %q, want %q", got, hook)
	}
}

func TestLaunchRejectsInvalid(t *testing.T) {
	if _, err := (Provider{}).Launch(domain.AgentDefinition{PermissionMode: "bypassPermissions"}, app.LaunchRequest{SessionID: "s", Hook: []string{"x"}}); err == nil {
		t.Error("Launch accepted bypassPermissions")
	}
	if _, err := (Provider{}).Launch(domain.AgentDefinition{}, app.LaunchRequest{SessionID: "s"}); err == nil {
		t.Error("Launch accepted an empty hook")
	}
	if _, err := (Provider{}).Launch(domain.AgentDefinition{ProviderAgent: "plan"}, app.LaunchRequest{SessionID: "s", Hook: []string{"x"}}); err == nil {
		t.Error("Launch accepted a provider_agent")
	}
}

func TestLaunchPrompt(t *testing.T) {
	def := domain.AgentDefinition{AllowedTools: []string{"Read"}}
	prompt := "- starts with a dash\nsecond line"
	launch, err := Provider{}.Launch(def, app.LaunchRequest{SessionID: "s", Hook: []string{"hook"}, Prompt: prompt})
	if err != nil {
		t.Fatal(err)
	}
	// The prompt follows "--" so neither a leading dash nor the variadic
	// --allowed-tools can swallow it.
	if got := launch.Args[len(launch.Args)-4:]; !slices.Equal(got, []string{"--allowed-tools", "Read", "--", prompt}) {
		t.Errorf("args end = %q", got)
	}
	launch, _ = Provider{}.Launch(domain.AgentDefinition{}, app.LaunchRequest{SessionID: "s", Hook: []string{"hook"}})
	if slices.Contains(launch.Args, "--") {
		t.Error("empty prompt should add no arguments")
	}
}

func TestLaunchHeadless(t *testing.T) {
	def := domain.AgentDefinition{Mode: domain.ModeHeadless, MaxBudgetUSD: 0.5, AllowedTools: []string{"Edit"}}
	launch, err := Provider{}.Launch(def, app.LaunchRequest{SessionID: "s", Hook: []string{"hook"}, Prompt: "do it"})
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(launch.Args, " ")
	for _, want := range []string{"--print --permission-prompts none --max-budget-usd 0.5 --session-id s", "--permission-mode manual", "--allowed-tools Edit -- do it"} {
		if !strings.Contains(args, want) {
			t.Errorf("args missing %q: %s", want, args)
		}
	}
	if _, err := (Provider{}).Launch(def, app.LaunchRequest{SessionID: "s", Hook: []string{"hook"}}); err == nil {
		t.Error("headless launch without a prompt accepted")
	}
	interactive, _ := Provider{}.Launch(domain.AgentDefinition{}, app.LaunchRequest{SessionID: "s", Hook: []string{"hook"}})
	if slices.Contains(interactive.Args, "--print") || slices.Contains(interactive.Args, "--permission-prompts") {
		t.Errorf("interactive args contain print-mode flags: %q", interactive.Args)
	}
	if err := Validate(domain.AgentDefinition{MaxBudgetUSD: -1}); err == nil {
		t.Error("negative budget accepted")
	}
}

func TestRisks(t *testing.T) {
	msgs := func(def domain.AgentDefinition) string {
		var out []string
		for _, r := range (Provider{}).Risks(def) {
			mark := ""
			if r.High {
				mark += "!"
			}
			if r.Confirm {
				mark += "?"
			}
			out = append(out, mark+strings.SplitN(r.Message, ":", 2)[0])
		}
		return strings.Join(out, ", ")
	}
	for _, tc := range []struct {
		def  domain.AgentDefinition
		want string
	}{
		{domain.AgentDefinition{PermissionMode: "manual"}, ""},
		{domain.AgentDefinition{PermissionMode: "plan"}, ""},
		{domain.AgentDefinition{PermissionMode: "acceptEdits"}, "?acceptEdits"},
		{domain.AgentDefinition{PermissionMode: "auto"}, "!?auto"},
		{domain.AgentDefinition{PermissionMode: "dontAsk"}, "dontAsk"},
		{domain.AgentDefinition{PermissionMode: "manual", AllowedTools: []string{"Read", "Bash"}}, "!?Bash is allowed without limits"},
		{domain.AgentDefinition{PermissionMode: "manual", AllowedTools: []string{"Bash(git status:*)"}}, ""},
		{domain.AgentDefinition{Mode: domain.ModeHeadless, PermissionMode: "manual"}, "no budget, no tools allowed in advance"},
		{domain.AgentDefinition{Mode: domain.ModeHeadless, PermissionMode: "acceptEdits", MaxBudgetUSD: 1}, "?acceptEdits"},
	} {
		if got := msgs(tc.def); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.def, got, tc.want)
		}
	}
}
