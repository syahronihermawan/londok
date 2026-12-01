package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/syahronihermawan/londok/internal/app"
	"github.com/syahronihermawan/londok/internal/config"
	"github.com/syahronihermawan/londok/internal/domain"
)

// The project commands register projects in the configuration file; the
// workspace commands are views of it.

func (a *program) newProjectCommand() *cobra.Command {
	list := &cobra.Command{
		Use:   "list",
		Short: "List configured projects",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(cfg.Projects) == 0 {
				fmt.Fprintf(out, "No projects configured in %s.\n", cfg.Path)
				return nil
			}
			tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tROOT\tWORKSPACES")
			for _, p := range cfg.Projects {
				fmt.Fprintf(tw, "%s\t%s\t%d\n", p.Name, p.RootPath, len(p.Workspaces))
			}
			return tw.Flush()
		},
	}

	inspect := &cobra.Command{
		Use:   "inspect <project>",
		Short: "Show a project's workspaces and process definitions",
		Long: `Show a project's workspaces and process definitions.

Paths are shown resolved and absolute. Environment override values are hidden;
only their names are shown.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			p, err := findProject(cfg, args[0])
			if err != nil {
				return err
			}
			printProject(cmd.OutOrStdout(), cfg, p)
			return nil
		},
	}

	return newGroupCommand("project", "Register and inspect projects", list, inspect,
		a.newProjectAddCommand(), a.newProjectUpdateCommand(), a.newProjectRemoveCommand())
}

// reloadNote asks a running daemon for the configuration to read it again,
// and says what that means. With no daemon, nothing runs with the old
// configuration and there is nothing to say.
func (a *program) reloadNote() string {
	path, err := a.configPath()
	if err != nil {
		return ""
	}
	c, err := a.dialDaemon(path)
	if err != nil {
		return ""
	}
	defer c.Close()
	if err := c.Reload(); err != nil {
		return "The running Londok daemon could not read the change: " + err.Error()
	}
	return "The running Londok daemon uses the change now; an open TUI lists it after it is restarted."
}

// printReloadNote prints reloadNote, if any.
func (a *program) printReloadNote(out io.Writer) {
	if note := a.reloadNote(); note != "" {
		fmt.Fprintln(out, note)
	}
}

func (a *program) newProjectAddCommand() *cobra.Command {
	var workspace string
	cmd := &cobra.Command{
		Use:   "add <name> <path>",
		Short: "Register a project",
		Long: `Register a project: a name and its root directory, which must exist. The path
may be absolute, start with ~/, or be relative to the current directory.

With --workspace, the project gets a starter workspace with a shell and a
Claude Code agent whose permission prompts you answer; add processes such as a
dev server to it in the config file.

The config file is edited in place: comments and layout are kept, and it is
created if it does not exist.`,
		Example: `  londok project add shop ~/code/shop --workspace dev
  londok project add api .`,
		Args: usageArgs(cobra.ExactArgs(2)),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := a.configPath()
			if err != nil {
				return err
			}
			var projects []domain.Project
			cfg, err := config.Load(path)
			switch {
			case err == nil:
				projects = cfg.Projects
			case !errors.Is(err, fs.ErrNotExist):
				return err
			}
			svc := app.NewProjectService(projects, a.configFile(path), nil, app.ProjectOptions{HomeDir: a.homeDir})
			shell := a.shell()
			p, warnings, err := svc.Add(cmd.Context(), app.NewProject{Name: args[0], Path: args[1], Workspace: workspace, Shell: shell})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Added project %s (%s) to %s.\n", p.Name, p.Path, path)
			if workspace != "" {
				fmt.Fprintf(out, "Workspace %s has a shell (%s) and a Claude Code agent (permission mode manual).\n", workspace, shell)
			} else {
				fmt.Fprintln(out, "It has no workspaces yet: add them in the config file, or use --workspace next time.")
			}
			for _, w := range warnings {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
			}
			a.printReloadNote(out)
			return nil
		},
	}
	cmd.Flags().StringVar(&workspace, "workspace", "", "create a starter workspace with this name")
	return cmd
}

func (a *program) newProjectUpdateCommand() *cobra.Command {
	var name, path string
	cmd := &cobra.Command{
		Use:   "update <project>",
		Short: "Rename or move a project",
		Long: `Change a project's name or root directory in the config file.

A project with tasks cannot be renamed, since its tasks, worktrees, and
history refer to it by name. A project with active worktrees cannot be moved.
Nothing on disk is moved: point the project at where its files already are.`,
		Example: `  londok project update shop --path ~/work/shop
  londok project update shop --name store`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			var c app.ProjectChange
			if cmd.Flags().Changed("name") {
				c.Name = &name
			}
			if cmd.Flags().Changed("path") {
				c.Path = &path
			}
			if c.Name == nil && c.Path == nil {
				return usageError{errors.New("give --name or --path")}
			}
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				svc := app.NewProjectService(e.cfg.Projects, a.configFile(e.cfg.Path), e.store, app.ProjectOptions{HomeDir: a.homeDir, Layouts: e.store})
				done, err := svc.Update(cmd.Context(), args[0], c)
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				if done.Name == nil && done.Path == nil {
					fmt.Fprintf(out, "Project %s is unchanged.\n", args[0])
					return nil
				}
				fmt.Fprintf(out, "Updated project %s", args[0])
				if done.Name != nil {
					fmt.Fprintf(out, ": renamed to %s", *done.Name)
				}
				if done.Path != nil {
					fmt.Fprintf(out, ": path is now %s", *done.Path)
				}
				fmt.Fprintln(out, ".")
				a.printReloadNote(out)
				return nil
			})
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "new project name")
	cmd.Flags().StringVar(&path, "path", "", "new root directory")
	return cmd
}

func (a *program) newProjectRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <project>",
		Short: "Unregister a project (its files are not touched)",
		Long: `Remove a project from the config file. Its files are not touched, and its
closed tasks stay in the task history.

A project with open tasks or active worktrees is not removed: complete or
cancel the tasks, and remove the worktrees, first.`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.withTasks(cmd, false, func(e *taskEnv) error {
				p, err := findProject(e.cfg, args[0])
				if err != nil {
					return err
				}
				svc := app.NewProjectService(e.cfg.Projects, a.configFile(e.cfg.Path), e.store, app.ProjectOptions{HomeDir: a.homeDir, Layouts: e.store})
				closed, err := svc.Remove(cmd.Context(), p.Name)
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "Removed project %s from %s. Its files at %s were not touched.\n", p.Name, e.cfg.Path, p.RootPath)
				if closed > 0 {
					fmt.Fprintf(out, "Its %d closed task(s) stay in the task history.\n", closed)
				}
				a.printReloadNote(out)
				return nil
			})
		},
	}
}

// shell is the user's shell, for starter workspaces.
func (a *program) shell() string {
	if s := a.getenv("SHELL"); s != "" {
		return filepath.Base(s)
	}
	return "bash"
}

func (a *program) configFile(path string) config.File {
	return config.File{Path: path, HomeDir: a.homeDir}
}

func (a *program) newWorkspaceCommand() *cobra.Command {
	list := &cobra.Command{
		Use:   "list [project]",
		Short: "List configured workspaces, optionally for one project",
		Args:  usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			projects := cfg.Projects
			if len(args) == 1 {
				p, err := findProject(cfg, args[0])
				if err != nil {
					return err
				}
				projects = []domain.Project{p}
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "PROJECT\tWORKSPACE\tPROCESSES")
			for _, p := range projects {
				for _, w := range p.Workspaces {
					names := make([]string, len(w.Processes))
					for i, def := range w.Processes {
						names[i] = def.Name
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Name, w.Name, strings.Join(names, ", "))
				}
			}
			return tw.Flush()
		},
	}

	return newGroupCommand("workspace", "Inspect, start, stop, add, and remove workspaces", list, a.newWorkspaceStartCommand(),
		a.newWorkspaceStopCommand(), a.newWorkspaceAddCommand(), a.newWorkspaceRemoveCommand())
}

func findProject(cfg *config.Config, name string) (domain.Project, error) {
	p, ok := cfg.Project(name)
	if !ok {
		return domain.Project{}, fmt.Errorf("project %q not found in %s", name, cfg.Path)
	}
	return p, nil
}

func printProject(w io.Writer, cfg *config.Config, p domain.Project) {
	fmt.Fprintf(w, "Project: %s\n", p.Name)
	fmt.Fprintf(w, "Root:    %s\n", p.RootPath)
	fmt.Fprintf(w, "Config:  %s\n", cfg.Path)
	if len(p.Workspaces) == 0 {
		fmt.Fprintln(w, "\nNo workspaces defined.")
	}
	for _, ws := range p.Workspaces {
		fmt.Fprintf(w, "\nWorkspace %s\n", ws.Name)
		for _, def := range ws.Processes {
			fmt.Fprintf(w, "  %s\n", def.Name)
			tw := tabwriter.NewWriter(w, 0, 0, 1, ' ', 0)
			fmt.Fprintf(tw, "    mode:\t%s\n", def.Mode)
			fmt.Fprintf(tw, "    auto_start:\t%t\n", def.AutoStart)
			if def.NoColor {
				fmt.Fprintf(tw, "    color:\tfalse\n")
			}
			fmt.Fprintf(tw, "    executable:\t%s\n", def.Executable)
			fmt.Fprintf(tw, "    args:\t%s\n", quoteAll(def.Args))
			fmt.Fprintf(tw, "    working_dir:\t%s\n", def.WorkingDir)
			if len(def.Env) > 0 {
				fmt.Fprintf(tw, "    env:\t%s (values hidden)\n", strings.Join(slices.Sorted(maps.Keys(def.Env)), ", "))
			}
			tw.Flush()
		}
	}
}

func quoteAll(args []string) string {
	if len(args) == 0 {
		return "(none)"
	}
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = strconv.Quote(arg)
	}
	return strings.Join(quoted, " ")
}
