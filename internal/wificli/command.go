package wificli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/switchctl/internal/display"
	"github.com/cavanaug/switchctl/internal/shellio"
	"github.com/cavanaug/switchctl/internal/wireless"
)

const commandUsage = `Usage:
  wifictl command [--output MODE] --host HOST [--username USER] show RESOURCE
  wifictl command [--output MODE] --host HOST [--username USER] scan RADIO
  wifictl command [--output MODE] --replay DIRECTORY show RESOURCE

Tables default to --output simple. Use --output pretty for styled tables on a terminal.
Use show capabilities to see which commands the access point supports.
`

func (c CLI) runCommand(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("command", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var target Target
	flags.Func("host", "", singleValue(&target.Host))
	flags.Func("username", "", singleValue(&target.Username))
	flags.Func("replay", "", singleValue(&target.Replay))
	output := flags.String("output", "simple", "")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err := fmt.Fprint(out, commandUsage)
			return err
		}
		return invalid("invalid command flags; see command --help")
	}
	outputMode, err := shellio.ParseOutputMode(*output)
	if err != nil {
		return invalid("--output must be simple or pretty")
	}
	if (target.Host == "") == (target.Replay == "") || target.Replay != "" && target.Username != "" {
		return invalid("provide one --host or --replay; see command --help")
	}
	if operation, _, err := readCommand(flags.Args()); err != nil || operation == "pending" {
		return invalid("expected show RESOURCE or scan RADIO; see command --help")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	s := console{cli: c, out: shellio.WithOutputMode(out, outputMode)}
	if err := s.connect(ctx, target); err != nil {
		return err
	}
	defer s.disconnect()
	return s.read(ctx, flags.Args())
}

func readCommand(words []string) (operation, radio string, err error) {
	if len(words) == 2 && words[0] == "scan" && words[1] != "" {
		return "scan", words[1], nil
	}
	if len(words) == 2 && words[0] == "show" {
		switch words[1] {
		case "version":
			return "device", "", nil
		case "pending":
			return "pending", "", nil
		case "device", "capabilities", "wlans", "radios", "clients", "neighbors", "survey", "visual":
			return words[1], "", nil
		}
	}
	return "", "", invalid("expected show RESOURCE or scan RADIO")
}

func (s *console) read(ctx context.Context, words []string) error {
	operation, radio, err := readCommand(words)
	if err != nil {
		return err
	}
	switch operation {
	case "visual":
		return s.showVisual(ctx)
	case "device":
		_, err = fmt.Fprintf(s.out, "%s %s\nFirmware: %s\n",
			display.Value(s.device.Vendor), display.Value(s.device.Model), display.Value(s.device.Firmware))
		return err
	case "capabilities":
		_, err = fmt.Fprintf(s.out, "Bands: %s\nCommands:\n%s\n", bands(s.caps.Bands), strings.Join(s.commands(), "\n"))
		return err
	case "pending":
		if s.draft == nil {
			_, err = fmt.Fprintln(s.out, "No pending change.")
		} else {
			err = describeChange(s.out, "Pending", *s.draft)
		}
		return err
	}
	result, err := runRead(ctx, s.backend, operation, radio, s.caps)
	if err != nil {
		return err
	}
	return printObservation(s.out, result)
}

func (s *console) showPassphrase(ctx context.Context, args []string) error {
	if len(args) != 2 || args[1] != "passphrase" || !wireless.ValidSSID(args[0]) {
		return invalid("usage: show wlan SSID passphrase")
	}
	if !s.interactive {
		return invalid("show wlan SSID passphrase requires an interactive terminal")
	}
	if s.passphrases == nil {
		return wireless.Unsupported("reading saved WLAN passphrases is not available on this access point")
	}
	passphrase, err := s.passphrases.WLANPassphrase(ctx, args[0])
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(s.out, "Saved passphrase:", passphrase)
	return err
}

func printObservation(out io.Writer, result any) error {
	var table *shellio.Table
	switch rows := result.(type) {
	case []wireless.WLANState:
		table = shellio.NewTable(out, "SSID", "SECURITY", "BANDS", "VLAN", "BSSs", "STATUS")
		table.Column(3, shellio.Number)
		table.Column(4, shellio.Number)
		for _, wlan := range rows {
			security := string(wlan.Security)
			if security == "" {
				security = wlan.NativeSecurity
			}
			if wlan.CredentialCount != nil && *wlan.CredentialCount > 1 {
				security += fmt.Sprintf(" (PPSK: %d credentials)", *wlan.CredentialCount)
			}
			status := ""
			if wlan.Inconsistent {
				status = "inconsistent"
			}
			table.Row(wlan.SSID, security, bands(wlan.Bands),
				number(wlan.VLAN), strconv.Itoa(len(wlan.Instances)), status)
			if wlan.Inconsistent {
				table.MarkCell(5, shellio.Warning)
			}
		}
	case []wireless.Radio:
		headers := []string{"RADIO", "BAND", "CHANNEL", "WIDTH (MHz)", "POWER (dBm)"}
		hasMAC := slices.ContainsFunc(rows, func(r wireless.Radio) bool { return r.MAC != "" })
		hasCountry := slices.ContainsFunc(rows, func(r wireless.Radio) bool { return r.Country != "" })
		if hasMAC {
			headers = append(headers, "MAC")
		}
		if hasCountry {
			headers = append(headers, "COUNTRY")
		}
		table = shellio.NewTable(out, headers...)
		table.Column(0, shellio.Interface)
		table.Column(2, shellio.Number)
		table.Column(3, shellio.Number)
		table.Column(4, shellio.Number)
		if hasMAC {
			table.Column(5, shellio.MACAddress)
		}
		for _, radio := range rows {
			width := number(radio.WidthMHz)
			if radio.WidthMHz == nil && radio.NativeWidth != "" {
				width = radio.NativeWidth
			}
			cells := []string{radio.ID, string(radio.Band), number(radio.Channel), width, number(radio.TxPowerDBm)}
			if hasMAC {
				cells = append(cells, radio.MAC)
			}
			if hasCountry {
				cells = append(cells, radio.Country)
			}
			table.Row(cells...)
		}
	case []wireless.Client:
		table = shellio.NewTable(out, "CLIENT", "RADIO", "INTERFACE", "SIGNAL (dBm)")
		table.Column(0, shellio.MACAddress)
		table.Column(1, shellio.Interface)
		table.Column(2, shellio.Interface)
		table.Column(3, shellio.Number)
		for _, client := range rows {
			table.Row(client.MAC, client.RadioID, client.Interface,
				number(client.SignalDBm))
		}
	case wireless.Scan:
		if _, err := fmt.Fprintf(out, "Cached: %t; complete: %t\n", rows.Cached, rows.Complete); err != nil {
			return err
		}
		headers := []string{"SSID", "BSSID", "RADIO", "FREQUENCY (MHz)", "SIGNAL (dBm)"}
		hasWidth := slices.ContainsFunc(rows.Neighbors, func(n wireless.Neighbor) bool { return n.WidthMHz != nil })
		if hasWidth {
			headers = append(headers, "WIDTH (MHz)")
		}
		table = shellio.NewTable(out, headers...)
		table.Column(1, shellio.MACAddress)
		table.Column(2, shellio.Interface)
		table.Column(3, shellio.Number)
		table.Column(4, shellio.Number)
		if hasWidth {
			table.Column(5, shellio.Number)
		}
		for _, neighbor := range rows.Neighbors {
			ssid := "-"
			if neighbor.SSID != nil {
				ssid = *neighbor.SSID
			}
			cells := []string{ssid, neighbor.BSSID, neighbor.RadioID, number(neighbor.FrequencyMHz), number(neighbor.SignalDBm)}
			if hasWidth {
				cells = append(cells, number(neighbor.WidthMHz))
			}
			table.Row(cells...)
		}
	case []wireless.Survey:
		table = shellio.NewTable(out, "RADIO", "FREQUENCY (MHz)", "NOISE (dBm)", "ACTIVE (ms)", "BUSY (ms)", "UTILIZATION (%)", "IN USE")
		table.Column(0, shellio.Interface)
		table.Column(1, shellio.Number)
		table.Column(2, shellio.Number)
		table.Column(3, shellio.Number)
		table.Column(4, shellio.Number)
		table.Column(5, shellio.Number)
		for _, survey := range rows {
			table.Row(survey.RadioID, strconv.Itoa(survey.FrequencyMHz), number(survey.NoiseDBm),
				number(survey.ActiveMS), number(survey.BusyMS), number(survey.Utilization), strconv.FormatBool(survey.InUse))
		}
	default:
		return wireless.Unavailable("unexpected wireless observation")
	}
	return table.Flush()
}

func number[T int | uint64 | float64](value *T) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprint(*value)
}

func bands(values []wireless.Band) string {
	var names []string
	for _, band := range values {
		names = append(names, string(band))
	}
	return strings.Join(names, ",")
}
