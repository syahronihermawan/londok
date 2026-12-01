// Package cli implements the londok command-line interface. Commands are thin:
// they parse arguments, call into config and doctor, and format output.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/syahronihermawan/londok/internal/config"
	"github.com/syahronihermawan/londok/internal/doctor"
)

// Exit codes returned by Execute.
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
)

// usageError marks errors caused by invalid command-line usage.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

// errReported signals a failure the command has already reported to the user.
var errReported = errors.New("failure already reported")

// program holds dependencies shared by commands.
type program struct {
	configFlag string
	getenv     func(string) string
	homeDir    func() (string, error)
	doctor     doctor.Checker
}

// Execute runs the CLI with args (excluding the program name) and returns the
// process exit code.
func Execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	a := &program{getenv: os.Getenv, homeDir: os.UserHomeDir, doctor: doctor.New()}
	root := a.newRootCommand()
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	cmd, err := root.ExecuteContextC(ctx)
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, errReported):
		return ExitFailure
	}
	fmt.Fprintf(stderr, "Error: %v\n", err)
	var uerr usageError
	if errors.As(err, &uerr) {
		fmt.Fprintf(stderr, "Run '%s --help' for usage.\n", cmd.CommandPath())
		return ExitUsage
	}
	return ExitFailure
}

func (a *program) newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "londok",
		Short: "Local-first workspace and process manager for development projects",
		Long: `Londok manages local projects, their workspaces, and the processes they run.
Run londok without arguments in a terminal to open the interactive UI.

Configuration is read from --config, $LONDOK_CONFIG,
$XDG_CONFIG_HOME/londok/config.yaml, or ~/.config/londok/config.yaml,
in that order. Run 'londok doctor' to check your setup.`,
		Args: usageArgs(cobra.NoArgs),
		// Without a subcommand, londok opens the TUI when attached to a
		// terminal and prints help otherwise.
		RunE: func(cmd *cobra.Command, _ []string) error {
			out, ok := cmd.OutOrStdout().(*os.File)
			if !ok || !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(out.Fd()) {
				return cmd.Help()
			}
			return a.runTUI(cmd.Context(), os.Stdin, out)
		},
		SilenceUsage:  true,
		SilenceErrors: true,
		// DevDock's directories become Londok's before any command uses
		// them; agent hooks and version need neither.
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			switch cmd.Name() {
			case "version", "help", "agent-hook":
				return nil
			}
			return a.migrateLegacy(cmd.ErrOrStderr())
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return usageError{err}
	})
	root.PersistentFlags().StringVar(&a.configFlag, "config", "", "path to the config file")

	root.AddCommand(
		newVersionCommand(),
		a.newDoctorCommand(),
		a.newProjectCommand(),
		a.newWorkspaceCommand(),
		a.newProcessCommand(),
		a.newAgentCommand(),
		a.newTaskCommand(),
		a.newDaemonCommand(),
		newInternalCommand(),
	)
	return root
}

// newGroupCommand returns a command that only groups subcommands.
func newGroupCommand(use, short string, subcommands ...*cobra.Command) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(subcommands...)
	return cmd
}

// usageArgs marks argument validation failures as usage errors.
func usageArgs(validate cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := validate(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}
}

func (a *program) configPath() (string, error) {
	return config.Locate(a.configFlag, a.getenv, a.homeDir)
}

func (a *program) loadConfig() (*config.Config, error) {
	path, err := a.configPath()
	if err != nil {
		return nil, err
	}
	return config.Load(path)
}
