// Command devdock is the DevDock CLI.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/helloEmsah/devdock/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	code := cli.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
