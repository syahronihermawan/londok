package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/syahronihermawan/londok/internal/doctor"
)

func (a *program) newDoctorCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check the platform, configuration, project paths, and executables",
		Long: `Check the platform, configuration, project paths, and executables.

Exits with status 1 if any check fails. Warnings do not fail.`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := a.loadConfig()
			results := a.doctor.Run(cfg, err)
			printResults(cmd.OutOrStdout(), results)
			if doctor.Failed(results) {
				return errReported
			}
			return nil
		},
	}
}

func printResults(w io.Writer, results []doctor.Result) {
	counts := map[doctor.Status]int{}
	for _, r := range results {
		counts[r.Status]++
		detail := strings.ReplaceAll(r.Detail, "\n", "\n       ")
		fmt.Fprintf(w, "[%-4s] %s: %s\n", r.Status, r.Check, detail)
	}
	fmt.Fprintf(w, "\n%d ok, %d warnings, %d failures\n", counts[doctor.OK], counts[doctor.Warn], counts[doctor.Fail])
}
