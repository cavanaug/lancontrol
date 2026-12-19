// Command switchctl-snmpd exposes supported switches as read-only SNMP agents.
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

	"github.com/cavanaug/switchctl/internal/snmpadapter/config"
	"github.com/cavanaug/switchctl/internal/snmpdaemon"
)

// Release builds set version to the release tag with -ldflags.
var version = "v0.1.0+dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("switchctl-snmpd", flag.ContinueOnError)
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
		fmt.Fprintln(stderr, "switchctl-snmpd: invalid arguments")
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "switchctl-snmpd %s\n", version)
		return 0
	}
	if *path == "" {
		fmt.Fprintln(stderr, "switchctl-snmpd: --config is required")
		return 2
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintf(stderr, "switchctl-snmpd: %v\n", err)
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
