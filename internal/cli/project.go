package cli

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/helloEmsah/devdock/internal/config"
	"github.com/helloEmsah/devdock/internal/domain"
)

// The project and workspace commands are read-only views of the configuration.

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

	return newGroupCommand("project", "Inspect configured projects", list, inspect)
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

	return newGroupCommand("workspace", "Inspect and start configured workspaces", list, a.newWorkspaceStartCommand())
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
