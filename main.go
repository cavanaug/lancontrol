package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/cavanaug/switchctl/internal/drivers"
	"github.com/cavanaug/switchctl/internal/switches"
)

const connectUsage = "usage: connect HOST [USERNAME]"

// Release builds set version to the release tag with -ldflags.
var version = "dev"

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, errAPIReported) {
			fmt.Fprintln(os.Stderr, "switchctl:", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, in *os.File, out, errOut io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "api":
			return runAPI(ctx, args[1:], in, out)
		case "command":
			return runCommand(ctx, args[1:], in, out, errOut)
		case "shell":
			args = args[1:]
		}
	}
	flags := flag.NewFlagSet("switchctl", flag.ContinueOnError)
	flags.SetOutput(errOut)
	showVersion := flags.Bool("version", false, "print the switchctl version and exit")
	allowHTTP := flags.Bool("allow-http", false, "force plain HTTP for bare switch hosts")
	flags.Bool("apply", false, "") // Legacy shell flag; commit now authorizes the write.
	flags.Usage = func() {
		fmt.Fprintln(errOut, `Usage:
  switchctl --version
  switchctl [shell] [--allow-http]
  switchctl [--allow-http] connect HOST [USERNAME]
  switchctl command [--dry-run] --host HOST COMMAND
  switchctl api [--dry-run] --host HOST < mutation.json
  switchctl api {snapshot|device|vlans|interfaces|lags} --host HOST
  switchctl show config --model MODEL --file BACKUP

Bare hosts detect HTTP or HTTPS. Use an explicit http:// or https:// URL to force the scheme.
See command --help or api --help for details.`)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintln(out, "switchctl", version)
		return err
	}

	args = flags.Args()
	if len(args) > 0 && args[0] == "api" {
		return writeAPIResponse(out, nil, invalidAPI("automation flags must follow the operation"))
	}
	if len(args) > 0 && args[0] == "show" {
		return showBackup(args[1:], out, errOut)
	}
	c := console{
		out:       out,
		in:        bufio.NewScanner(in),
		stdin:     in,
		allowHTTP: *allowHTTP,
	}
	defer c.disconnect()
	if len(args) > 0 {
		if args[0] != "connect" {
			return errors.New("unknown subcommand; see --help")
		}
		if asksForHelp(args[1:]) {
			fmt.Fprintln(out, connectUsage)
			return nil
		}
		if err := c.connect(ctx, args[1:]); err != nil {
			return err
		}
	}
	return c.loop(ctx)
}

type console struct {
	out         io.Writer
	in          *bufio.Scanner
	stdin       *os.File
	allowHTTP   bool
	device      *switches.Connection
	configuring bool
	plan        switches.Plan
	configMode  string
}

func (c *console) loop(ctx context.Context) error {
	interactive := term.IsTerminal(int(c.stdin.Fd()))
	for {
		if interactive {
			prompt := "switchctl"
			if c.device != nil {
				prompt = c.device.Identity().Model
			}
			if c.configuring {
				mode := c.configMode
				if mode == "" {
					mode = "config"
				}
				prompt += "(" + mode + ")"
			}
			fmt.Fprintf(c.out, "%s# ", prompt)
		}
		if !c.in.Scan() {
			if c.in.Err() == nil && c.pending() {
				if !interactive {
					return errors.New("input ended with unapplied changes")
				}
				fmt.Fprintln(c.out, "\nPending changes discarded.")
			}
			return c.in.Err()
		}
		words := strings.Fields(c.in.Text())
		if len(words) == 0 {
			continue
		}
		if len(words) == 1 && (strings.EqualFold(words[0], "exit") || strings.EqualFold(words[0], "quit")) {
			if c.configuring {
				c.configuring = false
				continue
			}
			if !c.pending() {
				return nil
			}
			err := errors.New("pending changes; commit or abort before exiting")
			if !interactive {
				return err
			}
			fmt.Fprintln(c.out, "%", err)
			continue
		}
		if err := c.execute(ctx, words); err != nil {
			if !interactive {
				return err
			}
			fmt.Fprintln(c.out, "%", err)
		}
	}
}

func (c *console) connect(ctx context.Context, args []string) error {
	if asksForHelp(args) {
		fmt.Fprintln(c.out, connectUsage)
		return nil
	}
	if err := c.openDevice(ctx, args); err != nil {
		return err
	}
	id := c.device.Identity()
	fmt.Fprintf(c.out, "Connected to %s (hardware %s, firmware %s).\n", id.Model, id.Hardware, id.Firmware)
	if c.canConfigure() {
		fmt.Fprintln(c.out, "Configuration is staged until commit. Enter ? for commands.")
	} else {
		fmt.Fprintln(c.out, "Staged shell edits are unavailable. Enter ? or show capabilities.")
	}
	return nil
}

func asksForHelp(args []string) bool {
	return len(args) == 1 && (args[0] == "--help" || args[0] == "-h")
}

func (c *console) openDevice(ctx context.Context, args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New(connectUsage)
	}
	if c.device != nil {
		return errors.New("disconnect from the current switch first")
	}
	device, err := drivers.Open(ctx, args[0], c.allowHTTP, func(usernameRequired bool) (string, string, error) {
		username := ""
		switch {
		case len(args) == 2:
			username = args[1]
		case usernameRequired:
			if !term.IsTerminal(int(c.stdin.Fd())) {
				return "", "", errors.New("provide a username when running without a terminal")
			}
			fmt.Fprint(c.out, "Username: ")
			if !c.in.Scan() {
				return "", "", errors.New("could not read username")
			}
			username = strings.TrimSpace(c.in.Text())
		}
		if usernameRequired && username == "" {
			return "", "", errors.New("a username is required")
		}
		password, err := c.password()
		return username, password, err
	})
	if err != nil {
		return err
	}
	c.device = device
	return nil
}

func (c *console) password() (string, error) {
	if password := os.Getenv("SWITCHCTL_PASSWORD"); password != "" {
		return password, nil
	}
	fd := int(c.stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("inject SWITCHCTL_PASSWORD when running without a terminal")
	}
	// Read Ctrl-C as input so cancelling the prompt can restore terminal echo.
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", fmt.Errorf("set password input mode: %w", err)
	}
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{c.stdin, c.out}, "")
	password, readErr := terminal.ReadPassword("Switch password: ")
	if err := term.Restore(fd, state); err != nil {
		return "", fmt.Errorf("restore terminal mode: %w", err)
	}
	if readErr != nil {
		fmt.Fprintln(c.out)
		if errors.Is(readErr, io.EOF) {
			return "", errors.New("password prompt cancelled")
		}
		return "", fmt.Errorf("read switch password: %w", readErr)
	}
	return password, nil
}

func (c *console) disconnect() {
	if c.device != nil {
		c.device.Close()
		c.device = nil
	}
	c.plan = nil
	c.configuring = false
	c.configMode = ""
}

func (c *console) execute(ctx context.Context, words []string) error {
	if strings.EqualFold(words[0], "connect") {
		return c.connect(ctx, words[1:])
	}
	command := strings.ToLower(strings.Join(words, " "))
	switch command {
	case "?", "help":
		fmt.Fprintln(c.out, "connect HOST [USERNAME]\ndisconnect\nexit")
		if c.device != nil {
			return c.showCapabilities(false)
		}
		return nil
	case "disconnect":
		if c.pending() {
			return errors.New("pending changes; commit or abort before disconnect")
		}
		c.disconnect()
		fmt.Fprintln(c.out, "Disconnected.")
		return nil
	}
	if c.device == nil {
		return errors.New("no switch connected; enter connect HOST [USERNAME]")
	}
	if handled, err := c.configure(ctx, command, words); handled {
		return err
	}
	if command == "show capabilities" {
		return c.showCapabilities(true)
	}
	if command == "export config" || strings.HasPrefix(command, "export config ") {
		return c.exportBackup(ctx, words[2:])
	}
	for _, entry := range c.liveCommands() {
		if command == entry.name || command == entry.alias {
			if entry.run == nil {
				return c.unsupported(command)
			}
			return entry.run(ctx)
		}
	}
	return errors.New("unknown command; enter ?")
}
