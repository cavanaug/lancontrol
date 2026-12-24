package wificli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/cavanaug/switchctl/internal/display"
	"github.com/cavanaug/switchctl/internal/firmware"
	"github.com/cavanaug/switchctl/internal/inventory"
	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/wireless"
)

const connectHelp = "connect HOST [USERNAME] | connect --replay DIRECTORY"

type console struct {
	cli           CLI
	out           io.Writer
	backend       wireless.Backend
	device        wireless.Device
	host          string
	caps          wireless.Capabilities
	configuring   bool
	interactive   bool
	verifiedOnly  bool
	draft         *wireless.Mutation
	readKey       func() (string, error)
	passphrases   wireless.WLANPassphraseReader
	releases      firmware.OpenWrtReleaseReader
	releaseNotice shellio.OpenWrtReleaseNotice
}

func humanStatus(stderr io.Writer, err error) int {
	if err == nil {
		return 0
	}
	fmt.Fprintln(stderr, "wifictl:", humanError(err))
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
		return invalid("usage: wifictl shell [--verified-only] [--editing-mode MODE] [--output MODE] [connect HOST [USERNAME]]")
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
	s := console{cli: c, out: shellio.WithOutputMode(out, outputMode), verifiedOnly: *verifiedOnly}
	defer s.disconnect()
	// The editor needs the original terminal file for line editing.
	editor, err := shellio.Open(in, out, stderr, "wifictl", vi, func(line []rune, cursor int) ([][]rune, int) {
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
			return editor.ReadLine(ctx, s.prompt())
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
		if err == nil && len(words) == 1 && (words[0] == "exit" || words[0] == "quit") {
			if s.configuring {
				s.configuring = false
				continue
			}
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
	return wireless.Unavailable("shell canceled")
}

func splitLine(line string) ([]string, error) {
	words, err := shellio.SplitQuotedLine(line)
	if err != nil {
		return nil, invalid(err.Error())
	}
	return words, nil
}

func (s *console) prompt() string {
	if s.backend == nil {
		return "wifictl# "
	}
	label := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s.device.Model)
	if s.configuring {
		label += "(config)"
	}
	return label + "# "
}

func (s *console) connect(ctx context.Context, target Target) error {
	if s.draft != nil {
		return invalid("pending change; commit or abort, then disconnect before connecting")
	}
	if s.cli.Connect == nil {
		return wireless.Unavailable("no wireless connector is configured")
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
	device, err := backend.Device(ctx)
	if err != nil {
		backend.Close()
		return err
	}
	caps, err := backend.Capabilities(ctx)
	if err != nil {
		backend.Close()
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
	s.backend, s.device, s.caps = backend, device, caps
	s.host = visualEndpointHost(target.Host)
	return nil
}

func (s *console) disconnect() {
	s.releaseNotice.Cancel()
	if s.backend != nil {
		s.backend.Close()
		s.backend = nil
	}
	s.device, s.caps = wireless.Device{}, wireless.Capabilities{}
	s.host = ""
	s.draft, s.configuring = nil, false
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
	case len(words) >= 2 && words[0] == "show" && words[1] == "wlan":
		return s.showPassphrase(ctx, words[2:])
	case len(words) >= 2 && words[0] == "disconnect" && words[1] == "client":
		return s.read(ctx, words)
	case words[0] == "show" || words[0] == "scan":
		return s.read(ctx, words)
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
	if s.caps.ClientDisconnect {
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
		if s.draft == nil && s.caps.WLANWrite {
			commands = append(commands, "wlan create SSID SECURITY BANDS VLAN", "wlan update SSID SECURITY BANDS VLAN [replace-key]", "wlan delete SSID")
		}
		if s.draft == nil && s.caps.RadioWrite {
			commands = append(commands, "radio ID channel NUMBER", "radio ID width MHZ", "radio ID tx-power DBM")
		}
	} else if s.caps.WLANWrite || s.caps.RadioWrite {
		commands = append(commands, "configure session")
	}
	return commands
}
