package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/helloEmsah/devdock/internal/app"
	"github.com/helloEmsah/devdock/internal/config"
	"github.com/helloEmsah/devdock/internal/daemon"
	"github.com/helloEmsah/devdock/internal/storage/sqlite"
)

const (
	// daemonStartWait bounds waiting for a daemon just started to answer.
	daemonStartWait = 5 * time.Second
	// daemonIdle is how long a daemon with no process and no client waits
	// before exiting. DEVDOCK_DAEMON_IDLE overrides it (for tests).
	daemonIdle = time.Minute
	// daemonLog is the daemon's output, in the state directory.
	daemonLog = "daemon.log"
)

func currentVersion() string {
	info, _ := debug.ReadBuildInfo()
	return versionString(version, info)
}

// socketPath is where the daemon for the configuration at cfgPath listens.
func (a *program) socketPath(cfgPath string) (string, error) {
	dir, err := config.RuntimeDir(a.getenv, a.homeDir)
	if err != nil {
		return "", err
	}
	abs, err := filepath.Abs(cfgPath)
	if err != nil {
		return "", err
	}
	return daemon.SocketPath(dir, abs), nil
}

// dialDaemon connects to a running daemon for the configuration without
// starting one; it returns daemon.ErrNoDaemon if none runs.
func (a *program) dialDaemon(cfgPath string) (*daemon.Client, error) {
	sock, err := a.socketPath(cfgPath)
	if err != nil {
		return nil, err
	}
	return daemon.Dial(sock, currentVersion())
}

// connect connects to the daemon for the configuration, starting it if
// none runs.
func (a *program) connect(ctx context.Context, cfgPath string) (*daemon.Client, error) {
	c, err := a.dialDaemon(cfgPath)
	if !errors.Is(err, daemon.ErrNoDaemon) {
		return c, err
	}
	logPath, err := a.spawnDaemon(cfgPath)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(daemonStartWait)
	for {
		c, err := a.dialDaemon(cfgPath)
		if !errors.Is(err, daemon.ErrNoDaemon) {
			return c, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the DevDock daemon did not start; see %s", logPath)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// spawnDaemon starts `devdock daemon run` in a session of its own, so it
// outlives this process and its terminal, with its output in the log.
func (a *program) spawnDaemon(cfgPath string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate devdock to start its daemon: %w", err)
	}
	stateDir, err := config.StateDir(a.getenv, a.homeDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return "", err
	}
	logPath := filepath.Join(stateDir, daemonLog)
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("open the daemon's log: %w", err)
	}
	defer log.Close()
	abs, err := filepath.Abs(cfgPath)
	if err != nil {
		return "", err
	}
	cmd := exec.Command(exe, "--config", abs, "daemon", "run")
	cmd.Dir = "/"
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start the DevDock daemon: %w", err)
	}
	// Reaped if it exits while this process runs; otherwise it outlives us.
	go cmd.Wait()
	return logPath, nil
}

func (a *program) newDaemonCommand() *cobra.Command {
	run := &cobra.Command{
		Use:   "run",
		Short: "Run the daemon in the foreground (DevDock starts it when needed)",
		Long: `Run the DevDock daemon, which owns the processes and agent sessions of one
configuration so they keep running when the TUI is closed. The TUI and the
commands that need it start it on their own; it exits after a minute with
nothing running and no client connected.`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error { return a.runDaemon(cmd.Context()) },
	}
	status := &cobra.Command{
		Use:   "status",
		Short: "Show whether a daemon runs for the configuration",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			path, err := a.configPath()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			c, err := a.dialDaemon(path)
			if errors.Is(err, daemon.ErrNoDaemon) {
				fmt.Fprintf(out, "No DevDock daemon is running for %s.\n", path)
				a.printOrphans(out, a.leftRunning(path))
				return nil
			} else if err != nil {
				return err
			}
			defer c.Close()
			in, err := c.Info()
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "The DevDock daemon (pid %d) serves %s\nversion: %s\n", in.PID, in.Config, in.Version)
			fmt.Fprintf(out, "%d processes running, %d clients connected (including this one)\n", in.Running, in.Clients)
			if in.Version != currentVersion() {
				fmt.Fprintf(out, "This devdock is %s; run 'devdock daemon restart' to use it.\n", currentVersion())
			}
			a.printOrphans(out, in.Orphans)
			return nil
		},
	}
	var yes bool
	stop := &cobra.Command{
		Use:   "stop",
		Short: "Stop the daemon and every process it runs",
		Args:  usageArgs(cobra.NoArgs),
		RunE:  func(cmd *cobra.Command, _ []string) error { return a.stopDaemon(cmd, yes) },
	}
	stop.Flags().BoolVar(&yes, "yes", false, "do not ask before stopping running processes")
	var yesRestart bool
	restart := &cobra.Command{
		Use:   "restart",
		Short: "Stop the daemon and every process it runs, then start it again",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.stopDaemon(cmd, yesRestart); err != nil {
				return err
			}
			path, err := a.configPath()
			if err != nil {
				return err
			}
			c, err := a.connect(cmd.Context(), path)
			if err != nil {
				return err
			}
			c.Close()
			fmt.Fprintln(cmd.OutOrStdout(), "Started the DevDock daemon.")
			return nil
		},
	}
	restart.Flags().BoolVar(&yesRestart, "yes", false, "do not ask before stopping running processes")
	return newGroupCommand("daemon", "Run, inspect, or stop the DevDock daemon", run, status, stop, restart)
}

// stopDaemon stops the daemon, asking first when processes run.
func (a *program) stopDaemon(cmd *cobra.Command, yes bool) error {
	path, err := a.configPath()
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	c, err := a.dialDaemon(path)
	var mismatch *daemon.MismatchError
	switch {
	case errors.Is(err, daemon.ErrNoDaemon):
		fmt.Fprintf(out, "No DevDock daemon is running for %s.\n", path)
		return nil
	case errors.As(err, &mismatch):
		return a.stopOtherDaemon(cmd, path, mismatch, yes)
	case err != nil:
		return err
	}
	defer c.Close()
	in, err := c.Info()
	if err != nil {
		return err
	}
	if in.Running > 0 && !yes {
		ok, err := confirmPrompt(cmd.ErrOrStderr(), fmt.Sprintf("Stop the daemon and its %d running processes?", in.Running))
		switch {
		case errors.Is(err, errNotInteractive):
			return fmt.Errorf("%d processes are running; pass --yes to stop them", in.Running)
		case err != nil:
			return err
		case !ok:
			return errors.New("not stopped")
		}
	}
	if err := c.StopDaemon(); err != nil {
		return err
	}
	if err := waitDaemonExit(in.PID); err != nil {
		return err
	}
	fmt.Fprintln(out, "Stopped the DevDock daemon.")
	return nil
}

// stopOtherDaemon stops a daemon that speaks another protocol version, so
// cannot be asked what it runs: by SIGTERM, which it handles as daemon stop
// (its processes are stopped first). Its PID comes from the socket.
func (a *program) stopOtherDaemon(cmd *cobra.Command, path string, mismatch *daemon.MismatchError, yes bool) error {
	sock, err := a.socketPath(path)
	if err != nil {
		return err
	}
	pid, err := daemon.PeerPID(sock)
	if err != nil {
		return fmt.Errorf("%v: %w", mismatch, err)
	}
	if !yes {
		ok, err := confirmPrompt(cmd.ErrOrStderr(), fmt.Sprintf(
			"The DevDock daemon (pid %d) is from another version (%s), so this one cannot see what it runs. Stop it and every process it runs?",
			pid, mismatch.DaemonVersion))
		switch {
		case errors.Is(err, errNotInteractive):
			return fmt.Errorf("the DevDock daemon (pid %d) is from another version (%s); pass --yes to stop it and every process it runs", pid, mismatch.DaemonVersion)
		case err != nil:
			return err
		case !ok:
			return errors.New("not stopped")
		}
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop the DevDock daemon (pid %d): %w", pid, err)
	}
	if err := waitDaemonExit(pid); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Stopped the DevDock daemon of another version (%s).\n", mismatch.DaemonVersion)
	return nil
}

// waitDaemonExit waits for a stopping daemon to exit: the socket goes away
// first, the process once its processes are stopped.
func waitDaemonExit(pid int) error {
	deadline := time.Now().Add(shutdownTimeout + 5*time.Second)
	for {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the DevDock daemon (pid %d) did not stop", pid)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// runDaemon serves the configuration's processes until stopped, signalled,
// or idle.
func (a *program) runDaemon(ctx context.Context) error {
	path, err := a.configPath()
	if err != nil {
		return err
	}
	load := func() (*config.Config, error) {
		cfg, err := config.Load(path)
		if errors.Is(err, fs.ErrNotExist) {
			// No configuration yet: the TUI creates it when a project is added.
			return &config.Config{Path: path}, nil
		}
		return cfg, err
	}
	cfg, err := load()
	if err != nil {
		return err
	}
	sock, err := a.socketPath(path)
	if err != nil {
		return err
	}
	l, err := daemon.Listen(sock)
	if err != nil {
		return err
	}
	defer l.Close()

	var sessions app.AgentSessionStore
	if dataDir, err := config.DataDir(a.getenv, a.homeDir); err == nil {
		if store, err := sqlite.Open(ctx, filepath.Join(dataDir, DatabaseFile)); err == nil {
			defer store.Close()
			sessions = store
		} else {
			fmt.Fprintf(os.Stderr, "devdock daemon: task database unavailable, agent sessions are not recorded: %v\n", err)
		}
	}
	svc, err := a.newService(cfg, sessions)
	if err != nil {
		return err
	}
	registryPath, err := a.registryPath(path)
	if err != nil {
		return err
	}
	registry, err := daemon.OpenRegistry(ctx, registryPath, sessions)
	if err != nil {
		fmt.Fprintf(os.Stderr, "devdock daemon: run registry: %v\n", err)
	}
	for _, o := range registry.Orphans() {
		fmt.Fprintf(os.Stderr, "devdock daemon: %s (pid %d) was left running by a daemon that ended\n", o.ID, o.PID)
	}

	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGHUP, os.Interrupt)
	defer cancel()
	go registry.Follow(ctx, svc)
	server := &daemon.Server{WS: svc, Version: currentVersion(), Config: path, Stop: cancel, Registry: registry,
		Reload: func() error {
			cfg, err := load()
			if err != nil {
				return err
			}
			svc.SetProjects(cfg.Projects)
			return nil
		}}
	idle := daemonIdle
	if d, err := time.ParseDuration(a.getenv("DEVDOCK_DAEMON_IDLE")); err == nil && d > 0 {
		idle = d
	}
	go func() {
		tick := time.NewTicker(min(idle/4, time.Second))
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if server.Idle() >= idle {
					cancel()
					return
				}
			}
		}
	}()
	fmt.Fprintf(os.Stderr, "devdock daemon %s (pid %d) serving %s on %s\n", server.Version, os.Getpid(), path, sock)
	serveErr := server.Serve(ctx, l)
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer scancel()
	err = errors.Join(serveErr, svc.Shutdown(sctx))
	registry.Record(svc.Processes(), nil) // what could not be stopped stays recorded
	return err
}

// registryPath is where the daemon for the configuration records its runs.
func (a *program) registryPath(cfgPath string) (string, error) {
	sock, err := a.socketPath(cfgPath)
	if err != nil {
		return "", err
	}
	stateDir, err := config.StateDir(a.getenv, a.homeDir)
	if err != nil {
		return "", err
	}
	return daemon.RegistryPath(stateDir, sock), nil
}

// guardedOrchestrator allows one multi-agent run at a time among the TUIs
// of a configuration, with a lock next to the daemon's socket. The lock is
// released when the run is paused, or when the TUI holding it exits.
type guardedOrchestrator struct {
	*app.Orchestrator
	path string
	lock *os.File
}

func (g *guardedOrchestrator) BeginRun() error {
	if g.lock != nil {
		return nil
	}
	f, err := os.OpenFile(g.path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("lock the multi-agent run: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return errors.New("a multi-agent run is going on in another DevDock for this configuration; pause it there first")
		}
		return fmt.Errorf("lock the multi-agent run: %w", err)
	}
	g.lock = f
	return nil
}

func (g *guardedOrchestrator) EndRun() {
	if g.lock != nil {
		g.lock.Close()
		g.lock = nil
	}
}
