// Command lanctl-snmpd exposes supported switches as read-only SNMP agents.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/cavanaug/lancontrol/internal/snmpadapter/config"
	"github.com/cavanaug/lancontrol/internal/snmpdaemon"
	"github.com/cavanaug/lancontrol/internal/version"
)

const commandName = "lanctl-snmpd"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(commandName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "", "path to the JSON configuration file")
	check := flags.Bool("check-config", false, "validate configuration and exit")
	showVersion := flags.Bool("version", false, "print version and exit")
	verbose := flags.Bool("verbose", false, "log switch data age")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || (*showVersion && (*check || *path != "")) {
		fmt.Fprintf(stderr, "%s: invalid arguments\n", commandName)
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "%s %s\n", commandName, version.Current())
		return 0
	}
	if *path == "" {
		fmt.Fprintf(stderr, "%s: --config is required\n", commandName)
		return 2
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", commandName, err)
		return 2
	}
	if *check {
		fmt.Fprintf(stdout, "configuration valid (%d targets)\n", len(cfg.Targets))
		return 0
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	if err := snmpdaemon.Run(ctx, cfg, logger); err != nil {
		logger.Error("daemon stopped", "error", err)
		return 1
	}
	return 0
}
