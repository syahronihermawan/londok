package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// maxHookPayload bounds one hook event read from stdin.
const maxHookPayload = 1 << 20

// newInternalCommand returns commands DevDock runs itself; they are hidden
// from help.
func newInternalCommand() *cobra.Command {
	var events string
	hook := &cobra.Command{
		Use:   "agent-hook --events <file>",
		Short: "Record an agent hook event read from stdin",
		Args:  usageArgs(cobra.NoArgs),
		// A failing hook can block or disturb the agent, so this command
		// always succeeds and only reports problems on stderr.
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := recordHookEvent(cmd.InOrStdin(), events); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "devdock agent-hook: %v\n", err)
			}
			return nil
		},
	}
	hook.Flags().StringVar(&events, "events", "", "event file created by DevDock")

	internal := newGroupCommand("internal", "Commands used by DevDock itself", hook)
	internal.Hidden = true
	return internal
}

// recordHookEvent appends one JSON object from r as a single line to path.
// The file must already exist: only DevDock creates event files, so a stale
// or forged hook cannot create files elsewhere.
func recordHookEvent(r io.Reader, path string) error {
	if !filepath.IsAbs(path) || !strings.HasSuffix(path, ".events.jsonl") {
		return fmt.Errorf("invalid events file %q", path)
	}
	data, err := io.ReadAll(io.LimitReader(r, maxHookPayload+1))
	if err != nil {
		return err
	}
	if len(data) > maxHookPayload {
		return errors.New("event too large")
	}
	var line bytes.Buffer
	if err := json.Compact(&line, bytes.TrimSpace(data)); err != nil {
		return fmt.Errorf("invalid event: %w", err)
	}
	if line.Len() == 0 || line.Bytes()[0] != '{' {
		return errors.New("invalid event: not a JSON object")
	}
	line.WriteByte('\n')
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	// One write per event keeps concurrent hooks from interleaving lines.
	_, werr := f.Write(line.Bytes())
	return errors.Join(werr, f.Close())
}
