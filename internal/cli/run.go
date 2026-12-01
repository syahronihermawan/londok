package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/syahronihermawan/londok/internal/agent"
	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/config"
	"github.com/syahronihermawan/londok/internal/daemon"
	"github.com/syahronihermawan/londok/internal/detect"
	"github.com/syahronihermawan/londok/internal/domain"
	"github.com/syahronihermawan/londok/internal/git"
	"github.com/syahronihermawan/londok/internal/procstat"
	"github.com/syahronihermawan/londok/internal/storage/sqlite"
	"github.com/syahronihermawan/londok/internal/supervisor"
	"github.com/syahronihermawan/londok/internal/tui"
)

// shutdownTimeout bounds the final cleanup. It exceeds the supervisor's stop
// grace period plus its kill wait.
const shutdownTimeout = 30 * time.Second

func (a *program) newWorkspaceStartCommand() *cobra.Command {
	var detach bool
	cmd := &cobra.Command{
		Use:   "start <project> <workspace>",
		Short: "Start a workspace and follow it in the foreground",
		Long: `Start every auto_start process of a workspace, through the Londok daemon,
and stream their output. Interactive processes are skipped: type into them or
attach to them from the TUI instead.

In the foreground, press Ctrl-C to stop the processes (SIGTERM, then SIGKILL
after 10 seconds), or press Ctrl-C twice to kill them immediately. With
--detach, the command returns once they started and the daemon keeps them
running; stop them with 'londok workspace stop'.

If any process fails to start or exits with an error within the first second,
the processes already started are stopped again.

Output is also written to log files under $XDG_STATE_HOME/londok/logs
(default ~/.local/state/londok/logs).`,
		Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runWorkspace(cmd, args[0], args[1], detach)
		},
	}
	cmd.Flags().BoolVar(&detach, "detach", false, "leave the processes running in the daemon and return")
	return cmd
}

// newService wires a supervisor that logs under the state directory, and
// agent providers whose hooks call back into this executable.
func (a *program) newService(cfg *config.Config, sessions app.AgentSessionStore) (*app.WorkspaceService, error) {
	stateDir, err := config.StateDir(a.getenv, a.homeDir)
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate londok executable for agent hooks: %w", err)
	}
	sup := supervisor.New(supervisor.Options{LogDir: filepath.Join(stateDir, "logs")})
	return app.NewWorkspaceService(cfg.Projects, sup, app.Options{
		Providers:   agent.Providers(),
		AgentDir:    filepath.Join(stateDir, "agents"),
		HookCommand: []string{exe, "internal", "agent-hook"},
		Sessions:    sessions,
	}), nil
}

// runTUI opens the TUI on the daemon for the configuration, starting the
// daemon if needed. Processes keep running in the daemon after the TUI
// exits, unless the user stops them when quitting.
func (a *program) runTUI(ctx context.Context, in, out *os.File) error {
	path, err := a.configPath()
	if err != nil {
		return err
	}
	cfg, err := config.Load(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// First run: start empty; adding a project creates the file.
		cfg = &config.Config{Path: path, Version: config.SupportedVersion,
			Orchestration: config.Orchestration{MaxAgents: config.DefaultMaxAgents}, UI: config.DefaultUI}
	case err != nil:
		return fmt.Errorf("%w\nRun 'londok doctor' to check your setup", err)
	}
	svc, err := a.connect(ctx, cfg.Path)
	if err != nil {
		return err
	}
	defer svc.Close()
	sock, err := a.socketPath(cfg.Path)
	if err != nil {
		return err
	}
	runLock := sock + ".run.lock"
	// The TUI still works without the task database; the Tasks view then
	// explains the problem. Agent sessions are recorded by the daemon.
	var tasks tui.Tasks
	dataDir, storeErr := config.DataDir(a.getenv, a.homeDir)
	var store *sqlite.Store
	if storeErr == nil {
		store, storeErr = sqlite.Open(ctx, filepath.Join(dataDir, DatabaseFile))
	}
	if storeErr == nil {
		defer store.Close()
	}
	var orch tui.Orchestrator
	var layouts tui.Layouts
	var layoutStore app.LayoutStore
	var ts *app.TaskService
	var taskStore app.TaskStore // a nil *sqlite.Store must not become a non-nil interface
	if storeErr == nil {
		ts = app.NewTaskService(store, cfg.Projects, svc, app.TaskOptions{Git: git.Git{}})
		tasks, taskStore = ts, store
		layouts, layoutStore = store, store
		orch = &guardedOrchestrator{Orchestrator: app.NewOrchestrator(ts, svc, cfg.Orchestration.MaxAgents), path: runLock}
	}
	projects := app.NewProjectService(cfg.Projects, a.configFile(cfg.Path), taskStore,
		app.ProjectOptions{HomeDir: a.homeDir, Workspaces: svc, Tasks: ts, Suggest: detect.Scripts, Providers: agent.Providers(), Layouts: layoutStore})
	workDir, _ := os.Getwd()
	var notice string
	if in, err := svc.Info(); err == nil && len(in.Orphans) > 0 {
		notice = fmt.Sprintf("%d processes were left running by a Londok daemon that ended (%s, pid %d, …); stop them with: londok process stop --orphans",
			len(in.Orphans), in.Orphans[0].ID, in.Orphans[0].PID)
	}
	return tui.Run(ctx, svc, tui.Options{
		Projects: cfg.Projects, Tasks: tasks, TasksErr: storeErr, Orchestrator: orch,
		ProjectManager: projects, ConfigPath: cfg.Path, WorkDir: workDir, Shell: a.shell(),
		Sampler: procstat.New(), GitInfo: gitInfo,
		Theme: cfg.UI.Theme, Mouse: cfg.UI.Mouse, Notify: cfg.UI.Notify, Notifier: newDesktopNotifier(),
		Notice: notice, Layouts: layouts, TrueColor: trueColor(a.getenv("COLORTERM")),
	}, in, out)
}

func (a *program) runWorkspace(cmd *cobra.Command, project, workspace string, detach bool) error {
	ctx := cmd.Context()
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()

	cfg, err := a.loadConfig()
	if err != nil {
		return err
	}
	svc, err := a.connect(ctx, cfg.Path)
	if err != nil {
		return err
	}
	defer svc.Close()

	// Subscribe before starting so no output is missed. The printer is the
	// only writer to out until it finishes; this goroutine writes to errOut.
	sub := svc.Subscribe(4096)
	changed := make(chan struct{}, 1)
	printed := make(chan struct{})
	go func() {
		defer close(printed)
		printEvents(out, sub.Events(), prefixWidth(cfg, project, workspace), changed)
	}()
	// Stops following; the processes were stopped already, or are left to
	// the daemon.
	shutdown := func() error {
		sub.Close()
		<-printed
		return nil
	}

	res, err := svc.StartWorkspace(ctx, project, workspace, app.StartOptions{SkipInteractive: true})
	for _, name := range res.SkippedInteractive {
		fmt.Fprintf(errOut, "londok: skipped %s: interactive processes and agents need the TUI (run londok without arguments)\n", name)
	}
	if err != nil {
		if serr := shutdown(); serr != nil {
			fmt.Fprintf(errOut, "londok: cleanup: %v\n", serr)
		}
		return err
	}
	for _, p := range res.Problems {
		fmt.Fprintf(errOut, "londok: %s: %v\n", p.Process, p.Err)
	}
	if len(res.Started) == 0 {
		fmt.Fprintf(errOut, "londok: nothing to start in %s/%s (no process has auto_start enabled)\n", project, workspace)
		return shutdown()
	}
	if detach {
		shutdown()
		fmt.Fprintf(errOut, "londok: %s/%s started; the Londok daemon keeps it running. Stop it with: londok workspace stop %s %s\n", project, workspace, project, workspace)
		return nil
	}
	fmt.Fprintf(errOut, "londok: %s/%s started; press Ctrl-C to stop\n", project, workspace)

	if waitForExitOrInterrupt(ctx, svc, res.Started, changed) {
		stopWorkspace(ctx, errOut, svc, project, workspace)
	}
	if err := shutdown(); err != nil {
		fmt.Fprintf(errOut, "londok: cleanup: %v\n", err)
		return errReported
	}

	failed := false
	for _, st := range latestRuns(svc, res.Started) {
		if st.State != domain.StateExited {
			failed = true
		}
	}
	if failed {
		fmt.Fprintln(errOut, "londok: one or more processes failed")
		return errReported
	}
	return nil
}

// waitForExitOrInterrupt waits until every started run has finished or ctx is
// cancelled, reporting whether it was cancelled.
func waitForExitOrInterrupt(ctx context.Context, svc *daemon.Client, ids []domain.ProcessID, changed <-chan struct{}) bool {
	for {
		running := false
		for _, st := range latestRuns(svc, ids) {
			// A process being restarted is still part of the workspace.
			rt := svc.Runtime()[st.Project+"/"+st.Workspace+"/"+st.Process]
			if !st.State.Terminal() || !rt.RestartAt.IsZero() {
				running = true
				break
			}
		}
		if !running {
			return false
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return true
		}
	}
}

// stopWorkspace stops the workspace gracefully, escalating to an immediate
// kill if another interrupt arrives. The first interrupt was consumed by the
// context, so listening starts now.
func stopWorkspace(ctx context.Context, errOut io.Writer, svc *daemon.Client, project, workspace string) {
	fmt.Fprintln(errOut, "\nlondok: stopping; press Ctrl-C again to kill immediately")
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	stopCtx := context.WithoutCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := svc.StopWorkspace(stopCtx, project, workspace, app.StopOptions{})
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-sigs:
		fmt.Fprintln(errOut, "londok: killing")
		if _, kerr := svc.StopWorkspace(stopCtx, project, workspace, app.StopOptions{Force: true}); kerr != nil {
			fmt.Fprintf(errOut, "londok: %v\n", kerr)
		}
		err = <-done
	}
	if err != nil {
		fmt.Fprintf(errOut, "londok: %v\n", err)
	}
}

const londokPrefix = "londok"

// printEvents writes process output and state changes as prefixed lines
// until events is closed, signalling changed after each state change.
func printEvents(w io.Writer, events <-chan domain.ProcessEvent, width int, changed chan<- struct{}) {
	names := map[domain.ProcessID]string{}
	notify := func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	for ev := range events {
		switch ev.Type {
		case domain.EventState:
			names[ev.ID] = ev.Status.Process
			if msg := describeState(ev.Status); msg != "" {
				fmt.Fprintf(w, "%-*s | %s: %s\n", width, londokPrefix, ev.Status.Process, msg)
			}
			notify()
		case domain.EventOutput:
			name, ok := names[ev.ID]
			if !ok {
				name = string(ev.ID)
			}
			fmt.Fprintf(w, "%-*s | %s\n", width, name, outputText(w, ev.Line.Text))
		case domain.EventLagged:
			fmt.Fprintf(w, "%-*s | %d events dropped; full output is in the log files\n", width, londokPrefix, ev.Dropped)
			notify()
		}
	}
}

func describeState(st domain.ProcessStatus) string {
	switch st.State {
	case domain.StateRunning:
		msg := fmt.Sprintf("running (pid %d)", st.PID)
		if st.LogPath != "" {
			msg += ", log " + st.LogPath
		}
		if st.LogErr != "" {
			msg += ", log file unavailable: " + st.LogErr
		}
		return msg
	case domain.StateStopping:
		return "stopping"
	case domain.StateExited, domain.StateFailed:
		return fmt.Sprintf("%s (%s)", st.State, app.DescribeExit(st))
	case domain.StateUnknown:
		return "state unknown: " + st.Err
	default:
		return ""
	}
}

func prefixWidth(cfg *config.Config, project, workspace string) int {
	width := len(londokPrefix)
	if p, ok := cfg.Project(project); ok {
		if ws, ok := p.Workspace(workspace); ok {
			for _, def := range ws.Processes {
				width = max(width, len(def.Name))
			}
		}
	}
	return width
}

// outputText keeps the colors in process output for a terminal and removes
// them, with any other escape sequences, for files and pipes.
func outputText(w io.Writer, text string) string {
	if f, ok := w.(*os.File); ok && term.IsTerminal(f.Fd()) {
		return text
	}
	return ansi.Strip(text)
}

// trueColor reports whether COLORTERM says the terminal shows 24-bit color,
// the common signal terminals (and tmux with RGB) set.
func trueColor(colorterm string) bool {
	return colorterm == "truecolor" || colorterm == "24bit"
}

// gitInfo reads a project directory's branch and number of changed files.
func gitInfo(ctx context.Context, dir string) (string, int, error) {
	g := git.Git{}
	branch, err := g.CurrentBranch(ctx, dir)
	if err != nil {
		return "", 0, err
	}
	changes, err := g.Changes(ctx, dir)
	if err != nil {
		return "", 0, err
	}
	return branch, len(changes), nil
}

// latestRuns returns the latest run of each process the given runs belong
// to, since a process restarted automatically has newer runs.
func latestRuns(svc *daemon.Client, ids []domain.ProcessID) []domain.ProcessStatus {
	var out []domain.ProcessStatus
	for _, id := range ids {
		st, err := svc.Status(id)
		if err != nil {
			continue
		}
		if latest, ok := svc.LatestRun(st.Project, st.Workspace, st.Process); ok {
			st = latest
		}
		out = append(out, st)
	}
	return out
}
