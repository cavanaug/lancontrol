package wificli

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
	"time"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const connectHelp = "connect HOST [USERNAME] | connect --replay DIRECTORY"

type console struct {
	cli             CLI
	out             io.Writer
	stderr          io.Writer
	backend         wireless.Backend
	device          wireless.Device
	mode            operatingMode
	host            string
	lanctl          bool
	caps            wireless.Capabilities
	configuring     bool
	editMode        editMode
	wlanTarget      wlanEditor
	radioTarget     radioSelection
	interactive     bool
	plaintextPrompt func(context.Context) bool
	verifiedOnly    bool
	draft           *wireless.Mutation
	readKey         func() (string, error)
	passphrases     wireless.WLANPassphraseReader
	releases        firmware.OpenWrtReleaseReader
	releaseNotice   shellio.OpenWrtReleaseNotice
}

func humanStatus(stderr io.Writer, err error) int {
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, "lanctl:", humanError(err))
	return 1
}

func humanError(err error) string {
	var failure *wireless.Failure
	if errors.As(err, &failure) {
		return failure.Message
	}
	return "wireless command failed"
}

func (c CLI) runShell(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("shell", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	mode := flags.String("editing-mode", "auto", "")
	output := flags.String("output", string(shellio.Pretty), "")
	verifiedOnly := flags.Bool("verified-only", false, "")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := fmt.Fprint(out, usage)
			return err
		}
		return invalid("usage: lanctl shell [--verified-only] [--editing-mode MODE] [--output MODE] [connect HOST [USERNAME]]")
	}
	outputMode, err := shellio.ParseOutputMode(*output)
	if err != nil {
		return invalid("--output must be simple or pretty")
	}
	if flags.NArg() == 2 && flags.Arg(0) == "connect" && asksHelp(flags.Args()[1:]) {
		_, err := fmt.Fprintln(out, "Usage:", connectHelp)
		return err
	}
	vi, err := shellio.ViMode(*mode, os.Getenv("EDITOR"))
	if err != nil {
		return invalid("editing mode must be auto, emacs, or vi")
	}
	s := console{cli: c, out: shellio.WithOutputMode(out, outputMode), stderr: stderr, verifiedOnly: *verifiedOnly}
	s.bindPlaintextConfirmation(in, out)
	defer s.disconnect()
	// The editor needs the original terminal file for line editing.
	editor, err := shellio.Open(in, out, stderr, "lanctl", vi, func(line []rune, cursor int) ([][]rune, int) {
		return shellio.Complete(inventory.CompleteConnect(s.commands(), line, cursor), line, cursor)
	})
	if err != nil {
		return err
	}
	var next func() (string, error)
	if editor != nil {
		s.interactive = true
		defer editor.Close()
		next = func() (string, error) {
			if s.releaseNotice.PrintReady(s.out) {
				fmt.Fprintln(s.out, firmwareUpgradeHint)
			}
			return editor.ReadLineFiltered(ctx, s.prompt(), rememberWiFiCommand)
		}
		s.readKey = func() (string, error) {
			return shellio.ReadPrompt(ctx, in.(*os.File), s.out, "WLAN passphrase: ", true)
		}
	} else {
		reader, closeInput := shellio.InterruptibleInput(ctx, in)
		defer closeInput()
		scanner := bufio.NewScanner(reader)
		next = func() (string, error) {
			if scanner.Scan() {
				return scanner.Text(), nil
			}
			if err := scanner.Err(); err != nil {
				return "", err
			}
			return "", io.EOF
		}
	}
	if flags.NArg() > 0 {
		if flags.Arg(0) != "connect" {
			return invalid("expected " + connectHelp)
		}
		if err := s.execute(ctx, flags.Args()); err != nil {
			return err
		}
	}
	for ctx.Err() == nil {
		line, err := next()
		if ctx.Err() != nil {
			break
		}
		switch {
		case errors.Is(err, shellio.ErrInterrupt):
			continue
		case errors.Is(err, io.EOF):
			if s.draft == nil {
				return nil
			}
			if editor == nil {
				return invalid("input ended with unapplied changes")
			}
			fmt.Fprintln(s.out, "\nPending changes discarded.")
			return nil
		case err != nil:
			return err
		}
		words, err := splitLine(line)
		if err == nil && len(words) == 0 {
			continue
		}
		if err == nil && !s.configuring && len(words) == 1 && (words[0] == "exit" || words[0] == "quit") {
			if s.draft == nil {
				return nil
			}
			err = invalid("pending change; commit or abort before exiting")
		}
		if err == nil {
			err = s.execute(ctx, words)
		}
		if err != nil {
			if editor == nil {
				return err
			}
			fmt.Fprintln(s.out, "%", humanError(err))
		}
	}
	return wireless.OperationFailed("shell canceled")
}

func splitLine(line string) ([]string, error) {
	words, err := shellio.SplitQuotedLine(line)
	if err != nil {
		return nil, invalid(err.Error())
	}
	return words, nil
}

func rememberWiFiCommand(line string) bool {
	words, err := splitLine(line)
	if err != nil || len(words) == 0 {
		return false
	}
	// Valid credentials are read outside the line editor. Do not remember
	// attempts to paste a shared or private key from a configuration file.
	if slices.Contains(words, "set-key") || words[0] == "key" {
		return slices.Equal(words, []string{"security", "wpa", "psk", "set-key"})
	}
	return true
}

func (s *console) bindPlaintextConfirmation(in io.Reader, out io.Writer) {
	_, outputTerminal := shellio.TerminalWidth(out)
	if !shellio.IsTerminal(in) || !outputTerminal {
		return
	}
	s.interactive = true
	s.plaintextPrompt = func(ctx context.Context) bool {
		answer, err := shellio.ReadPrompt(ctx, in.(*os.File), s.out, "Display Wi-Fi credentials in plaintext? [y/N] ", false)
		return err == nil && strings.EqualFold(strings.TrimSpace(answer), "y")
	}
}

func (s *console) confirmPlaintext(ctx context.Context) bool {
	return s.plaintextPrompt != nil && s.plaintextPrompt(ctx)
}

func (s *console) prompt() string {
	if s.backend == nil {
		return "lanctl# "
	}
	label := s.device.Model
	if s.lanctl && s.host != "" {
		label += ":" + s.host
	}
	label = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, label)
	switch {
	case s.editMode == editWLAN:
		label += "(config-wlan)"
	case s.editMode == editRadio:
		label += "(config-radio)"
	case s.configuring:
		label += "(config)"
	}
	return label + "# "
}

func (s *console) connect(ctx context.Context, target Target) error {
	if s.draft != nil {
		return invalid("pending change; commit or abort, then disconnect before connecting")
	}
	if s.cli.Connect == nil {
		return wireless.OperationFailed("no wireless connector is configured")
	}
	target, err := target.resolve()
	if err != nil {
		return err
	}
	if s.backend != nil {
		s.disconnect()
	}
	backend, err := s.cli.Connect(ctx, target)
	if err != nil {
		return err
	}
	if err := s.bindBackend(ctx, backend, target); err != nil {
		backend.Close()
		return err
	}
	return nil
}

func (s *console) bindBackend(ctx context.Context, backend wireless.Backend, target Target) error {
	device, err := backend.Device(ctx)
	if err != nil {
		return err
	}
	mode := readOperatingMode(backend)
	var caps wireless.Capabilities
	if mode.restriction == "" {
		caps, err = backend.Capabilities(ctx)
		if err != nil {
			return err
		}
		if target.Replay != "" {
			caps.WLANWrite, caps.RadioWrite, caps.Scan = false, false, false
		} else {
			s.releases, _ = backend.(firmware.OpenWrtReleaseReader)
			if s.interactive {
				if reader, ok := backend.(wireless.WLANPassphraseReader); ok && reader.SupportsWLANPassphrase() {
					s.passphrases = reader
				}
			}
		}
	}
	s.backend, s.device, s.caps, s.mode = backend, device, caps, mode
	s.host = visualEndpointHost(target.Host)
	return nil
}

func (s *console) disconnect() {
	s.releaseNotice.Cancel()
	if s.backend != nil {
		s.backend.Close()
		s.backend = nil
	}
	s.device, s.caps, s.mode = wireless.Device{}, wireless.Capabilities{}, operatingMode{}
	s.host = ""
	s.resetConfiguration()
	s.passphrases = nil
	s.releases = nil
}

func (s *console) execute(ctx context.Context, words []string) error {
	shellCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	switch {
	case len(words) == 1 && (words[0] == "?" || words[0] == "help"):
		fmt.Fprintln(s.out, strings.Join(s.commands(), "\n"))
		return nil
	case words[0] == "connect":
		if len(words) == 2 && asksHelp(words[1:]) {
			fmt.Fprintln(s.out, "Usage:", connectHelp)
			return nil
		}
		target, err := connectTarget(words[1:])
		if err != nil {
			return err
		}
		target.VerifiedOnly = s.verifiedOnly
		if err := s.connect(ctx, target); err != nil {
			return err
		}
		if s.interactive {
			s.releaseNotice.Start(shellCtx, s.releases)
		}
		if s.hasVisual() {
			if err := s.showVisual(ctx); err != nil {
				fmt.Fprintln(s.out, "Visual unavailable:", humanError(err))
			}
		}
		if s.interactive {
			if s.releaseNotice.PrintOnConnect(s.out) {
				fmt.Fprintln(s.out, firmwareUpgradeHint)
			}
		} else if shellio.ShowOpenWrtReleaseNotice(ctx, s.out, s.releases) {
			fmt.Fprintln(s.out, firmwareUpgradeHint)
		}
		fmt.Fprintf(s.out, "Connected to %s. Enter ? for commands.\n", display.Value(s.device.Model))
		return nil
	case s.backend == nil:
		return invalid("connect to an access point first")
	case len(words) == 1 && words[0] == "disconnect":
		if s.draft != nil {
			return invalid("pending change; commit or abort before disconnecting")
		}
		s.disconnect()
		return nil
	case s.mode.restriction != "" && !isModeDiagnostic(words):
		return s.mode.unsupported()
	case len(words) >= 2 && words[0] == "show" && words[1] == "wlan":
		return s.showPassphrase(ctx, words[2:])
	case len(words) >= 2 && words[0] == "disconnect" && words[1] == "client":
		if s.configuring || s.draft != nil {
			return invalid("finish the configuration session before disconnecting a client")
		}
		return s.read(ctx, words)
	case words[0] == "show" || words[0] == "scan":
		return s.read(ctx, words)
	case words[0] == "copy":
		return s.copyConfig(ctx, words)
	default:
		return s.configure(ctx, words)
	}
}

func connectTarget(args []string) (Target, error) {
	switch {
	case len(args) == 2 && args[0] == "--replay" && args[1] != "":
		return Target{Replay: args[1]}, nil
	case (len(args) == 1 || len(args) == 2) && args[0] != "" && !strings.HasPrefix(args[0], "-"):
		target := Target{Host: args[0]}
		if len(args) == 2 {
			target.Username = args[1]
		}
		return target, nil
	default:
		return Target{}, invalid("usage: " + connectHelp)
	}
}

func (s *console) commands() []string {
	commands := []string{"?", "help", "exit", "quit", "connect HOST [USERNAME]", "connect --replay DIRECTORY"}
	if s.backend == nil {
		return commands
	}
	commands = append(commands, "disconnect", "show version", "show device", "show capabilities")
	if s.mode.restriction != "" {
		return commands
	}
	if _, ok := s.runningConfigReader(); ok {
		commands = append(commands, "show running-config", "show running-config sanitized")
		if _, ok := s.backend.(wireless.RunningConfigSecretsReader); ok {
			commands = append(commands, "show running-config --key-profile ALIAS")
			if s.interactive {
				commands = append(commands, "show running-config plaintext")
			}
		}
		if _, ok := s.runningConfigBackupReader(); ok {
			commands = append(commands, "copy running-config client:PATH [--key-profile ALIAS]")
		}
		if s.supportsConfigRestore() {
			commands = append(commands, "copy client:PATH running-config {--dry-run|--apply} [--key-profile ALIAS]")
		}
	}
	if s.releases != nil {
		commands = append(commands, "show images available")
	}
	if s.hasVisual() {
		commands = append(commands, "show visual")
	}
	if s.caps.Radios {
		commands = append(commands, "show rf [RADIO] [detail]")
	}
	if s.caps.Clients {
		commands = append(commands, "show clients [detail]")
	}
	if s.caps.ClientDisconnect && !s.configuring && s.draft == nil {
		commands = append(commands, "disconnect client MAC interface IFACE {--dry-run|--apply}")
	}
	if s.passphrases != nil {
		commands = append(commands, "show wlan SSID passphrase")
	}
	for _, read := range []struct {
		operation string
		available bool
	}{
		{"wlans", s.caps.WLANs}, {"radios", s.caps.Radios},
		{"neighbors", s.caps.Neighbors}, {"survey", s.caps.Survey}, {"regulatory", s.caps.Regulatory},
	} {
		if read.available {
			commands = append(commands, "show "+read.operation)
		}
	}
	if s.caps.Scan {
		commands = append(commands, "scan RADIO [frequency MHZ ...]")
	}
	if s.draft != nil {
		commands = append(commands, "show pending", "commit", "commit --dry-run", "abort")
	}
	if s.configuring {
		commands = append(commands, "end")
		if s.draft == nil {
			commands = append(commands, "abort")
		}
		switch s.editMode {
		case editWLAN:
			commands = append(commands, "radio policy dot11 24ghz", "radio policy dot11 5ghz", "radio policy dot11 6ghz", "no security wpa akm dot1x",
				"security wpa wpa2", "no security wpa wpa2", "security wpa wpa3", "no security wpa wpa3",
				"security wpa akm psk", "security wpa akm sae", "vlan VLAN")
			if s.readKey != nil {
				commands = append(commands, "security wpa psk set-key")
			}
		case editRadio:
			commands = append(commands, "channel NUMBER", "channel auto", "channel width MHZ", "tx-power DBM")
		default:
			if s.canEditWLAN() && (s.draft == nil || s.draft.WLAN != nil) {
				commands = append(commands, "wlan SSID")
				if s.draft == nil {
					commands = append(commands, "no wlan SSID")
				}
			}
			if s.canEditRadio() && (s.draft == nil || s.draft.Radio != nil) {
				commands = append(commands, "radio 24ghz", "radio 5ghz", "radio 6ghz")
			}
		}
	} else if s.canEditWLAN() || s.canEditRadio() {
		commands = append(commands, "configure session")
	}
	return commands
}
