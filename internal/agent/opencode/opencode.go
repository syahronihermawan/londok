// Package opencode adapts opencode to DevDock's agent model. It is the only
// package that knows opencode's command-line flags, configuration, and event
// format.
//
// Agent state comes from a plugin DevDock writes next to the session's event
// file and loads through OPENCODE_CONFIG_CONTENT, which opencode merges last,
// over the user's and the project's configuration. The same variable sets
// permissions that ask before acting, since opencode's own default allows
// everything. The events, flags, and configuration merging used here were
// verified against opencode VerifiedVersion; see docs/DECISIONS.md (ADR-028).
package opencode

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/domain"
)

// Name is the provider name used in configuration.
const Name = "opencode"

// VerifiedVersion is the opencode version whose events and configuration
// were checked.
const VerifiedVersion = "1.18.29"

// DefaultPermissionMode makes opencode ask before editing files, running
// commands, fetching from the web, and starting subagents.
const DefaultPermissionMode = "ask"

// DefaultAgent is the opencode agent a definition without provider_agent
// runs.
const DefaultAgent = "build"

// gated are the permissions DevDock sets to ask unless allowed_tools allows
// them. Reading and searching files stay as opencode decides: it allows them,
// except files such as .env, and asks before leaving the working directory.
var gated = []string{"edit", "bash", "webfetch", "websearch", "task"}

// flat are the gated permissions that take no pattern.
var flat = []string{"webfetch", "websearch"}

// hidden are agents opencode runs for itself; they are listed as primary
// but are not meant to be chosen.
var hidden = []string{"compaction", "summary", "title"}

// pluginFile names the plugin in the session's directory.
const pluginFile = "opencode-plugin.js"

//go:embed plugin.js
var plugin []byte

// Environment variables the plugin reads.
const (
	eventsEnv = "DEVDOCK_AGENT_EVENTS"
	configEnv = "OPENCODE_CONFIG_CONTENT"
)

// listTimeout bounds "opencode agent list".
const listTimeout = 30 * time.Second

// Provider implements app.AgentProvider for opencode.
type Provider struct{}

var (
	_ app.AgentProvider       = Provider{}
	_ app.AgentPreparer       = Provider{}
	_ app.ProviderAgentLister = Provider{}
)

func (Provider) Executable() string { return "opencode" }

// Info describes opencode's options.
func (Provider) Info() app.ProviderInfo {
	return app.ProviderInfo{
		PermissionModes: []app.PermissionMode{{Name: DefaultPermissionMode, Hint: "asks before edits, commands, web access, and subagents"}},
		ToolsExample:    "edit, bash(git status*), webfetch, task",
		ModelExample:    "provider/model, see opencode models",
		ModelRequired:   true,
		DefaultAgent:    DefaultAgent,
	}
}

// VerifiedVersion reports the opencode version the adapter was checked
// against.
func (Provider) VerifiedVersion() string { return VerifiedVersion }

// Validate checks opencode-specific options.
func (Provider) Validate(def domain.AgentDefinition) error {
	_, err := allowed(def.AllowedTools)
	errs := []error{err}
	if def.PermissionMode != "" && def.PermissionMode != DefaultPermissionMode {
		errs = append(errs, fmt.Errorf("unsupported permission_mode %q for opencode (expected %s; allow actions with allowed_tools)", def.PermissionMode, DefaultPermissionMode))
	}
	switch {
	case def.Model == "":
		errs = append(errs, errors.New(`model is required for opencode, as "provider/model" (see opencode models)`))
	case strings.HasPrefix(def.Model, "-") || !strings.Contains(def.Model, "/") || strings.ContainsAny(def.Model, " \t"):
		errs = append(errs, fmt.Errorf(`invalid model %q (expected "provider/model", see opencode models)`, def.Model))
	}
	if a := def.ProviderAgent; strings.HasPrefix(a, "-") || strings.ContainsAny(a, " \t/") {
		errs = append(errs, fmt.Errorf("invalid provider_agent %q", a))
	} else if slices.Contains(hidden, a) {
		errs = append(errs, fmt.Errorf("provider_agent %q is an agent opencode runs for itself", a))
	}
	if def.MaxBudgetUSD != 0 {
		errs = append(errs, errors.New("max_budget_usd is not supported by opencode: it cannot cap a session's spend"))
	}
	return errors.Join(errs...)
}

// Risks warns about actions allowed without asking, and about headless
// sessions, which opencode cannot limit.
func (Provider) Risks(def domain.AgentDefinition) []domain.AgentRisk {
	var risks []domain.AgentRisk
	rules, _ := allowed(def.AllowedTools)
	for _, key := range gated {
		r, ok := rules[key]
		if !ok || len(r.patterns) > 0 {
			continue
		}
		switch key {
		case "bash":
			risks = append(risks, domain.AgentRisk{Message: "bash is allowed without limits: any shell command runs without asking; limit it, for example bash(git status*)", High: true, Confirm: true})
		case "edit":
			risks = append(risks, domain.AgentRisk{Message: "edit: file edits are made without asking you", Confirm: true})
		}
	}
	if def.Mode == domain.ModeHeadless {
		risks = append(risks, domain.AgentRisk{Message: "no budget: opencode cannot cap a headless session's spend"})
		if len(def.AllowedTools) == 0 {
			risks = append(risks, domain.AgentRisk{Message: "nothing allowed in advance: a headless session can only read and search files"})
		}
	}
	return risks
}

// rule is one allowed_tools entry for a permission: the permission without
// limits, or only for some patterns.
type rule struct{ patterns []string }

var toolPattern = regexp.MustCompile(`^([a-z]+)(?:\((.+)\))?$`)

// allowed parses allowed_tools: "edit", "bash", or "bash(git status*)".
func allowed(tools []string) (map[string]rule, error) {
	rules := map[string]rule{}
	var errs []error
	for _, tool := range tools {
		m := toolPattern.FindStringSubmatch(tool)
		switch {
		case m == nil:
			errs = append(errs, fmt.Errorf("invalid allowed_tools entry %q (expected a permission such as edit or bash(git status*))", tool))
			continue
		case !slices.Contains(gated, m[1]):
			errs = append(errs, fmt.Errorf("unsupported allowed_tools entry %q (expected one of %s)", tool, strings.Join(gated, ", ")))
			continue
		case m[2] != "" && slices.Contains(flat, m[1]):
			errs = append(errs, fmt.Errorf("allowed_tools entry %q: %s takes no pattern", tool, m[1]))
			continue
		}
		r, seen := rules[m[1]]
		switch {
		case m[2] == "":
			r.patterns = nil // allowed without limits
		case !seen || len(r.patterns) > 0:
			r.patterns = append(r.patterns, m[2])
		}
		rules[m[1]] = r
	}
	return rules, errors.Join(errs...)
}

// prepared is what Prepare learned about the chosen agent.
type prepared struct {
	agent string
	// keep holds, for each gated permission the agent refuses, its own rules,
	// set again on the agent so DevDock's asking does not loosen them.
	keep map[string]object
}

// Prepare checks that the chosen agent exists and reads what it refuses.
// opencode runs its default agent in place of an unknown one, and creates an
// agent with default permissions for a name only DevDock's configuration
// mentions, so an unknown name is refused before launch.
func (p Provider) Prepare(ctx context.Context, def domain.AgentDefinition, executable string) (any, error) {
	agents, err := listAgents(ctx, executable, def)
	if err != nil {
		return nil, err
	}
	name := def.ProviderAgent
	if name == "" {
		name = DefaultAgent
	}
	i := slices.IndexFunc(agents, func(a listedAgent) bool { return a.name == name })
	if i < 0 || !agents[i].selectable() {
		return nil, fmt.Errorf("provider_agent %q is not an opencode agent in %s (agents: %s)", name, def.WorkingDir, strings.Join(selectable(agents), ", "))
	}
	return prepared{agent: name, keep: refused(agents[i].rules)}, nil
}

// ProviderAgents lists the agents a definition may choose.
func (Provider) ProviderAgents(ctx context.Context, executable string, def domain.AgentDefinition) ([]string, error) {
	agents, err := listAgents(ctx, executable, def)
	if err != nil {
		return nil, err
	}
	return selectable(agents), nil
}

// listedAgent is one agent from "opencode agent list".
type listedAgent struct {
	name, mode string
	rules      []permissionRule
}

func (a listedAgent) selectable() bool {
	return (a.mode == "primary" || a.mode == "all") && !slices.Contains(hidden, a.name)
}

func selectable(agents []listedAgent) []string {
	var names []string
	for _, a := range agents {
		if a.selectable() {
			names = append(names, a.name)
		}
	}
	return names
}

// permissionRule is one rule of an agent's merged permissions, evaluated in
// order: the last one matching an action decides.
type permissionRule struct {
	Permission string `json:"permission"`
	Pattern    string `json:"pattern"`
	Action     string `json:"action"`
}

var agentHeader = regexp.MustCompile(`^(\S+) \((\w+)\)$`)

// listAgents runs "opencode agent list" in the definition's working
// directory with its env, without DevDock's configuration, and parses its output: a line "name (mode)" for each agent,
// followed by its permissions as a JSON array.
func listAgents(ctx context.Context, executable string, def domain.AgentDefinition) ([]listedAgent, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "agent", "list")
	cmd.Dir = def.WorkingDir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, configEnv+"=") || strings.HasPrefix(kv, eventsEnv+"=")
	})
	// The agent's env, as its sessions get it, so a different configuration
	// directory lists that configuration's agents. DevDock's own variables
	// are left out: a launch refuses them.
	for _, k := range slices.Sorted(maps.Keys(def.Env)) {
		if k != configEnv && k != eventsEnv {
			cmd.Env = append(cmd.Env, k+"="+def.Env[k])
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("opencode agent list: %w %s", err, msg)
	}
	return parseAgents(out)
}

func parseAgents(out []byte) ([]listedAgent, error) {
	var agents []listedAgent
	var body bytes.Buffer
	flush := func() error {
		if len(agents) == 0 {
			return nil
		}
		a := &agents[len(agents)-1]
		if b := bytes.TrimSpace(body.Bytes()); len(b) > 0 {
			if err := json.Unmarshal(b, &a.rules); err != nil {
				return fmt.Errorf("opencode agent list: permissions of %s: %w", a.name, err)
			}
		}
		body.Reset()
		return nil
	}
	for line := range strings.Lines(string(out)) {
		if m := agentHeader.FindStringSubmatch(strings.TrimRight(line, "\r\n")); m != nil {
			if err := flush(); err != nil {
				return nil, err
			}
			agents = append(agents, listedAgent{name: m[1], mode: m[2]})
			continue
		}
		body.WriteString(line)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	if len(agents) == 0 {
		return nil, errors.New("opencode agent list: no agents found")
	}
	return agents, nil
}

// refused returns, for each gated permission an agent refuses outright, the
// agent's rules for it from the last rule that refuses everything on.
func refused(rules []permissionRule) map[string]object {
	keep := map[string]object{}
	for _, key := range gated {
		last := -1
		for i, r := range rules {
			if (r.Permission == key || r.Permission == "*") && r.Pattern == "*" {
				last = i
			}
		}
		if last < 0 || rules[last].Action != "deny" {
			continue
		}
		obj := object{{"*", "deny"}}
		if !slices.Contains(flat, key) {
			for _, r := range rules[last+1:] {
				if r.Permission == key || r.Permission == "*" {
					obj = obj.set(r.Pattern, r.Action)
				}
			}
		}
		keep[key] = obj
	}
	return keep
}

// Launch builds the arguments and environment for a session. It never
// passes --auto, which approves everything not explicitly denied.
func (Provider) Launch(def domain.AgentDefinition, req app.LaunchRequest) (app.AgentLaunch, error) {
	if err := (Provider{}).Validate(def); err != nil {
		return app.AgentLaunch{}, err
	}
	prep, ok := req.Prepared.(prepared)
	if !ok {
		return app.AgentLaunch{}, errors.New("opencode: launch was not prepared")
	}
	if req.EventsPath == "" || req.Dir == "" {
		return app.AgentLaunch{}, errors.New("opencode: no event file")
	}
	config, err := configContent(def, prep, filepath.Join(req.Dir, pluginFile))
	if err != nil {
		return app.AgentLaunch{}, err
	}
	// Values are attached with "=" so a value starting with "-" is never
	// read as a flag.
	var args []string
	if def.Mode == domain.ModeHeadless {
		if req.Prompt == "" {
			return app.AgentLaunch{}, errors.New("a headless session needs a prompt")
		}
		// "run" handles one prompt without a terminal. Anything that asks
		// for permission is rejected, since nobody can answer. Its standard
		// input must not be an open pipe: run reads the prompt from it.
		args = append(args, "run", "--model="+def.Model, "--agent="+prep.agent, "--", req.Prompt)
	} else {
		args = append(args, "--model="+def.Model, "--agent="+prep.agent)
		if req.Prompt != "" {
			args = append(args, "--prompt="+req.Prompt)
		}
	}
	return app.AgentLaunch{
		Args:  args,
		Env:   map[string]string{eventsEnv: req.EventsPath, configEnv: config},
		Files: map[string][]byte{pluginFile: plugin},
	}, nil
}

// configContent is the configuration DevDock adds: its plugin, permissions
// that ask, and the chosen agent's own refusals, which DevDock's top-level
// permissions would otherwise override.
func configContent(def domain.AgentDefinition, prep prepared, pluginPath string) (string, error) {
	rules, err := allowed(def.AllowedTools)
	if err != nil {
		return "", err
	}
	var perm object
	for _, key := range gated {
		r, ok := rules[key]
		switch {
		case !ok:
			perm = perm.set(key, "ask")
		case len(r.patterns) == 0:
			perm = perm.set(key, "allow")
		default:
			patterns := object{{"*", "ask"}}
			for _, p := range r.patterns {
				patterns = patterns.set(p, "allow")
			}
			perm = perm.set(key, patterns)
		}
	}
	config := object{
		{"plugin", []string{(&url.URL{Scheme: "file", Path: pluginPath}).String()}},
		{"permission", perm},
	}
	if len(prep.keep) > 0 {
		var keep object
		for _, key := range gated {
			if obj, ok := prep.keep[key]; ok {
				keep = keep.set(key, obj)
			}
		}
		config = config.set("agent", object{{prep.agent, object{{"permission", keep}}}})
	}
	b, err := json.Marshal(config)
	return string(b), err
}

// object is a JSON object that keeps its keys in order: opencode evaluates
// permission rules in the order they are written.
type object []member

type member struct {
	key   string
	value any
}

// set replaces key's value in place, or appends it.
func (o object) set(key string, value any) object {
	if i := slices.IndexFunc(o, func(m member) bool { return m.key == key }); i >= 0 {
		o[i].value = value
		return o
	}
	return append(o, member{key, value})
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(m.value)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// record is one line the plugin writes.
type record struct {
	V          int    `json:"v"`
	Event      string `json:"event"`
	Session    string `json:"session"`
	Subagent   bool   `json:"subagent"`
	Tool       string `json:"tool"`
	Status     string `json:"status"`
	Permission string `json:"permission"`
	Reply      string `json:"reply"`
	Error      string `json:"error"`
	Message    string `json:"message"`
	Target     string `json:"target"`
}

// oneLine joins a text's lines and spaces, for showing it in a status.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// ParseEvent maps one plugin record to a normalized event.
func (Provider) ParseEvent(line []byte) (domain.AgentEvent, error) {
	var r record
	if err := json.Unmarshal(line, &r); err != nil {
		return domain.AgentEvent{}, fmt.Errorf("parse opencode event: %w", err)
	}
	if r.V != 1 || r.Event == "" {
		return domain.AgentEvent{}, errors.New("parse opencode event: not a DevDock record")
	}
	ev := domain.AgentEvent{SessionID: r.Session, Subagent: r.Subagent, Kind: domain.AgentEventOther}
	switch r.Event {
	case "ready":
		// The plugin loaded: opencode is up and waits for a prompt.
		ev.Kind = domain.AgentEventSessionStarted
	case "prompt":
		ev.Kind = domain.AgentEventPromptSubmitted
	case "tool.before":
		ev.Kind, ev.Tool = domain.AgentEventToolStarted, r.Tool
	case "tool.after":
		ev.Kind, ev.Tool = domain.AgentEventToolFinished, r.Tool
	case "session.status":
		switch r.Status {
		case "idle":
			ev.Kind = domain.AgentEventIdle
		case "busy":
			ev.Kind = domain.AgentEventWorking
		case "retry":
			// opencode tries the model again, for example after a rate
			// limit: say so, since it may go on for a long time.
			ev.Kind, ev.Detail = domain.AgentEventWorking, "retrying"
			if r.Message != "" {
				ev.Detail += ": " + oneLine(r.Message)
			}
		}
	case "session.idle":
		ev.Kind = domain.AgentEventIdle
	case "permission.asked":
		ev.Kind, ev.Tool, ev.Target = domain.AgentEventPermissionRequired, r.Permission, oneLine(r.Target)
	case "question.asked":
		ev.Kind, ev.Tool = domain.AgentEventPermissionRequired, "question"
	case "permission.replied", "question.replied", "question.rejected":
		ev.Kind = domain.AgentEventWorking
	case "session.error":
		ev.Detail = r.Error
	}
	return ev, nil
}
