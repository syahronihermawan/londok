package cli

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
)

// desktopNotifier shows notifications with the desktop's own tool:
// notify-send on Linux, osascript on macOS. Title and body are passed as
// arguments, never through a shell.
type desktopNotifier struct {
	goos     string
	lookPath func(string) (string, error)
	run      func(ctx context.Context, name string, args ...string) error
}

func newDesktopNotifier() desktopNotifier {
	return desktopNotifier{goos: runtime.GOOS, lookPath: exec.LookPath, run: func(ctx context.Context, name string, args ...string) error {
		return exec.CommandContext(ctx, name, args...).Run()
	}}
}

// Notify shows a notification.
func (n desktopNotifier) Notify(ctx context.Context, title, body string) error {
	name, args := n.command(title, body)
	if name == "" {
		return fmt.Errorf("not supported on %s", n.goos)
	}
	path, err := n.lookPath(name)
	if err != nil {
		return fmt.Errorf("%s is not installed", name)
	}
	if err := n.run(ctx, path, args...); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (n desktopNotifier) command(title, body string) (string, []string) {
	switch n.goos {
	case "linux", "freebsd", "openbsd", "netbsd":
		return "notify-send", []string{"--app-name=DevDock", "--", title, body}
	case "darwin":
		// The text is read from argv inside the script, so it is never
		// parsed as AppleScript.
		return "osascript", []string{
			"-e", "on run argv",
			"-e", "display notification (item 2 of argv) with title (item 1 of argv)",
			"-e", "end run",
			title, body,
		}
	}
	return "", nil
}
