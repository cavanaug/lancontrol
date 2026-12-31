// Package switchcli implements the lanctl command and interactive console.
package switchcli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/drivers/switching"
	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const connectUsage = "usage: connect HOST [USERNAME]"

// Main runs lanctl using the process arguments and standard streams.
func Main(version string) {
	if err := runWithVersion(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, version); err != nil {
		if !errors.Is(err, errAPIReported) {
			fmt.Fprintln(os.Stderr, "lanctl:", err)
		}
		os.Exit(1)
	}
}

func runWithVersion(ctx context.Context, args []string, in *os.File, out, errOut io.Writer, version string) (err error) {
	ctx, args, finish, err := debuglog.Start(ctx, args, "lanctl", errOut)
	if err != nil {
		return err
	}
	if finish != nil {
		defer func() { finish(err == nil) }()
	}
	ctx = firmware.WithWarningOutput(ctx, errOut)
	if len(args) > 0 {
		switch args[0] {
		case "devices":
			if len(args) != 1 {
				return errors.New("usage: lanctl devices")
			}
			return inventory.List(out)
		case "api":
			return runAPI(ctx, args[1:], in, out)
		case "command":
			return runCommand(ctx, args[1:], in, out, errOut)
		case "shell":
			args = args[1:]
		}
	}
	flags := flag.NewFlagSet("lanctl", flag.ContinueOnError)
	flags.SetOutput(errOut)
	showVersion := flags.Bool("version", false, "print the lanctl version and exit")
	allowHTTP := flags.Bool("allow-http", false, "force plain HTTP for bare switch hosts")
	verifiedOnly := flags.Bool("verified-only", false, "exclude draft profiles and local replay")
	editingMode := flags.String("editing-mode", "auto", "interactive editing mode: auto, emacs, or vi")
	output := flags.String("output", string(shellio.Pretty), "table output: simple or pretty")
	flags.Bool("apply", false, "") // Legacy shell flag; commit now authorizes the write.
	flags.Usage = func() {
		fmt.Fprintln(errOut, `Program:
  lanctl --version
  lanctl devices
  Put --debug LEVEL (1–4) before the command to enable network logging.
  Add --debug-output stderr|DIRECTORY to override the default log directory.

Interactive shell:
  lanctl [shell] [--allow-http] [--verified-only] [--editing-mode MODE] [--output MODE]
  lanctl [--allow-http] [--verified-only] [--editing-mode MODE] [--output MODE] connect HOST [USERNAME]
  Editing modes are auto (from $EDITOR), emacs, and vi.
  Use --output simple for classic tables; terminal tables default to pretty.

One-shot command:
  lanctl command [--dry-run] [--output MODE] --host HOST COMMAND
  Place one-shot options before COMMAND. Tables default to simple.
  See lanctl command --help.

Automation API:
  lanctl api openapi
  lanctl api session --host HOST [CONNECTION OPTIONS]
  lanctl api METHOD /RESOURCE --host HOST [API OPTIONS]
  Put all API request options after METHOD /RESOURCE. See lanctl api --help.
  The offline OpenAPI contract describes paths, JSON schemas, and process arguments.

HOST can also be a configured device alias. Bare hosts detect HTTP or HTTPS.
Use an explicit http:// or https:// URL to force the scheme.
OpenWrt DSA uses ssh://[USER@]HOST[:PORT][/BRIDGE] and SSH keys.
Set LANCONTROL_USERNAME for a default login and LANCONTROL_PASSWORD for web authentication.
JetStream local replay uses jetstream-fixture:///absolute/directory.`)
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintln(out, "lanctl", version)
		return err
	}

	args = flags.Args()
	if len(args) > 0 && args[0] == "api" {
		return writeAPIResponse(out, nil, invalidAPI("automation flags must follow the operation"))
	}
	if len(args) > 0 {
		if args[0] != "connect" {
			return errors.New("unknown subcommand; see --help")
		}
		if asksForHelp(args[1:]) {
			fmt.Fprintln(out, connectUsage)
			return nil
		}
	}
	vi, err := shellio.ViMode(*editingMode, os.Getenv("EDITOR"))
	if err != nil {
		return err
	}
	mode, err := shellio.ParseOutputMode(*output)
	if err != nil {
		return err
	}
	c := console{
		out:          shellio.WithOutputMode(out, mode),
		in:           bufio.NewScanner(in),
		stdin:        in,
		allowHTTP:    *allowHTTP,
		verifiedOnly: *verifiedOnly,
	}
	defer c.disconnect()
	c.editor, err = shellio.Open(in, out, errOut, "lanctl", vi, c.complete)
	if err != nil {
		return err
	}
	if c.editor != nil {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		defer c.editor.Close()
	}
	if len(args) > 0 {
		if err := c.connect(ctx, args[1:]); err != nil {
			return err
		}
	}
	return c.loop(ctx)
}

type console struct {
	out           io.Writer
	in            *bufio.Scanner
	stdin         *os.File
	editor        *shellio.Editor
	allowHTTP     bool
	verifiedOnly  bool
	device        *switches.Connection
	credentials   switches.Credentials
	promptHost    string
	promptUser    string
	hidePanelHost bool
	configuring   bool
	liveConfig    bool
	liveLogical   bool
	plan          switches.Plan
	configMode    string
	configSession string
	stagedTarget  string
	releaseNotice shellio.OpenWrtReleaseNotice
}

func (c *console) loop(ctx context.Context) error {
	interactive := term.IsTerminal(int(c.stdin.Fd()))
	for {
		prompt := ""
		if interactive {
			prompt = c.prompt()
			c.releaseNotice.PrintReady(c.out)
		}
		line, err := c.readLine(ctx, prompt)
		if errors.Is(err, shellio.ErrInterrupt) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if c.pending() {
				if !interactive {
					return errors.New("input ended with unapplied changes")
				}
				fmt.Fprintln(c.out, "\nPending changes discarded.")
			}
			return nil
		}
		if err != nil {
			return err
		}
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		if strings.EqualFold(words[0], "install") || strings.EqualFold(words[0], "copy") {
			words, err = shellio.SplitQuotedLine(line)
			if err != nil {
				if !interactive {
					return err
				}
				fmt.Fprintln(c.out, "%", err)
				continue
			}
		}
		exit := len(words) == 1 && (strings.EqualFold(words[0], "exit") || strings.EqualFold(words[0], "quit"))
		if exit {
			if c.configuring {
				c.exitConfiguration()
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
	if c.editor != nil {
		c.releaseNotice.Start(ctx, c.device.Session)
	}
	panel := c.frontPanelCommand()
	if panel.run == nil {
		fmt.Fprintf(c.out, "Connected to %s.\n", c.device.Identity().Model)
	} else if err := panel.run(ctx); err != nil {
		fmt.Fprintf(c.out, "Connected to %s. Front panel unavailable: %v\n", c.device.Identity().Model, err)
	}
	if c.editor == nil {
		shellio.ShowOpenWrtReleaseNotice(ctx, c.out, c.device.Session)
	} else {
		c.releaseNotice.PrintOnConnect(c.out)
	}
	if c.canWrite() {
		fmt.Fprintln(c.out, "Use configure terminal for immediate changes or configure session to stage changes. Enter ? for commands.")
	} else if c.canConfigure() {
		fmt.Fprintln(c.out, "Use configure session to preview changes. Enter ? for commands.")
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
		if c.pending() {
			return errors.New("pending changes; commit or abort, then disconnect before connecting")
		}
		c.disconnect()
	}
	var explicitUsername string
	if len(args) == 2 {
		explicitUsername = args[1]
	}
	_, _, err := c.openTarget(ctx, args[0], explicitUsername, len(args) == 2, false)
	return err
}

// openTarget shares inventory credential resolution between the standalone
// console and lanctl, which handles SSH capability qualification itself.
func (c *console) openTarget(ctx context.Context, name, explicitUsername string, userExplicit, lan bool) (string, string, error) {
	target, err := inventory.Resolve(name)
	if err != nil {
		return "", "", err
	}
	var loginUsername, loginPassword string
	host, sshUsername := target.Endpoint(explicitUsername)
	configuredUsername := sshUsername
	if configuredUsername == "" && !userExplicit {
		configuredUsername = usernameFromEnvironment(host)
	}
	options := switching.Options{
		AllowHTTP: c.allowHTTP, VerifiedOnly: c.verifiedOnly, CacheDiscovery: !lan,
	}
	if !lan {
		options.Vendor, options.Model = target.Vendor, target.Model
	}
	options.OpenWrtSSH = func(bool) (string, string, error) {
		return sshUsername, "", nil
	}
	credentials := func(usernameRequired bool) (string, string, error) {
		username := configuredUsername
		if usernameRequired && username == "" && !userExplicit {
			if c.stdin == nil || !shellio.IsTerminal(c.stdin) {
				return "", "", errors.New("provide a username when running without a terminal")
			}
			var line string
			var err error
			if lan || c.editor != nil {
				line, err = shellio.ReadPrompt(ctx, c.stdin, c.out, "Username: ", false)
			} else {
				line, err = c.readLine(ctx, "Username: ")
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					fmt.Fprintln(c.out)
				}
				return "", "", errors.New("could not read username")
			}
			username = strings.TrimSpace(line)
		}
		if usernameRequired && username == "" {
			return "", "", errors.New("a username is required")
		}
		if usernameRequired {
			loginUsername = username
		}
		if switching.IsSSH(host) {
			return username, "", nil
		}
		password, err := target.Password(ctx)
		if err == nil && password == "" {
			password, err = c.password(ctx)
		}
		if err == nil {
			loginPassword = password
		}
		return username, password, err
	}
	var device *switches.Connection
	if lan {
		var sshTarget string
		device, sshTarget, err = switching.Discover(ctx, host, options, credentials)
		if sshTarget != "" && err == nil {
			if switching.IsSSH(host) {
				sshUsername = configuredUsername
			}
			return sshTarget, sshUsername, nil
		}
	} else {
		device, err = switching.Open(ctx, host, options, credentials)
	}
	if err != nil {
		return "", "", err
	}
	c.bindDevice(device, host, loginUsername)
	if _, ok := device.Session.(switches.SessionRenewal); ok {
		c.credentials = func(bool) (string, string, error) {
			return loginUsername, loginPassword, nil
		}
	}
	return "", "", nil
}

func (c *console) bindDevice(device *switches.Connection, host, loginUsername string) {
	c.device = device
	c.promptHost = promptHost(host)
	c.promptUser = loginUsername
	if device.LoginUsername != "" {
		c.promptUser = device.LoginUsername
	}
}

func usernameFromEnvironment(target string) string {
	if switching.IsSSH(target) {
		// An explicit SSH login takes precedence; the driver validates the URL.
		if origin, err := url.Parse(target); err == nil && origin.User != nil {
			return ""
		}
	}
	return strings.TrimSpace(os.Getenv("LANCONTROL_USERNAME"))
}

func (c *console) password(ctx context.Context) (string, error) {
	if password := os.Getenv("LANCONTROL_PASSWORD"); password != "" {
		return password, nil
	}
	if c.stdin == nil || !shellio.IsTerminal(c.stdin) {
		return "", errors.New("inject LANCONTROL_PASSWORD when running without a terminal")
	}
	password, readErr := shellio.ReadPrompt(ctx, c.stdin, c.out, "Switch password: ", true)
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
	c.releaseNotice.Cancel()
	if c.device != nil {
		c.device.Close()
		c.device = nil
	}
	c.promptHost = ""
	c.promptUser = ""
	c.credentials = nil
	c.closeConfigSession()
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
			return c.showCapabilities(false, false)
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
	switch command {
	case "write memory", "reload":
		if command == "write memory" && c.device.StartupSave == nil || command == "reload" && c.device.Reboot == nil {
			return c.unsupported(command)
		}
		return fmt.Errorf("%s requires --apply", command)
	case "write memory --apply", "reload --apply":
		return c.executeLifecycle(ctx, strings.TrimSuffix(command, " --apply"))
	}
	if handled, err := c.handleCableTest(ctx, words); handled {
		return err
	}
	if strings.EqualFold(words[0], "boot") {
		return c.configureBoot(ctx, words)
	}
	if strings.EqualFold(words[0], "install") {
		return c.installFirmware(ctx, words[1:])
	}
	if strings.EqualFold(words[0], "copy") {
		return c.copyRunningConfig(ctx, words[1:])
	}
	if handled, err := c.configure(ctx, command, words); handled {
		return err
	}
	if command == "show capabilities" || command == "show capabilities all" {
		return c.showCapabilities(true, command == "show capabilities all")
	}
	if command == "export config" || strings.HasPrefix(command, "export config ") {
		return c.exportBackup(ctx, words[2:])
	}
	for _, group := range c.commandGroups() {
		for _, entry := range group.commands {
			if command == entry.name || command == entry.alias {
				if entry.run == nil {
					return c.unsupported(entry.capabilityLabel())
				}
				return entry.run(ctx)
			}
		}
	}
	return errors.New("unknown command; enter ?")
}
