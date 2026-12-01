package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/syahronihermawan/londok/internal/agent"
	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/config"
	"github.com/syahronihermawan/londok/internal/detect"
	"github.com/syahronihermawan/londok/internal/domain"
)

// The workspace, process, and agent commands change the config file through
// the same use cases as the TUI (ADR-022).

// withProjects runs f with a project service over the config file and the
// task database, so the same checks apply as in the TUI.
func (a *program) withProjects(cmd *cobra.Command, f func(svc *app.ProjectService, cfg *config.Config) error) error {
	return a.withTasks(cmd, false, func(e *taskEnv) error {
		svc := app.NewProjectService(e.cfg.Projects, a.configFile(e.cfg.Path), e.store, app.ProjectOptions{
			HomeDir: a.homeDir, Suggest: detect.Scripts, Providers: agent.Providers(), Layouts: e.store,
		})
		return f(svc, e.cfg)
	})
}

// done reports a change and has a running daemon read it.
func (a *program) done(cmd *cobra.Command, format string, args ...any) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, format+"\n", args...)
	a.printReloadNote(out)
}

// dashArgs splits positional arguments at "--": before it are names, after
// it a command, which is passed on as it is.
func dashArgs(cmd *cobra.Command, args []string) (names, command []string) {
	if at := cmd.ArgsLenAtDash(); at >= 0 {
		return args[:at], args[at:]
	}
	return args, nil
}

func splitList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func (a *program) newWorkspaceAddCommand() *cobra.Command {
	var noAgent, noTools bool
	cmd := &cobra.Command{
		Use:   "add <project> <name>",
		Short: "Add a workspace to a project",
		Long: `Add a workspace to a project. It starts with a shell, the editor nvim and the
Git tool lazygit as interactive processes if they are installed (unless
--no-tools), and, unless --no-agent, a Claude Code agent whose permission
prompts you answer. Add processes with londok process add.`,
		Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				w := app.NewWorkspace{Name: args[1], Shell: a.shell(), NoAgent: noAgent}
				if !noTools {
					w.Tools = svc.InstalledTools()
				}
				if err := svc.AddWorkspace(cmd.Context(), args[0], w); err != nil {
					return err
				}
				with := ""
				if len(w.Tools) > 0 {
					with = " with " + strings.Join(w.Tools, " and ")
				}
				a.done(cmd, "Added workspace %s/%s%s.", args[0], args[1], with)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&noAgent, "no-agent", false, "start without a Claude Code agent")
	cmd.Flags().BoolVar(&noTools, "no-tools", false, "do not add nvim and lazygit")
	return cmd
}

func (a *program) newWorkspaceRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <project> <workspace>",
		Short: "Remove a workspace (no files are touched)",
		Long: `Remove a workspace, with its processes and agents, from the config file. No
files are touched. A workspace used by open tasks is not removed.`,
		Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				if err := svc.RemoveWorkspace(cmd.Context(), args[0], args[1]); err != nil {
					return err
				}
				a.done(cmd, "Removed workspace %s/%s.", args[0], args[1])
				return nil
			})
		},
	}
}

// processFlags are the process settings a command can change; only the
// flags given change anything.
type processFlags struct {
	mode, dir, dependsOn, ready, readyTimeout, restart, name, script string
	env, unsetEnv                                                    []string
	autoStart, noColor                                               bool
}

func (f *processFlags) register(cmd *cobra.Command, edit bool) {
	fl := cmd.Flags()
	fl.StringVar(&f.mode, "mode", "managed", "managed (output shown by Londok) or interactive (you attach to it)")
	fl.StringVar(&f.dir, "dir", "", "working directory: relative to the project root, absolute, or ~/...")
	fl.StringArrayVar(&f.env, "env", nil, "set an environment variable, as KEY=VALUE (repeatable)")
	fl.BoolVar(&f.autoStart, "auto-start", false, "start with the workspace")
	fl.BoolVar(&f.noColor, "no-color", false, "do not ask the program for colored output")
	fl.StringVar(&f.dependsOn, "depends-on", "", `processes to start first, as "db,cache" ("" for none)`)
	fl.StringVar(&f.ready, "ready", "", `when it is ready: "port 5432", "http <url>", or "log <text>" ("" for none)`)
	fl.StringVar(&f.readyTimeout, "ready-timeout", "", "how long the ready check may take, such as 60s")
	fl.StringVar(&f.restart, "restart", "", "never, on-failure, or always (managed processes only)")
	if edit {
		fl.StringArrayVar(&f.unsetEnv, "unset-env", nil, "remove an environment variable (repeatable)")
		fl.StringVar(&f.name, "name", "", "rename the process")
	} else {
		fl.StringVar(&f.script, "script", "", "start from a script of the project (see londok process suggest)")
	}
}

// apply sets the changed flags on spec.
func (f *processFlags) apply(cmd *cobra.Command, spec *app.ProcessSpec) error {
	fl := cmd.Flags()
	if fl.Changed("mode") {
		switch domain.Mode(f.mode) {
		case domain.ModeManaged, domain.ModeInteractive:
			spec.Mode = domain.Mode(f.mode)
		default:
			return usageError{fmt.Errorf("--mode must be managed or interactive, not %q", f.mode)}
		}
	}
	if fl.Changed("dir") {
		spec.WorkingDir = f.dir
	}
	if err := applyEnv(cmd, &spec.Env, f.env, f.unsetEnv); err != nil {
		return err
	}
	if fl.Changed("auto-start") {
		spec.AutoStart = f.autoStart
	}
	if fl.Changed("no-color") {
		spec.NoColor = f.noColor
	}
	if fl.Changed("depends-on") {
		spec.DependsOn = splitList(f.dependsOn)
	}
	if fl.Changed("ready") {
		c, err := app.ParseReadyCheck(f.ready)
		if err != nil {
			return usageError{err}
		}
		spec.Ready = c
	}
	if fl.Changed("ready-timeout") {
		d, err := time.ParseDuration(f.readyTimeout)
		if err != nil || d <= 0 {
			return usageError{fmt.Errorf("--ready-timeout %q: expected a duration such as 60s", f.readyTimeout)}
		}
		if spec.Ready.IsZero() {
			return usageError{errors.New("--ready-timeout needs a ready check (--ready)")}
		}
		spec.Ready.Timeout = d
	}
	if fl.Changed("restart") {
		switch f.restart {
		case "never", "":
			spec.Restart = domain.RestartNever
		case string(domain.RestartOnFailure), string(domain.RestartAlways):
			spec.Restart = domain.RestartPolicy(f.restart)
		default:
			return usageError{fmt.Errorf("--restart must be never, on-failure, or always, not %q", f.restart)}
		}
	}
	return nil
}

// setCommand sets a process's command from the words after "--".
func setCommand(spec *app.ProcessSpec, words []string) {
	spec.Executable, spec.Args = words[0], slices.Clone(words[1:])
}

func describeProcess(spec app.ProcessSpec) string {
	return app.JoinCommand(append([]string{spec.Executable}, spec.Args...))
}

func (a *program) newProcessCommand() *cobra.Command {
	return newGroupCommand("process", "List, follow, and stop running processes; add, edit, and remove them",
		a.newProcessListCommand(), a.newProcessLogsCommand(), a.newProcessStopCommand(),
		a.newProcessAddCommand(), a.newProcessEditCommand(), a.newProcessRemoveCommand(), a.newProcessSuggestCommand())
}

func (a *program) newProcessAddCommand() *cobra.Command {
	var f processFlags
	cmd := &cobra.Command{
		Use:   "add <project> <workspace> [name] [flags] -- <command> [args...]",
		Short: "Add a process to a workspace",
		Long: `Add a process to a workspace. The command after -- runs directly, not through a
shell: its words are passed as they are. To use shell features such as && or
pipes, run a shell explicitly: -- bash -c "pnpm build && pnpm preview".

With --script, the process is made from one of the project's scripts (see
londok process suggest); the name defaults to the script's.`,
		Example: `  londok process add shop dev web --ready "log ready in" -- pnpm run dev --port 5007
  londok process add shop dev api --depends-on db --restart on-failure -- go run ./cmd/api
  londok process add shop dev --script test`,
		Args: usageArgs(cobra.MinimumNArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			names, command := dashArgs(cmd, args)
			if len(names) < 2 || len(names) > 3 {
				return usageError{errors.New("expected <project> <workspace> [name] before --")}
			}
			project, ws := names[0], names[1]
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				spec := app.ProcessSpec{Mode: domain.ModeManaged}
				if f.script != "" {
					i := slices.IndexFunc(svc.Suggestions(project, ws), func(s app.ProcessSuggestion) bool {
						// By process name, or by the script's own name ("test:watch").
						return s.Spec.Name == f.script || (len(s.Spec.Args) > 0 && s.Spec.Args[len(s.Spec.Args)-1] == f.script)
					})
					if i < 0 {
						return fmt.Errorf("no script %q to add in %s/%s (see londok process suggest %s %s)", f.script, project, ws, project, ws)
					}
					spec = svc.Suggestions(project, ws)[i].Spec
				}
				if len(names) == 3 {
					spec.Name = names[2]
				}
				if len(command) > 0 {
					setCommand(&spec, command)
				}
				switch {
				case spec.Name == "":
					return usageError{errors.New("give the process a name, or use --script")}
				case spec.Executable == "":
					return usageError{errors.New("give the command after --, or use --script")}
				}
				if err := f.apply(cmd, &spec); err != nil {
					return err
				}
				if hint := app.ShellHint(strings.Join(command, " ")); hint != "" && len(command) > 0 {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", hint)
				}
				if _, err := svc.SaveProcess(cmd.Context(), project, ws, "", spec); err != nil {
					return err
				}
				a.done(cmd, "Added process %s to %s/%s: %s", spec.Name, project, ws, describeProcess(spec))
				return nil
			})
		},
	}
	f.register(cmd, false)
	return cmd
}

func (a *program) newProcessEditCommand() *cobra.Command {
	var f processFlags
	cmd := &cobra.Command{
		Use:   "edit <project> <workspace> <process> [flags] [-- <command> [args...]]",
		Short: "Change a process",
		Long: `Change a process. Only what you give changes: flags for settings, and a new
command after --. Clear a list with an empty value, as in --depends-on "".

The process's entry in the config file is rewritten: comments above it are
kept, comments inside it are dropped.`,
		Example: `  londok process edit shop dev web --restart on-failure
  londok process edit shop dev web -- pnpm run dev --host`,
		Args: usageArgs(cobra.MinimumNArgs(3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			names, command := dashArgs(cmd, args)
			if len(names) != 3 {
				return usageError{errors.New("expected <project> <workspace> <process> before --")}
			}
			project, ws, name := names[0], names[1], names[2]
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				spec, comments, err := svc.Process(project, ws, name)
				if err != nil {
					return err
				}
				if len(command) > 0 {
					setCommand(&spec, command)
				}
				if cmd.Flags().Changed("name") {
					spec.Name = f.name
				}
				if err := f.apply(cmd, &spec); err != nil {
					return err
				}
				if comments {
					fmt.Fprintln(cmd.ErrOrStderr(), "note: the comments inside its entry were dropped")
				}
				if _, err := svc.SaveProcess(cmd.Context(), project, ws, name, spec); err != nil {
					return err
				}
				a.done(cmd, "Saved process %s in %s/%s: %s", spec.Name, project, ws, describeProcess(spec))
				return nil
			})
		},
	}
	f.register(cmd, true)
	return cmd
}

func (a *program) newProcessRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <project> <workspace> <process>",
		Short: "Remove a process (its logs are kept)",
		Args:  usageArgs(cobra.ExactArgs(3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				if err := svc.RemoveProcess(cmd.Context(), args[0], args[1], args[2]); err != nil {
					return err
				}
				a.done(cmd, "Removed process %s from %s/%s.", args[2], args[0], args[1])
				return nil
			})
		},
	}
}

func (a *program) newProcessSuggestCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "suggest <project> <workspace>",
		Short: "List processes found in the project's scripts",
		Long: `List processes found in the project's package.json scripts and Makefile
targets, leaving out commands the workspace already runs. Add one with
londok process add <project> <workspace> --script <name>.`,
		Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				list := svc.Suggestions(args[0], args[1])
				if len(list) == 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "No scripts to suggest for %s/%s.\n", args[0], args[1])
					return nil
				}
				tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
				fmt.Fprintln(tw, "NAME\tCOMMAND\tFROM")
				for _, s := range list {
					fmt.Fprintf(tw, "%s\t%s\t%s: %s\n", s.Spec.Name, describeProcess(s.Spec), s.Source, s.Detail)
				}
				return tw.Flush()
			})
		},
	}
}

// applyEnv applies --env and --unset-env to env, if either was given.
func applyEnv(cmd *cobra.Command, env *map[string]string, set, unset []string) error {
	fl := cmd.Flags()
	if !fl.Changed("env") && !fl.Changed("unset-env") {
		return nil
	}
	out := maps.Clone(*env)
	if out == nil {
		out = map[string]string{}
	}
	for _, kv := range set {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return usageError{fmt.Errorf("--env %q: expected KEY=VALUE", kv)}
		}
		out[k] = v
	}
	for _, k := range unset {
		delete(out, k)
	}
	*env = out
	return nil
}

// agentFlags are the agent settings a command can change.
type agentFlags struct {
	provider, permission, tools, model, dir, name, providerAgent string
	env, unsetEnv                                                []string
	budget                                                       float64
	headless, autoStart, yes                                     bool
}

func (f *agentFlags) register(cmd *cobra.Command, edit bool) {
	fl := cmd.Flags()
	fl.StringVar(&f.provider, "provider", "claude", "agent provider: claude or opencode")
	fl.StringVar(&f.providerAgent, "provider-agent", "", "opencode only: its agent to run as, such as plan (default: build)")
	fl.BoolVar(&f.headless, "headless", false, "work on one task without a terminal (--headless=false: interactive)")
	fl.StringVar(&f.permission, "permission-mode", "", "claude: manual, plan, dontAsk, acceptEdits, or auto; opencode: ask (default: the provider's most cautious)")
	fl.StringVar(&f.tools, "tools", "", `tools allowed without asking: claude "Read,Grep,Bash(git status:*)", opencode "edit,bash(git status*)" ("" for none)`)
	fl.Float64Var(&f.budget, "budget", 0, "claude headless only: the most a session may spend, in US dollars (new headless agents: 1.00)")
	fl.StringVar(&f.model, "model", "", `model (claude default: the provider's; opencode: required, as "provider/model")`)
	fl.StringVar(&f.dir, "dir", "", "working directory: relative to the project root, absolute, or ~/...")
	fl.StringArrayVar(&f.env, "env", nil, "set an environment variable, as KEY=VALUE (repeatable), such as CLAUDE_CONFIG_DIR=/home/me/.claude-personal")
	fl.BoolVar(&f.autoStart, "auto-start", false, "interactive only: start with the workspace")
	fl.BoolVar(&f.yes, "yes", false, "confirm settings that let the agent do more without asking")
	if edit {
		fl.StringArrayVar(&f.unsetEnv, "unset-env", nil, "remove an environment variable (repeatable)")
		fl.StringVar(&f.name, "name", "", "rename the agent")
	}
}

// defaultHeadlessBudget is a new headless agent's spending cap, as in the
// TUI's agent form.
const defaultHeadlessBudget = 1.00

func (f *agentFlags) apply(cmd *cobra.Command, svc *app.ProjectService, spec *app.AgentSpec, isNew bool) error {
	fl := cmd.Flags()
	providerChanged := isNew || (fl.Changed("provider") && f.provider != spec.Provider)
	if providerChanged {
		spec.Provider = f.provider
	}
	info := svc.AgentProviderInfo(spec.Provider)
	if providerChanged {
		// Permission modes, tools, and agents are the provider's own.
		spec.PermissionMode = info.DefaultPermissionMode()
		if info.DefaultAgent == "" {
			spec.ProviderAgent = ""
		}
	}
	if fl.Changed("headless") {
		if f.headless {
			spec.Mode = domain.ModeHeadless
			spec.AutoStart = false
		} else {
			spec.Mode = domain.ModeInteractive
			spec.MaxBudgetUSD = 0
		}
	}
	if fl.Changed("permission-mode") {
		spec.PermissionMode = f.permission
	}
	if fl.Changed("provider-agent") {
		spec.ProviderAgent = f.providerAgent
	}
	if fl.Changed("tools") {
		spec.AllowedTools = splitList(f.tools)
	}
	if fl.Changed("budget") {
		if f.budget < 0 {
			return usageError{errors.New("--budget must not be negative")}
		}
		spec.MaxBudgetUSD = f.budget
	} else if isNew && spec.Mode == domain.ModeHeadless && info.Budget {
		spec.MaxBudgetUSD = defaultHeadlessBudget
	}
	if fl.Changed("model") {
		spec.Model = f.model
	}
	if fl.Changed("dir") {
		spec.WorkingDir = f.dir
	}
	if err := applyEnv(cmd, &spec.Env, f.env, f.unsetEnv); err != nil {
		return err
	}
	if fl.Changed("auto-start") {
		spec.AutoStart = f.autoStart
	}
	if fl.Changed("name") {
		spec.Name = f.name
	}
	return nil
}

// confirmPrompt asks a yes-or-no question on the terminal. It is a variable
// so tests can answer.
var confirmPrompt = func(out io.Writer, question string) (bool, error) {
	if !term.IsTerminal(os.Stdin.Fd()) {
		return false, errNotInteractive
	}
	fmt.Fprintf(out, "%s [y/N] ", question)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return false, err
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

var errNotInteractive = errors.New("not a terminal")

// confirmRisks prints what spec lets the agent do without asking, and asks
// to confirm the risks that need it and were not there before.
func confirmRisks(cmd *cobra.Command, svc *app.ProjectService, before, spec app.AgentSpec, hadBefore, yes bool) error {
	errOut := cmd.ErrOrStderr()
	var old []string
	if hadBefore {
		for _, r := range svc.AgentRisks(before) {
			old = append(old, r.Message)
		}
	}
	var added []string
	for _, r := range svc.AgentRisks(spec) {
		fmt.Fprintf(errOut, "warning: %s\n", r.Message)
		if r.Confirm && !slices.Contains(old, r.Message) {
			added = append(added, r.Message)
		}
	}
	if len(added) == 0 || yes {
		return nil
	}
	ok, err := confirmPrompt(errOut, "This lets the agent do more without asking you. Save anyway?")
	switch {
	case errors.Is(err, errNotInteractive):
		return errors.New("this lets the agent do more without asking you; pass --yes to confirm")
	case err != nil:
		return err
	case !ok:
		return errors.New("not saved")
	}
	return nil
}

func (a *program) newAgentCommand() *cobra.Command {
	return newGroupCommand("agent", "Add, edit, and remove agents", a.newAgentAddCommand(), a.newAgentEditCommand(), a.newAgentRemoveCommand(),
		a.newAgentConversationsCommand())
}

// formatSize is a size in bytes, rounded for reading.
func formatSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}

func (a *program) newAgentConversationsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "conversations <project> <workspace> <agent>",
		Short: "List the earlier conversations an agent can resume",
		Long: `List the agent provider's earlier conversations in the agent's working
directory, newest first, whoever started them. Resume one from the TUI: r in
the Agents pane (ADR-030).`,
		Args: usageArgs(cobra.ExactArgs(3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				list, err := svc.Conversations(cmd.Context(), args[0], args[1], args[2])
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if len(list) == 0 {
					fmt.Fprintf(out, "No earlier conversations for %s in %s/%s.\n", args[2], args[0], args[1])
					return nil
				}
				tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tUPDATED\tSIZE\tTITLE")
				for _, c := range list {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.ID, c.UpdatedAt.Local().Format("2006-01-02 15:04"), formatSize(c.Size), c.Title)
				}
				return tw.Flush()
			})
		},
	}
}

func (a *program) newAgentAddCommand() *cobra.Command {
	var f agentFlags
	cmd := &cobra.Command{
		Use:   "add <project> <workspace> <name>",
		Short: "Add an agent to a workspace",
		Long: `Add an agent to a workspace. New agents ask before every action that needs
permission (Claude Code's manual, opencode's ask), and no tools are allowed in
advance. Settings that let the agent do more without asking (acceptEdits,
auto, unrestricted Bash or bash) are confirmed: on a terminal you are asked,
and scripts must pass --yes. Modes that skip all permission checks are never
allowed.`,
		Example: `  londok agent add shop dev reviewer --permission-mode plan
  londok agent add shop dev fixer --headless --tools Read,Grep,Edit --budget 0.50
  londok agent add shop dev oc --provider opencode --model opencode/deepseek-v4.1-flash-free --provider-agent plan`,
		Args: usageArgs(cobra.ExactArgs(3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				spec := app.AgentSpec{Name: args[2], Mode: domain.ModeInteractive}
				if err := f.apply(cmd, svc, &spec, true); err != nil {
					return err
				}
				if err := confirmRisks(cmd, svc, app.AgentSpec{}, spec, false, f.yes); err != nil {
					return err
				}
				if _, err := svc.SaveAgent(cmd.Context(), args[0], args[1], "", spec); err != nil {
					return err
				}
				a.done(cmd, "Added agent %s to %s/%s (%s, permission mode %s).", spec.Name, args[0], args[1], spec.Mode, spec.PermissionMode)
				return nil
			})
		},
	}
	f.register(cmd, false)
	return cmd
}

func (a *program) newAgentEditCommand() *cobra.Command {
	var f agentFlags
	cmd := &cobra.Command{
		Use:   "edit <project> <workspace> <agent>",
		Short: "Change an agent",
		Long: `Change an agent. Only the flags you give change anything. Settings that let the
agent do more without asking than before are confirmed, as for agent add.`,
		Example: `  londok agent edit shop dev fixer --budget 2
  londok agent edit shop dev claude --permission-mode acceptEdits --yes`,
		Args: usageArgs(cobra.ExactArgs(3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				before, comments, err := svc.Agent(args[0], args[1], args[2])
				if err != nil {
					return err
				}
				spec := before
				spec.AllowedTools = slices.Clone(before.AllowedTools)
				if err := f.apply(cmd, svc, &spec, false); err != nil {
					return err
				}
				if err := confirmRisks(cmd, svc, before, spec, true, f.yes); err != nil {
					return err
				}
				if comments {
					fmt.Fprintln(cmd.ErrOrStderr(), "note: the comments inside its entry were dropped")
				}
				if _, err := svc.SaveAgent(cmd.Context(), args[0], args[1], args[2], spec); err != nil {
					return err
				}
				budget := ""
				if spec.MaxBudgetUSD > 0 {
					budget = ", budget $" + strconv.FormatFloat(spec.MaxBudgetUSD, 'f', -1, 64)
				}
				a.done(cmd, "Saved agent %s in %s/%s (%s, permission mode %s%s).", spec.Name, args[0], args[1], spec.Mode, spec.PermissionMode, budget)
				return nil
			})
		},
	}
	f.register(cmd, true)
	return cmd
}

func (a *program) newAgentRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <project> <workspace> <agent>",
		Short: "Remove an agent (its session history is kept)",
		Args:  usageArgs(cobra.ExactArgs(3)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withProjects(cmd, func(svc *app.ProjectService, _ *config.Config) error {
				if err := svc.RemoveAgent(cmd.Context(), args[0], args[1], args[2]); err != nil {
					return err
				}
				a.done(cmd, "Removed agent %s from %s/%s.", args[2], args[0], args[1])
				return nil
			})
		},
	}
}
