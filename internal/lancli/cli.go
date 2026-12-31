// Package lancli implements Lancontrol's capability-driven command and shell.
package lancli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/debuglog"
	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/wificli"
)

type target struct {
	Host, Username, Replay  string
	AllowHTTP, VerifiedOnly bool
	reconnectAruba          bool
}

const usage = `Usage:
  lanctl devices
  lanctl [shell] [--verified-only] [--editing-mode MODE] [--output MODE] [connect HOST [USERNAME]]
  lanctl connect --replay DIRECTORY
  lanctl command --host HOST [--username USER] COMMAND
  lanctl command --replay DIRECTORY COMMAND
  lanctl api --help
  lanctl backup-key generate
  lanctl --version

Use connect with an inventory alias, hostname, or management URI.
Type ? after connecting for commands supported by that device.
Put --debug LEVEL (1–4) or --debug-output stderr|DIRECTORY before the command.
`

const commandUsage = `Usage:
  lanctl command --host HOST [--username USER] [--verified-only] [--output MODE] COMMAND
  lanctl command --host HOST [--dry-run] 'configure session
    ... configuration commands ...
  commit'
  lanctl command --replay DIRECTORY COMMAND

` + runningConfigUsage + `
  copy running-config client:PATH [--key-profile ALIAS]
  copy client:PATH running-config {--dry-run|--apply} [--key-profile ALIAS]
  show version | show device
  show capabilities
  show visual {ports|poe|wireless|vlan [all]|lag}
  show interfaces status
  show wlans

Standalone wired VLAN shortcuts (apply unless --dry-run is specified):
  vlan dot1q {enable|disable} [--dry-run]
  vlan rename ID NAME [--dry-run]

Options before COMMAND apply to the connection. Put command-specific flags after COMMAND.
Use the connected shell and ? for capability-specific commands and staged configuration.
`

func Run(ctx context.Context, args []string, in *os.File, out, stderr io.Writer, version string) (status int) {
	ctx, args, finish, err := debuglog.Start(ctx, args, "lanctl", stderr)
	if err != nil {
		return report(stderr, err)
	}
	if finish != nil {
		defer func() { finish(status == 0) }()
	}
	ctx = firmware.WithWarningOutput(ctx, stderr)
	switch {
	case isHelp(args) || len(args) == 0 && !shellio.IsTerminal(in):
		fmt.Fprint(out, usage)
		return 0
	case slices.Equal(args, []string{"--version"}):
		fmt.Fprintln(out, "lanctl", version)
		return 0
	case len(args) > 0:
		switch args[0] {
		case "devices":
			if len(args) != 1 {
				return report(stderr, errors.New("usage: lanctl devices"))
			}
			return report(stderr, inventory.List(out))
		case "backup-key":
			return wificli.LanBackupKey(args[1:], out, stderr)
		case "api":
			return runAPI(ctx, args[1:], in, out, stderr, version)
		case "command":
			return report(stderr, oneShot(ctx, args[1:], in, out, stderr))
		case "shell":
			args = args[1:]
		}
	}
	return report(stderr, runShell(ctx, args, in, out, stderr))
}

func report(stderr io.Writer, err error) int {
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, "lanctl:", err)
	return 1
}

func isHelp(words []string) bool {
	return len(words) == 1 && (words[0] == "--help" || words[0] == "-h" || words[0] == "help")
}

func bindTarget(flags *flag.FlagSet, t *target) {
	flags.BoolVar(&t.AllowHTTP, "allow-http", false, "force plain HTTP for a bare host")
	flags.BoolVar(&t.VerifiedOnly, "verified-only", false, "require operation-specific verified profile")
}

func oneShot(ctx context.Context, args []string, in *os.File, out, stderr io.Writer) error {
	if isHelp(args) {
		_, err := fmt.Fprint(out, commandUsage)
		return err
	}
	var t target
	flags := flag.NewFlagSet("lanctl command", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	bindTarget(flags, &t)
	flags.StringVar(&t.Host, "host", "", "management endpoint")
	flags.StringVar(&t.Replay, "replay", "", "wireless replay directory")
	flags.StringVar(&t.Username, "username", "", "management username")
	output := flags.String("output", "simple", "table output")
	dryRun := flags.Bool("dry-run", false, "preview a staged configuration block or VLAN shortcut")
	force := flags.Bool("force", false, "allow a supported standalone protected-port change")
	if err := flags.Parse(args); err != nil {
		return err
	}
	words := flags.Args()
	if (t.Host == "") == (t.Replay == "") || t.Replay != "" && (t.Username != "" || t.AllowHTTP) || len(words) == 0 {
		return errors.New("command requires one of --host or --replay and a command; see command --help")
	}
	if strings.EqualFold(strings.Join(words, " "), visualCommand) {
		return errVisualPaneRequired
	}
	shortcut, err := switchcli.ParseVLANShortcut(words, *dryRun, *force)
	if err != nil {
		return err
	}
	var block [][]string
	if shortcut == nil {
		if *force {
			return errors.New("--force before COMMAND is only supported for standalone VLAN rename")
		}
		block, err = parseSessionBlock(words, *dryRun)
		if err != nil {
			return err
		}
	}
	mode, err := shellio.ParseOutputMode(*output)
	if err != nil {
		return err
	}
	dev, err := openDevice(ctx, t, in, shellio.WithOutputMode(out, mode), stderr, nil)
	if err != nil {
		return err
	}
	if shortcut != nil {
		defer dev.Close()
		return shortcut.Execute(ctx, dev.Wired, stderr)
	}
	s := bindSession(dev, out, stderr)
	defer s.close()
	if block != nil {
		return s.executeSessionBlock(ctx, block, *dryRun)
	}
	return s.execute(ctx, words)
}

func (s *commandSession) executeSessionBlock(ctx context.Context, block [][]string, dryRun bool) error {
	if dryRun {
		ctx = shellio.WithPreviewOnly(ctx)
	}
	for i, line := range block {
		if stagedBlockEdit(line) && !s.configuring() {
			return fmt.Errorf("configuration command %d: staged edits require staged configuration mode", i+1)
		}
		if err := s.execute(ctx, line); err != nil {
			return fmt.Errorf("configuration command %d: %w", i+1, err)
		}
	}
	return nil
}

func parseSessionBlock(words []string, dryRun bool) ([][]string, error) {
	if len(words) == 1 && strings.ContainsAny(words[0], "\r\n") {
		var block [][]string
		for line := range strings.SplitSeq(words[0], "\n") {
			row, err := shellio.SplitQuotedLine(strings.TrimSuffix(line, "\r"))
			if err != nil {
				return nil, errors.New("invalid quoted argument in configuration block")
			}
			if len(row) != 0 {
				block = append(block, row)
			}
		}
		if len(block) < 3 || len(block[0]) < 2 || len(block[0]) > 3 ||
			!equalCommandPrefix(block[0], []string{"configure", "session"}) ||
			len(block[0]) == 3 && strings.TrimSpace(block[0][2]) == "" ||
			!slices.Equal(block[len(block)-1], []string{"commit"}) {
			return nil, errors.New("a configuration block must start with configure session [NAME] and end with a single commit")
		}
		block[0][0], block[0][1] = "configure", "session"
		for _, row := range block[1 : len(block)-1] {
			if !stagedBlockCommand(row) {
				return nil, errors.New("a configuration block can only contain staged edits and reads before the final commit")
			}
		}
		if dryRun {
			block[len(block)-1] = []string{"commit", "--dry-run"}
		}
		return block, nil
	}
	if slices.Contains([]string{"configure", "connect", "commit", "abort", "end", "exit", "quit"}, strings.ToLower(words[0])) {
		return nil, errors.New("pass a complete configure session block as one argument or use the connected shell")
	}
	if dryRun {
		return nil, errors.New("put --dry-run before a staged configuration block, or after the copy operands")
	}
	return nil, nil
}

// Block commands must have a separate verb token. Do not split a quoted
// command name again: the wired console also matches joined command text, so
// only known staged verbs, reads and exact mode navigation may reach it.
func stagedBlockCommand(words []string) bool {
	if switchcli.IsVLANShortcut(words) {
		return false
	}
	switch strings.ToLower(words[0]) {
	case "exit", "end":
		return len(words) == 1
	case "show":
		return len(words) > 1
	default:
		return stagedBlockEdit(words)
	}
}

func stagedBlockEdit(words []string) bool {
	if strings.EqualFold(words[0], "no") {
		words = words[1:]
	}
	if len(words) == 0 {
		return false
	}
	// Only the MLD snooping family is a staged IPv6 edit. The switch
	// console validates its operands and scope in configuration mode.
	if strings.EqualFold(words[0], "ipv6") {
		prefix := []string{"ipv6", "mld", "snooping"}
		return len(words) >= len(prefix) && equalCommandPrefix(words, prefix)
	}
	return stagedEditVerb(words[0])
}

func stagedEditVerb(word string) bool {
	switch strings.ToLower(word) {
	case "description", "hostname", "interface", "ip", "lacp", "lldp", "logging",
		"loop-protection", "management", "mld", "monitor", "name", "ntp", "poe", "port-channel",
		"qos", "shutdown", "snmp-server", "spanning-tree", "storm-control", "switchport", "tagged", "vlan",
		"channel", "radio", "security", "tx-power", "wlan":
		return true
	default:
		return false
	}
}

func runShell(ctx context.Context, args []string, in *os.File, out, stderr io.Writer) error {
	if isHelp(args) {
		_, err := fmt.Fprint(out, usage)
		return err
	}
	var defaults target
	flags := flag.NewFlagSet("lanctl shell", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	bindTarget(flags, &defaults)
	editing := flags.String("editing-mode", "auto", "editing mode")
	output := flags.String("output", string(shellio.Pretty), "table output")
	if err := flags.Parse(args); err != nil {
		return err
	}
	args = flags.Args()
	if len(args) > 0 && args[0] != "connect" {
		return errors.New("unknown subcommand; see --help")
	}
	vi, err := shellio.ViMode(*editing, os.Getenv("EDITOR"))
	if err != nil {
		return err
	}
	mode, err := shellio.ParseOutputMode(*output)
	if err != nil {
		return err
	}
	formatted := shellio.WithOutputMode(out, mode)
	s := commandSession{out: out}
	defer func() { s.close() }()
	commands := func() []string {
		return append([]string{"?", "help", "exit", "quit", "connect HOST [USERNAME]", "connect --replay DIRECTORY", "disconnect"}, s.commands()...)
	}
	editor, err := shellio.Open(in, out, stderr, "lanctl", vi, func(line []rune, cursor int) ([][]rune, int) {
		return shellio.Complete(inventory.CompleteConnect(commands(), line, cursor), line, cursor)
	})
	if err != nil {
		return err
	}
	if editor != nil {
		defer editor.Close()
	}
	connect := func(words []string) error {
		if isHelp(words) {
			fmt.Fprintln(out, "connect HOST [USERNAME] | connect --replay DIRECTORY")
			return nil
		}
		if s.pending() || s.configuring() {
			return errors.New("finish or abort the configuration session before connecting")
		}
		t, err := parseConnect(defaults, words)
		if err != nil {
			return err
		}
		t.reconnectAruba = true
		// Release a previous single-session web login before reconnecting.
		s.close()
		s = commandSession{out: out}
		connectCtx := readsnapshot.Scope(ctx)
		dev, err := openDevice(connectCtx, t, in, formatted, stderr, editor)
		if err != nil {
			return err
		}
		s = bindSession(dev, out, stderr)
		if hasCommand(s.wired, visualCommand) {
			if err := s.showVisual(connectCtx, visualPortsCommand); err != nil {
				fmt.Fprintf(stderr, "lanctl: ports pane unavailable: %v\n", err)
			}
		}
		fmt.Fprintln(out, "Connected. Enter ? for supported commands.")
		return nil
	}
	if len(args) != 0 {
		if err := connect(args[1:]); err != nil {
			return err
		}
	}
	scanner := bufio.NewScanner(in)
	for {
		var line string
		if editor != nil {
			line, err = editor.ReadLineFiltered(ctx, s.prompt(), func(line string) bool {
				return wificli.LanHistoryAllowed(line) && switchcli.LanHistoryAllowed(line)
			})
			if errors.Is(err, shellio.ErrInterrupt) && ctx.Err() == nil {
				continue
			}
		} else if scanner.Scan() {
			line, err = scanner.Text(), nil
		} else if err = scanner.Err(); err == nil {
			err = io.EOF
		}
		if errors.Is(err, io.EOF) {
			if s.pending() && editor == nil {
				return errors.New("input ended with unapplied changes")
			}
			if s.pending() {
				fmt.Fprintln(out, "Pending changes discarded.")
			}
			return nil
		}
		if err != nil {
			return err
		}
		words, err := shellio.SplitQuotedLine(line)
		if err == nil && len(words) == 0 {
			continue
		}
		if err == nil {
			switch {
			case isHelp(words) || slices.Equal(words, []string{"?"}):
				lines := slices.Compact(slices.Sorted(slices.Values(commands())))
				fmt.Fprintln(out, strings.Join(lines, "\n"))
			case strings.EqualFold(words[0], "connect"):
				err = connect(words[1:])
			case len(words) == 1 && strings.EqualFold(words[0], "disconnect"):
				if s.pending() || s.configuring() {
					err = errors.New("finish or abort the configuration session before disconnecting")
				} else {
					s.close()
					s = commandSession{out: out}
					fmt.Fprintln(out, "Disconnected.")
				}
			case len(words) == 1 && (strings.EqualFold(words[0], "exit") || strings.EqualFold(words[0], "quit")) && !s.configuring():
				if !s.pending() {
					return nil
				}
				err = errors.New("pending changes; commit or abort before exiting")
			case s.wired == nil && s.wifi == nil:
				err = errors.New("no device connected; enter connect HOST [USERNAME]")
			default:
				err = s.executeShell(ctx, words, stderr, editor != nil)
				if wired, ok := s.wired.(*switchcli.LanConsole); ok && wired.Connection() == nil {
					// Reload and firmware install close the underlying session.
					// Any wireless services on that shared endpoint are stale too.
					s.close()
					s = commandSession{out: out}
				}
			}
		}
		if err != nil {
			if editor == nil {
				if s.ssh != nil && s.pending() {
					return fmt.Errorf("%w; piped shell stopped and discarded its local draft", err)
				}
				return err
			}
			fmt.Fprintln(out, "%", err)
		}
	}
}

func parseConnect(t target, words []string) (target, error) {
	if len(words) == 2 && words[0] == "--replay" && words[1] != "" && !t.AllowHTTP {
		t.Replay = words[1]
		return t, nil
	}
	if len(words) < 1 || len(words) > 2 || words[0] == "" || strings.HasPrefix(words[0], "-") {
		return target{}, errors.New("usage: connect HOST [USERNAME] | connect --replay DIRECTORY")
	}
	t.Host = words[0]
	if len(words) == 2 {
		t.Username = words[1]
	}
	return t, nil
}

func bindSession(dev *device, out, stderr io.Writer) commandSession {
	s := commandSession{out: out}
	if dev.arubaReconnect != nil {
		s.ssh = dev.arubaReconnect
	}
	if dev.Wired != nil {
		s.wired = dev.Wired
	}
	if dev.Wireless != nil {
		s.wifi = dev.Wireless
	}
	s.configuration = func(ctx context.Context, words []string) error { return runConfiguration(ctx, dev, words, out, stderr) }
	s.configCopy = func() (export, restore bool) { return configurationCopyCapabilities(dev) }
	return s
}
