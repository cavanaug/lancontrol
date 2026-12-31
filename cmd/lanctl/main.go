// Command lanctl manages a device through its qualified services.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/cavanaug/lancontrol/internal/lancli"
	"github.com/cavanaug/lancontrol/internal/version"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := lancli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, version.Current())
	cancel()
	os.Exit(status)
}
