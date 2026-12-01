package opencode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

func def(mode domain.Mode, tools ...string) domain.AgentDefinition {
	return domain.AgentDefinition{Name: "oc", Provider: Name, Mode: mode, Model: "opencode/free", PermissionMode: DefaultPermissionMode, AllowedTools: tools}
}

func TestValidate(t *testing.T) {
	if err := (Provider{}).Validate(def(domain.ModeInteractive, "edit", "bash(git status*)", "bash(go test *)", "webfetch", "task(explore)")); err != nil {
		t.Errorf("valid definition rejected: %v", err)
	}
	cases := map[string]domain.AgentDefinition{
		"model is required":                            {},
		`invalid model "deepseek"`:                     {Model: "deepseek"},
		`invalid model "-x/y"`:                         {Model: "-x/y"},
		`unsupported permission_mode "auto"`:           {Model: "a/b", PermissionMode: "auto"},
		"max_budget_usd is not supported":              {Model: "a/b", MaxBudgetUSD: 1},
		`invalid allowed_tools entry "Bash"`:           {Model: "a/b", AllowedTools: []string{"Bash"}},
		`unsupported allowed_tools entry "read"`:       {Model: "a/b", AllowedTools: []string{"read"}},
		`invalid allowed_tools entry "bash("`:          {Model: "a/b", AllowedTools: []string{"bash("}},
		"webfetch takes no pattern":                    {Model: "a/b", AllowedTools: []string{"webfetch(x)"}},
		`invalid provider_agent "-x"`:                  {Model: "a/b", ProviderAgent: "-x"},
		`"title" is an agent opencode runs for itself`: {Model: "a/b", ProviderAgent: "title"},
	}
	for want, d := range cases {
		err := (Provider{}).Validate(d)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate(%+v) = %v, want %q", d, err, want)
		}
	}
}

func listed(t *testing.T) []listedAgent {
	t.Helper()
	out, err := os.ReadFile(filepath.Join("testdata", "agent-list-"+VerifiedVersion+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	agents, err := parseAgents(out)
	if err != nil {
		t.Fatal(err)
	}
	return agents
}

func TestParseAgents(t *testing.T) {
	agents := listed(t)
	if got := selectable(agents); !slices.Equal(got, []string{"build", "plan"}) {
		t.Errorf("selectable agents = %q", got)
	}
	for _, a := range agents {
		if len(a.rules) == 0 {
			t.Errorf("%s has no permissions", a.name)
		}
	}
	if _, err := parseAgents([]byte("nothing here\n")); err == nil {
		t.Error("output without agents accepted")
	}
	if _, err := parseAgents([]byte("build (primary)\n[{\n")); err == nil {
		t.Error("broken permissions accepted")
	}
}

func TestRefused(t *testing.T) {
	agents := listed(t)
	byName := func(n string) listedAgent {
		i := slices.IndexFunc(agents, func(a listedAgent) bool { return a.name == n })
		return agents[i]
	}
	if keep := refused(byName("build").rules); len(keep) != 0 {
		t.Errorf("build refuses %v", keep)
	}
	// plan refuses edits except its own plan files; those rules are kept.
	keep := refused(byName("plan").rules)
	edit, err := json.Marshal(keep["edit"])
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"*":"deny",".opencode/plans/*.md":"allow","../data/opencode/plans/*.md":"allow"}`; string(edit) != want {
		t.Errorf("plan keeps edit %s, want %s", edit, want)
	}
	if len(keep) != 1 {
		t.Errorf("plan refuses %v, want only edit", keep)
	}
	// A rule for every permission counts, and later rules for a pattern win.
	rules := []permissionRule{{"*", "*", "allow"}, {"*", "*", "deny"}, {"bash", "ls", "allow"}, {"bash", "ls", "ask"}, {"webfetch", "*", "allow"}}
	keep = refused(rules)
	if b, _ := json.Marshal(keep["bash"]); string(b) != `{"*":"deny","ls":"ask"}` {
		t.Errorf("bash kept as %s", b)
	}
	if _, ok := keep["webfetch"]; ok {
		t.Error("webfetch allowed after the deny, yet kept as refused")
	}
	if b, _ := json.Marshal(keep["task"]); string(b) != `{"*":"deny"}` {
		t.Errorf("task kept as %s", b)
	}
}

func launch(t *testing.T, d domain.AgentDefinition, prompt string, prep prepared) (app.AgentLaunch, map[string]any) {
	t.Helper()
	l, err := Provider{}.Launch(d, app.LaunchRequest{SessionID: "londok-id", EventsPath: "/state/a b/x.events.jsonl", Dir: "/state/a b", Prompt: prompt, Prepared: prep})
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal([]byte(l.Env[configEnv]), &config); err != nil {
		t.Fatalf("config %q: %v", l.Env[configEnv], err)
	}
	return l, config
}

func TestLaunchInteractive(t *testing.T) {
	l, config := launch(t, def(domain.ModeInteractive), "-fix it", prepared{agent: "build"})
	if want := []string{"--model=opencode/free", "--agent=build", "--prompt=-fix it"}; !slices.Equal(l.Args, want) {
		t.Errorf("args = %q, want %q", l.Args, want)
	}
	if l.SessionID != "" {
		t.Errorf("session ID %q: opencode assigns its own", l.SessionID)
	}
	if l.Env[eventsEnv] != "/state/a b/x.events.jsonl" || string(l.Files[pluginFile]) != string(plugin) {
		t.Errorf("env = %q, files = %v", l.Env, slices.Collect(func(yield func(string) bool) {
			for k := range l.Files {
				yield(k)
			}
		}))
	}
	if got := config["plugin"]; !slices.Equal(toStrings(got), []string{"file:///state/a%20b/opencode-plugin.js"}) {
		t.Errorf("plugin = %v", got)
	}
	want := `{"edit":"ask","bash":"ask","webfetch":"ask","websearch":"ask","task":"ask"}`
	if got := rawPermission(t, l); got != want {
		t.Errorf("permission = %s, want %s", got, want)
	}
	if _, ok := config["agent"]; ok {
		t.Error("an agent refusing nothing got agent permissions")
	}
	l, _ = launch(t, def(domain.ModeInteractive), "", prepared{agent: "build"})
	if slices.ContainsFunc(l.Args, func(a string) bool { return strings.HasPrefix(a, "--prompt") }) {
		t.Errorf("args without a prompt = %q", l.Args)
	}
}

func rawPermission(t *testing.T, l app.AgentLaunch) string {
	t.Helper()
	var config struct{ Permission json.RawMessage }
	if err := json.Unmarshal([]byte(l.Env[configEnv]), &config); err != nil {
		t.Fatal(err)
	}
	return string(config.Permission)
}

func toStrings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func TestLaunchAllowedToolsAndRefusals(t *testing.T) {
	d := def(domain.ModeHeadless, "edit", "bash(git status*)", "bash(go test ./...)", "task(explore)", "webfetch")
	keep := map[string]object{"edit": {{"*", "deny"}, {"plans/*.md", "allow"}}}
	l, _ := launch(t, d, "do it", prepared{agent: "plan", keep: keep})
	if want := []string{"run", "--model=opencode/free", "--agent=plan", "--", "do it"}; !slices.Equal(l.Args, want) {
		t.Errorf("args = %q, want %q", l.Args, want)
	}
	want := `{"edit":"allow","bash":{"*":"ask","git status*":"allow","go test ./...":"allow"},"webfetch":"allow","websearch":"ask","task":{"*":"ask","explore":"allow"}}`
	if got := rawPermission(t, l); got != want {
		t.Errorf("permission = %s, want %s", got, want)
	}
	var config struct {
		Agent map[string]struct{ Permission json.RawMessage }
	}
	json.Unmarshal([]byte(l.Env[configEnv]), &config)
	if got := string(config.Agent["plan"].Permission); got != `{"edit":{"*":"deny","plans/*.md":"allow"}}` {
		t.Errorf("plan keeps %s", got)
	}
	// An entry without a pattern allows everything, whatever the order.
	l, _ = launch(t, def(domain.ModeInteractive, "bash(ls)", "bash"), "", prepared{agent: "build"})
	if got := rawPermission(t, l); !strings.Contains(got, `"bash":"allow"`) {
		t.Errorf("permission = %s", got)
	}
}

func TestLaunchRejects(t *testing.T) {
	p := Provider{}
	req := app.LaunchRequest{EventsPath: "/s/x.events.jsonl", Dir: "/s", Prepared: prepared{agent: "build"}}
	if _, err := p.Launch(def(domain.ModeHeadless), req); err == nil {
		t.Error("headless launch without a prompt accepted")
	}
	if _, err := p.Launch(domain.AgentDefinition{Mode: domain.ModeInteractive}, req); err == nil {
		t.Error("launch without a model accepted")
	}
	req.Prepared = nil
	if _, err := p.Launch(def(domain.ModeInteractive), req); err == nil {
		t.Error("unprepared launch accepted")
	}
}

func TestParseEvent(t *testing.T) {
	cases := []struct {
		line string
		want domain.AgentEvent
	}{
		{`{"v":1,"event":"ready"}`, domain.AgentEvent{Kind: domain.AgentEventSessionStarted}},
		{`{"v":1,"event":"session.created","session":"s","subagent":false}`, domain.AgentEvent{Kind: domain.AgentEventOther, SessionID: "s"}},
		{`{"v":1,"event":"prompt","session":"s"}`, domain.AgentEvent{Kind: domain.AgentEventPromptSubmitted, SessionID: "s"}},
		{`{"v":1,"event":"session.status","session":"s","status":"busy"}`, domain.AgentEvent{Kind: domain.AgentEventWorking, SessionID: "s"}},
		{`{"v":1,"event":"session.status","session":"s","status":"idle"}`, domain.AgentEvent{Kind: domain.AgentEventIdle, SessionID: "s"}},
		{`{"v":1,"event":"session.status","session":"s","status":"new"}`, domain.AgentEvent{Kind: domain.AgentEventOther, SessionID: "s"}},
		{`{"v":1,"event":"tool.before","session":"s","tool":"read"}`, domain.AgentEvent{Kind: domain.AgentEventToolStarted, SessionID: "s", Tool: "read"}},
		{`{"v":1,"event":"tool.after","session":"c","subagent":true,"tool":"read"}`, domain.AgentEvent{Kind: domain.AgentEventToolFinished, SessionID: "c", Subagent: true, Tool: "read"}},
		{`{"v":1,"event":"permission.asked","session":"s","permission":"bash"}`, domain.AgentEvent{Kind: domain.AgentEventPermissionRequired, SessionID: "s", Tool: "bash"}},
		{`{"v":1,"event":"question.asked","session":"s"}`, domain.AgentEvent{Kind: domain.AgentEventPermissionRequired, SessionID: "s", Tool: "question"}},
		{`{"v":1,"event":"permission.replied","session":"s","reply":"reject"}`, domain.AgentEvent{Kind: domain.AgentEventWorking, SessionID: "s"}},
		{`{"v":1,"event":"permission.asked","session":"s","permission":"bash","target":"go vet ./...,\n  ls"}`, domain.AgentEvent{Kind: domain.AgentEventPermissionRequired, SessionID: "s", Tool: "bash", Target: "go vet ./..., ls"}},
		{`{"v":1,"event":"session.status","session":"s","status":"retry","message":"Rate limit\nexceeded"}`, domain.AgentEvent{Kind: domain.AgentEventWorking, SessionID: "s", Detail: "retrying: Rate limit exceeded"}},
		{`{"v":1,"event":"session.status","session":"s","status":"retry"}`, domain.AgentEvent{Kind: domain.AgentEventWorking, SessionID: "s", Detail: "retrying"}},
		{`{"v":1,"event":"session.idle","session":"s"}`, domain.AgentEvent{Kind: domain.AgentEventIdle, SessionID: "s"}},
		{`{"v":1,"event":"session.error","session":"s","error":"MessageAbortedError"}`, domain.AgentEvent{Kind: domain.AgentEventOther, SessionID: "s", Detail: "MessageAbortedError"}},
		{`{"v":1,"event":"later.event","session":"s"}`, domain.AgentEvent{Kind: domain.AgentEventOther, SessionID: "s"}},
	}
	for _, c := range cases {
		got, err := Provider{}.ParseEvent([]byte(c.line))
		if err != nil || got != c.want {
			t.Errorf("ParseEvent(%s) = %+v, %v; want %+v", c.line, got, err, c.want)
		}
	}
	for _, bad := range []string{`{`, `{"v":2,"event":"ready"}`, `{"v":1}`, `{"hook_event_name":"Stop"}`} {
		if _, err := (Provider{}).ParseEvent([]byte(bad)); err == nil {
			t.Errorf("ParseEvent(%s) accepted", bad)
		}
	}
}

func TestRisks(t *testing.T) {
	messages := func(d domain.AgentDefinition) string {
		var out []string
		for _, r := range (Provider{}).Risks(d) {
			out = append(out, r.Message)
		}
		return strings.Join(out, "\n")
	}
	if got := messages(def(domain.ModeInteractive, "bash(git status*)", "webfetch")); got != "" {
		t.Errorf("limited tools warned: %s", got)
	}
	got := messages(def(domain.ModeInteractive, "bash", "edit"))
	if !strings.Contains(got, "bash is allowed without limits") || !strings.Contains(got, "file edits are made without asking") {
		t.Errorf("risks = %s", got)
	}
	got = messages(def(domain.ModeHeadless))
	if !strings.Contains(got, "cannot cap") || !strings.Contains(got, "can only read and search files") {
		t.Errorf("headless risks = %s", got)
	}
}

// recorded parses events Londok's plugin recorded from a real opencode
// session.
func recorded(t *testing.T, name string) []domain.AgentEvent {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "events-"+VerifiedVersion+"-"+name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var events []domain.AgentEvent
	for line := range strings.Lines(string(data)) {
		ev, err := Provider{}.ParseEvent([]byte(strings.TrimSpace(line)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		events = append(events, ev)
	}
	return events
}

// replay applies events as Londok does: the first main session's ID is
// adopted, and other sessions' and subagents' events are ignored.
func replay(mode domain.Mode, events []domain.AgentEvent) (states []domain.AgentState, denied []string) {
	state, session := domain.AgentStarting, ""
	for _, ev := range events {
		if session == "" && ev.SessionID != "" && !ev.Subagent {
			session = ev.SessionID
		}
		if ev.Subagent || (ev.SessionID != "" && ev.SessionID != session) {
			continue
		}
		if mode == domain.ModeHeadless && ev.Kind == domain.AgentEventPermissionRequired {
			denied = append(denied, ev.Tool)
		}
		state = domain.NextAgentStateFor(mode, state, ev)
		states = append(states, state)
	}
	return states, denied
}

func TestRecordedInteractivePermission(t *testing.T) {
	states, _ := replay(domain.ModeInteractive, recorded(t, "interactive"))
	want := []domain.AgentState{domain.AgentIdle, domain.AgentIdle, domain.AgentWorking, domain.AgentWorking, domain.AgentWorking,
		domain.AgentWorking, domain.AgentWaitingForInput, domain.AgentWaitingForInput, domain.AgentIdle, domain.AgentIdle}
	if !slices.Equal(states, want) {
		t.Errorf("states = %v\nwant     %v", states, want)
	}
}

func TestRecordedHeadlessDenial(t *testing.T) {
	states, denied := replay(domain.ModeHeadless, recorded(t, "headless-denied"))
	if !slices.Equal(denied, []string{"bash"}) {
		t.Errorf("denied = %v", denied)
	}
	// Nobody can answer: a permission request leaves the agent working,
	// and the session going idle ends the run's work.
	if slices.Contains(states, domain.AgentWaitingForInput) || states[len(states)-1] != domain.AgentIdle {
		t.Errorf("states = %v", states)
	}
}

func TestRecordedSubagent(t *testing.T) {
	events := recorded(t, "subagent")
	child := ""
	for _, ev := range events {
		if ev.Subagent {
			child = ev.SessionID
		}
	}
	for _, ev := range events {
		if child == "" || (ev.SessionID == child) != ev.Subagent {
			t.Fatalf("subagent session %q not marked throughout: %+v", child, ev)
		}
	}
	states, denied := replay(domain.ModeHeadless, events)
	// The subagent going idle mid-run does not make the agent idle: once
	// working, it is idle only at the end.
	working := slices.Index(states, domain.AgentWorking)
	if working < 0 || slices.Contains(states[working:len(states)-2], domain.AgentIdle) || states[len(states)-1] != domain.AgentIdle {
		t.Errorf("states = %v", states)
	}
	if !slices.Equal(denied, []string{"bash"}) {
		t.Errorf("denied = %v; the subagent's denial is its own", denied)
	}
}

// Listing agents uses the agent's env, so a second configuration directory
// lists its own agents, without Londok's variables.
func TestProviderAgentsEnv(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "opencode")
	script := "#!/bin/sh\n" +
		"[ -n \"$OPENCODE_CONFIG_CONTENT$LONDOK_AGENT_EVENTS\" ] && exit 3\n" +
		"printf '%s (primary)\\n[]\\n' \"$OPENCODE_CONFIG_DIR\"\n"
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	def := domain.AgentDefinition{WorkingDir: dir, Env: map[string]string{
		"OPENCODE_CONFIG_DIR": "personal", configEnv: "{}", eventsEnv: "/x"}}
	got, err := Provider{}.ProviderAgents(context.Background(), exe, def)
	if err != nil || !slices.Equal(got, []string{"personal"}) {
		t.Errorf("agents = %v, %v", got, err)
	}
}
