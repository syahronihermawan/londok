package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/daemon"
	"github.com/syahronihermawan/londok/internal/domain"
)

// Commands about what runs, answered by the daemon for the configuration
// (ADR-026). They never start a daemon: with none, nothing runs.

// withDaemon runs f with a client of the running daemon; without one it
// reports that nothing runs and returns nil, unless f must have one.
func (a *program) withDaemon(cmd *cobra.Command, f func(c *daemon.Client) error) error {
	path, err := a.configPath()
	if err != nil {
		return err
	}
	c, err := a.dialDaemon(path)
	if errors.Is(err, daemon.ErrNoDaemon) {
		out := cmd.OutOrStdout()
		fmt.Fprintln(out, "Nothing is running: no Londok daemon runs for this configuration.")
		a.printOrphans(out, a.leftRunning(path))
		return nil
	} else if err != nil {
		return err
	}
	defer c.Close()
	return f(c)
}

// leftRunning lists what a daemon that ended left running, read from its
// registry while no daemon runs.
func (a *program) leftRunning(cfgPath string) []daemon.Orphan {
	path, err := a.registryPath(cfgPath)
	if err != nil {
		return nil
	}
	return daemon.LeftRunning(path)
}

func (a *program) printOrphans(out io.Writer, orphans []daemon.Orphan) {
	for _, o := range orphans {
		fmt.Fprintf(out, "orphaned: %s (pid %d) was left running by a Londok daemon that ended; stop it with 'londok process stop --orphans'\n", o.ID, o.PID)
	}
}

// findRun resolves a run given as project/workspace/process#run, or as
// project/workspace/process for its latest run.
func findRun(c *daemon.Client, arg string) (domain.ProcessStatus, error) {
	if strings.Contains(arg, "#") {
		return c.Status(domain.ProcessID(arg))
	}
	parts := strings.Split(arg, "/")
	if len(parts) != 3 {
		return domain.ProcessStatus{}, usageError{fmt.Errorf("%q is not project/workspace/process or project/workspace/process#run", arg)}
	}
	st, ok := c.LatestRun(parts[0], parts[1], parts[2])
	if !ok {
		return domain.ProcessStatus{}, fmt.Errorf("%s has not run: %w", arg, app.ErrNotFound)
	}
	return st, nil
}

func (a *program) newProcessListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list [project [workspace]]",
		Short: "List the runs of processes and agents the daemon knows",
		Args:  usageArgs(cobra.MaximumNArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withDaemon(cmd, func(c *daemon.Client) error {
				out := cmd.OutOrStdout()
				tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
				fmt.Fprintln(tw, "RUN\tSTATE\tPID\tDETAIL")
				n := 0
				for _, st := range c.Processes() {
					if (len(args) > 0 && st.Project != args[0]) || (len(args) > 1 && st.Workspace != args[1]) {
						continue
					}
					n++
					fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", st.ID, st.State, st.PID, runDetail(st))
				}
				if n == 0 {
					fmt.Fprintln(out, "No runs.")
				} else if err := tw.Flush(); err != nil {
					return err
				}
				if in, err := c.Info(); err == nil {
					a.printOrphans(out, in.Orphans)
				}
				return nil
			})
		},
	}
}

// runDetail is how long a run has been up, or how it ended.
func runDetail(st domain.ProcessStatus) string {
	switch {
	case st.State.Terminal():
		return app.DescribeExit(st)
	case !st.StartedAt.IsZero():
		d := time.Since(st.StartedAt).Round(time.Second)
		detail := "up " + d.String()
		if st.Attached {
			detail += ", attached"
		}
		return detail
	}
	return ""
}

func (a *program) newProcessLogsCommand() *cobra.Command {
	var lines int
	var follow bool
	cmd := &cobra.Command{
		Use:   "logs <project/workspace/process[#run]>",
		Short: "Print a run's recent output, and follow it with -f",
		Long: `Print the most recent output the daemon keeps of a run (the latest run when
no #run is given). With -f, keep printing new output until the run ends or
Ctrl-C. Full output is in the log files under $XDG_STATE_HOME/londok/logs.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withDaemon(cmd, func(c *daemon.Client) error {
				st, err := findRun(c, args[0])
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				// Subscribe first, so no line falls between the two.
				var sub app.Subscription
				if follow && !st.State.Terminal() {
					sub = c.Subscribe(4096)
					defer sub.Close()
				}
				logs, err := c.Logs(st.ID, lines)
				if err != nil {
					return err
				}
				var last time.Time
				for _, l := range logs {
					fmt.Fprintln(out, outputText(out, l.Text))
					last = l.Time
				}
				if sub == nil {
					return nil
				}
				return followRun(cmd, out, sub, st.ID, last)
			})
		},
	}
	cmd.Flags().IntVarP(&lines, "lines", "n", 100, "how many recent lines to print")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new output until the run ends")
	return cmd
}

// followRun prints a run's new output until it ends, the connection is
// lost, or the command is interrupted. Lines already printed (up to last)
// are skipped.
func followRun(cmd *cobra.Command, out io.Writer, sub app.Subscription, id domain.ProcessID, last time.Time) error {
	for {
		select {
		case ev, ok := <-sub.Events():
			if !ok {
				return daemon.ErrLost
			}
			switch {
			case ev.ID != id:
			case ev.Type == domain.EventOutput && ev.Line.Time.After(last):
				fmt.Fprintln(out, outputText(out, ev.Line.Text))
			case ev.Type == domain.EventState && ev.Status.State.Terminal():
				fmt.Fprintf(cmd.ErrOrStderr(), "londok: %s %s (%s)\n", id, ev.Status.State, app.DescribeExit(ev.Status))
				return nil
			}
		case <-cmd.Context().Done():
			return nil
		}
	}
}

func (a *program) newProcessStopCommand() *cobra.Command {
	var force, orphans bool
	cmd := &cobra.Command{
		Use:   "stop <project/workspace/process[#run]> | --orphans",
		Short: "Stop a running process or agent session, or what a daemon that ended left running",
		Long: `Stop a running process or agent session. With --orphans, stop instead the
processes a Londok daemon left running when it ended without stopping them
(killed, or crashed): their process groups get SIGTERM, then SIGKILL after 10
seconds, once each is checked to still be the process that was recorded.`,
		Args: usageArgs(func(cmd *cobra.Command, args []string) error {
			if orphans {
				return cobra.NoArgs(cmd, args)
			}
			return cobra.ExactArgs(1)(cmd, args)
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			if orphans {
				return a.stopOrphans(cmd)
			}
			return a.withDaemon(cmd, func(c *daemon.Client) error {
				st, err := findRun(c, args[0])
				if err != nil {
					return err
				}
				if st.State.Terminal() {
					fmt.Fprintf(cmd.OutOrStdout(), "%s is not running (%s).\n", st.ID, app.DescribeExit(st))
					return nil
				}
				if err := c.StopProcess(cmd.Context(), st.ID, app.StopOptions{Force: force}); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Stopped %s.\n", st.ID)
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "kill at once (SIGKILL) instead of asking it to stop")
	cmd.Flags().BoolVar(&orphans, "orphans", false, "stop what a daemon that ended left running")
	return cmd
}

// stopOrphans stops what a daemon that ended left running: through the
// running daemon, which owns the registry, or directly when none runs.
func (a *program) stopOrphans(cmd *cobra.Command) error {
	path, err := a.configPath()
	if err != nil {
		return err
	}
	var stopped []daemon.Orphan
	c, err := a.dialDaemon(path)
	switch {
	case err == nil:
		defer c.Close()
		stopped, err = c.StopOrphans(cmd.Context())
	case errors.Is(err, daemon.ErrNoDaemon):
		var regPath string
		if regPath, err = a.registryPath(path); err != nil {
			return err
		}
		var reg *daemon.Registry
		if reg, err = daemon.OpenRegistry(cmd.Context(), regPath, nil); err == nil {
			stopped, err = reg.StopOrphans(cmd.Context())
		}
	}
	out := cmd.OutOrStdout()
	for _, o := range stopped {
		fmt.Fprintf(out, "Stopped %s (pid %d).\n", o.ID, o.PID)
	}
	if err == nil && len(stopped) == 0 {
		fmt.Fprintln(out, "Nothing was left running.")
	}
	return err
}

func (a *program) newWorkspaceStopCommand() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "stop <project> <workspace>",
		Short: "Stop every running process and agent session of a workspace",
		Args:  usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withDaemon(cmd, func(c *daemon.Client) error {
				results, err := c.StopWorkspace(cmd.Context(), args[0], args[1], app.StopOptions{Force: force})
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if len(results) == 0 {
					fmt.Fprintf(out, "Nothing runs in %s/%s.\n", args[0], args[1])
					return nil
				}
				failed := false
				for _, r := range results {
					if r.Err != nil {
						failed = true
						fmt.Fprintf(cmd.ErrOrStderr(), "londok: %s: %v\n", r.ID, r.Err)
					} else {
						fmt.Fprintf(out, "Stopped %s.\n", r.ID)
					}
				}
				if failed {
					return errReported
				}
				return nil
			})
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "kill at once (SIGKILL) instead of asking them to stop")
	return cmd
}
