// Package claude adapts Claude Code to Londok's agent model. It is the only
// package that knows Claude Code's command-line flags and hook event format.
//
// Agent state comes from Claude Code hooks: Londok passes a --settings JSON
// object that runs a Londok command for each hook event, which records the
// event's JSON payload. The event names and fields used here were verified
// against Claude Code VerifiedVersion; see docs/DECISIONS.md (ADR-010).
package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Name is the provider name used in configuration.
const Name = "claude"

// VerifiedVersion is the Claude Code version whose hook events were checked.
const VerifiedVersion = "2.1.311"

// DefaultPermissionMode makes Claude Code ask before every action that needs
// permission.
const DefaultPermissionMode = "manual"

// modes lists the --permission-mode values Londok allows, in order of how
// much they allow. bypassPermissions is deliberately absent: it disables all
// permission checks.
var modes = []app.PermissionMode{
	{Name: "manual", Hint: "asks before every action"},
	{Name: "plan", Hint: "plans without changing anything"},
	{Name: "dontAsk", Hint: "refuses what is not allowed in advance"},
	{Name: "acceptEdits", Hint: "edits files without asking"},
	{Name: "auto", Hint: "decides on its own what runs without asking"},
}

// permissionModes are the names of modes.
var permissionModes = func() []string {
	names := make([]string, len(modes))
	for i, m := range modes {
		names[i] = m.Name
	}
	return names
}()

// hookEvents are the hook events Londok registers.
var hookEvents = []string{
	"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse",
	"PermissionRequest", "Notification", "Stop", "SessionEnd",
}

// Provider implements app.AgentProvider for Claude Code.
type Provider struct{}

var (
	_ app.AgentProvider      = Provider{}
	_ app.ConversationLister = Provider{}
)

func (Provider) Executable() string { return "claude" }

// Info describes Claude Code's options. Permission modes are listed in
// order of how much they allow; bypassPermissions is never offered.
func (Provider) Info() app.ProviderInfo {
	return app.ProviderInfo{
		PermissionModes: modes,
		ToolsExample:    "Read, Grep, Edit, Bash(git status:*)",
		ModelExample:    "haiku, sonnet, opus",
		Budget:          true,
	}
}

// VerifiedVersion reports the Claude Code version the event mapping was
// checked against.
func (Provider) VerifiedVersion() string { return VerifiedVersion }

// Validate checks Claude-specific options.
func (Provider) Validate(def domain.AgentDefinition) error {
	return Validate(def)
}

// Risks warns about permission modes and tools that let Claude Code act
// without asking, and about headless sessions without limits.
func (Provider) Risks(def domain.AgentDefinition) []domain.AgentRisk {
	var risks []domain.AgentRisk
	switch def.PermissionMode {
	case "acceptEdits":
		risks = append(risks, domain.AgentRisk{Message: "acceptEdits: file edits are made without asking you", Confirm: true})
	case "auto":
		risks = append(risks, domain.AgentRisk{Message: "auto: Claude Code decides on its own which actions run without asking you", High: true, Confirm: true})
	case "dontAsk":
		risks = append(risks, domain.AgentRisk{Message: "dontAsk: actions not allowed in advance are refused without asking you"})
	}
	for _, tool := range def.AllowedTools {
		if tool == "Bash" {
			risks = append(risks, domain.AgentRisk{Message: "Bash is allowed without limits: any shell command runs without asking; limit it, for example Bash(git status:*)", High: true, Confirm: true})
		}
	}
	if def.Mode == domain.ModeHeadless {
		if def.MaxBudgetUSD == 0 {
			risks = append(risks, domain.AgentRisk{Message: "no budget: a headless session's spend is not capped"})
		}
		if len(def.AllowedTools) == 0 && def.PermissionMode != "acceptEdits" && def.PermissionMode != "auto" {
			risks = append(risks, domain.AgentRisk{Message: "no tools allowed in advance: a headless session can only use tools that need no permission, such as reading files"})
		}
	}
	return risks
}

// Validate checks Claude-specific options of an agent definition. It is a
// function so configuration loading can use it without a Provider.
func Validate(def domain.AgentDefinition) error {
	var errs []error
	if def.PermissionMode == "bypassPermissions" {
		errs = append(errs, errors.New(`permission_mode "bypassPermissions" is not allowed: it disables all permission checks`))
	} else if def.PermissionMode != "" && !slices.Contains(permissionModes, def.PermissionMode) {
		errs = append(errs, fmt.Errorf("unsupported permission_mode %q (expected one of %s)", def.PermissionMode, strings.Join(permissionModes, ", ")))
	}
	if def.MaxBudgetUSD < 0 {
		errs = append(errs, errors.New("max_budget_usd must not be negative"))
	}
	if def.ProviderAgent != "" {
		errs = append(errs, errors.New("provider_agent is not supported by claude"))
	}
	if strings.HasPrefix(def.Model, "-") {
		errs = append(errs, fmt.Errorf("invalid model %q", def.Model))
	}
	for _, tool := range def.AllowedTools {
		if tool == "" || strings.HasPrefix(tool, "-") {
			errs = append(errs, fmt.Errorf("invalid allowed_tools entry %q", tool))
		}
	}
	return errors.Join(errs...)
}

// Launch builds the arguments for an interactive session. It never passes
// flags that bypass permissions, and never uses Claude Code's own background
// session or tmux features: Londok owns the session's lifecycle.
func (p Provider) Launch(def domain.AgentDefinition, req app.LaunchRequest) (app.AgentLaunch, error) {
	if err := Validate(def); err != nil {
		return app.AgentLaunch{}, err
	}
	hook, sessionID, prompt := req.Hook, req.SessionID, req.Prompt
	if len(hook) == 0 {
		return app.AgentLaunch{}, errors.New("no hook command")
	}
	settings, err := hookSettings(hook)
	if err != nil {
		return app.AgentLaunch{}, err
	}
	mode := def.PermissionMode
	if mode == "" {
		mode = DefaultPermissionMode
	}
	var args []string
	if def.Mode == domain.ModeHeadless {
		if prompt == "" {
			return app.AgentLaunch{}, errors.New("a headless session needs a prompt")
		}
		// Print mode runs one prompt without a terminal. With nobody to
		// answer, anything that would ask for permission is denied
		// ("--permission-prompts none"); only allowed_tools and the
		// permission mode grant actions. Verified with Claude Code 2.1.311.
		args = append(args, "--print", "--permission-prompts", "none")
		if def.MaxBudgetUSD > 0 {
			args = append(args, "--max-budget-usd", strconv.FormatFloat(def.MaxBudgetUSD, 'f', -1, 64))
		}
	}
	// A resumed conversation runs with these settings, so Londok's hooks
	// record it even if another program started it; a fork gets the ID
	// Londok chose. Verified with Claude Code 2.1.311 (ADR-030).
	launched := sessionID
	switch {
	case req.Resume == "":
		args = append(args, "--session-id", sessionID)
	case !uuidRE.MatchString(req.Resume):
		return app.AgentLaunch{}, fmt.Errorf("invalid conversation ID %q", req.Resume)
	case req.Fork:
		args = append(args, "--resume", req.Resume, "--fork-session", "--session-id", sessionID)
	default:
		args = append(args, "--resume", req.Resume)
		launched = req.Resume
	}
	args = append(args, "--settings", settings, "--permission-mode", mode)
	if def.Model != "" {
		args = append(args, "--model", def.Model)
	}
	if len(def.AllowedTools) > 0 {
		// The option takes several values, so it goes after the others.
		args = append(args, "--allowed-tools")
		args = append(args, def.AllowedTools...)
	}
	if prompt != "" {
		// "--" ends option parsing (and the variadic option above), so a
		// prompt starting with "-" is never read as a flag. Verified with
		// Claude Code 2.1.311.
		args = append(args, "--", prompt)
	}
	return app.AgentLaunch{Args: args, SessionID: launched}, nil
}

// hookSettings returns a settings object that runs hook for every event in
// hookEvents. Claude Code runs hook commands through a shell, so each
// argument is quoted.
func hookSettings(hook []string) (string, error) {
	quoted := make([]string, len(hook))
	for i, arg := range hook {
		quoted[i] = shellQuote(arg)
	}
	entry := []map[string]any{{
		"matcher": "",
		"hooks":   []map[string]any{{"type": "command", "command": strings.Join(quoted, " ")}},
	}}
	hooks := map[string]any{}
	for _, ev := range hookEvents {
		hooks[ev] = entry
	}
	b, err := json.Marshal(map[string]any{"hooks": hooks})
	return string(b), err
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// hookPayload holds the fields Londok reads from a hook event. Other fields
// are ignored, so additions in later Claude Code versions are harmless.
type hookPayload struct {
	Event     string `json:"hook_event_name"`
	SessionID string `json:"session_id"`
	AgentID   string `json:"agent_id"`
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
	} `json:"tool_input"`
	NotificationType string `json:"notification_type"`
	Reason           string `json:"reason"`
	Source           string `json:"source"`
}

// target is what a tool acts on: Bash's command or a file tool's path, on
// one line and bounded.
func target(command, path string) string {
	t := command
	if t == "" {
		t = path
	}
	t = strings.Join(strings.Fields(t), " ")
	if len(t) > 120 {
		t = t[:117] + "..."
	}
	return t
}

// ParseEvent maps one hook payload to a normalized event.
func (Provider) ParseEvent(line []byte) (domain.AgentEvent, error) {
	var p hookPayload
	if err := json.Unmarshal(line, &p); err != nil {
		return domain.AgentEvent{}, fmt.Errorf("parse hook event: %w", err)
	}
	if p.Event == "" {
		return domain.AgentEvent{}, errors.New("parse hook event: missing hook_event_name")
	}
	ev := domain.AgentEvent{SessionID: p.SessionID, Subagent: p.AgentID != "", Tool: p.ToolName, Kind: domain.AgentEventOther}
	switch p.Event {
	case "SessionStart":
		ev.Kind, ev.Detail = domain.AgentEventSessionStarted, p.Source
	case "UserPromptSubmit":
		ev.Kind = domain.AgentEventPromptSubmitted
	case "PreToolUse":
		ev.Kind = domain.AgentEventToolStarted
	case "PostToolUse":
		ev.Kind = domain.AgentEventToolFinished
	case "PermissionRequest":
		ev.Kind = domain.AgentEventPermissionRequired
		ev.Target = target(p.ToolInput.Command, p.ToolInput.FilePath)
	case "Stop":
		ev.Kind = domain.AgentEventTurnFinished
	case "SessionEnd":
		ev.Kind, ev.Detail = domain.AgentEventSessionEnded, p.Reason
	case "Notification":
		// Only these two types were observed; others carry no reliable state.
		switch p.NotificationType {
		case "idle_prompt":
			ev.Kind = domain.AgentEventIdle
		case "permission_prompt":
			ev.Kind = domain.AgentEventPermissionRequired
		}
		ev.Detail = p.NotificationType
	}
	return ev, nil
}
