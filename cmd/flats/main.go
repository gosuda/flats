// Command flats hosts agent-built websites on this machine.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata" // Windows and small containers have no time zone data

	"github.com/gosuda/flats/internal/cli"
	"github.com/gosuda/flats/internal/clihooks"
)

func init() {
	clihooks.Wire()
}

func main() {
	args := os.Args[1:]
	hasOwnSignalHandling := len(args) > 0 && (args[0] == "serve" || args[0] == "worker")
	if hasOwnSignalHandling {
		os.Exit(cli.Run(context.Background(), args, cli.OSEnv()))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, args, cli.OSEnv())
	stop()
	os.Exit(code)
}
