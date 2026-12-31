package wificli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const commandUsage = `Usage:
  lanctl command [--output MODE] --host HOST [--username USER] show RESOURCE
  lanctl command --host HOST [--username USER] show running-config
  lanctl command --host HOST [--username USER] show running-config {sanitized|plaintext}
  lanctl command --host HOST [--username USER] show running-config --key-profile ALIAS
  lanctl command --host HOST copy running-config client:PATH [--key-profile ALIAS]
  lanctl command --host HOST copy client:PATH running-config {--dry-run|--apply} [--key-profile ALIAS]
  lanctl command [--output MODE] --host HOST [--username USER] show clients [detail]
  lanctl command [--output MODE] --host HOST [--username USER] show images available
  lanctl command --host HOST [--username USER] disconnect client MAC interface IFACE {--dry-run|--apply}
  lanctl command [--output MODE] --host HOST [--username USER] show rf [RADIO] [detail]
  lanctl command [--output MODE] --host HOST [--username USER] scan RADIO [frequency MHZ ...]
  lanctl command [--output MODE] --replay DIRECTORY show RESOURCE

Tables default to --output simple. Use --output pretty for styled tables on a terminal.
Use show capabilities to see which commands the access point supports.
Use --verified-only to require a verified OpenWrt build for firmware-dependent features.
`

const firmwareUpgradeHint = "Use lanctl to perform firmware upgrades."

func (c CLI) runCommand(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("command", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var target Target
	flags.Func("host", "", singleValue(&target.Host))
	flags.Func("username", "", singleValue(&target.Username))
	flags.Func("replay", "", singleValue(&target.Replay))
	flags.BoolVar(&target.VerifiedOnly, "verified-only", false, "")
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
	words := flags.Args()
	if len(words) > 0 && words[0] == "copy" {
		if _, err := parseConfigCopy(words); err != nil {
			return err
		}
	} else if operation, _, _, err := readCommand(words); err != nil || operation == "pending" {
		return invalid("expected show RESOURCE, scan RADIO, disconnect client, or copy; see command --help")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	s := console{cli: c, out: shellio.WithOutputMode(out, outputMode), stderr: stderr}
	s.bindPlaintextConfirmation(in, out)
	if err := s.connect(ctx, target); err != nil {
		return err
	}
	defer s.disconnect()
	return s.execute(ctx, words)
}

func addScanFrequency(frequencies *[]int, value string) error {
	frequency, err := strconv.Atoi(value)
	if err != nil || frequency <= 0 || slices.Contains(*frequencies, frequency) {
		return invalid("scan frequencies must be distinct positive integers in MHz")
	}
	*frequencies = append(*frequencies, frequency)
	return nil
}

func readCommand(words []string) (operation, radio string, frequencies []int, err error) {
	if len(words) == 4 && words[0] == "show" && words[1] == "running-config" && words[2] == "--key-profile" {
		return "running-config", "", nil, nil
	}
	if len(words) == 3 && words[0] == "show" && words[1] == "running-config" &&
		(words[2] == "sanitized" || words[2] == "plaintext") {
		return "running-config", "", nil, nil
	}
	if len(words) >= 2 && words[0] == "disconnect" && words[1] == "client" {
		_, _, err := parseClientDisconnectCommand(words)
		return wireless.DisconnectClient, "", nil, err
	}
	if slices.Equal(words, []string{"show", "clients", "detail"}) {
		return "clients", "", nil, nil
	}
	if slices.Equal(words, []string{"show", "images", "available"}) {
		return "images available", "", nil, nil
	}
	if len(words) >= 2 && words[0] == "show" && words[1] == "rf" {
		selection := words[2:]
		if len(selection) > 0 && selection[len(selection)-1] == "detail" {
			selection = selection[:len(selection)-1]
		}
		switch {
		case len(selection) == 0:
			return "rf", "", nil, nil
		case len(selection) == 1 && selection[0] != "":
			return "rf", selection[0], nil, nil
		default:
			return "", "", nil, invalid("usage: show rf [RADIO] [detail]")
		}
	}
	if len(words) >= 2 && words[0] == "scan" && words[1] != "" {
		if len(words) == 2 {
			return "scan", words[1], nil, nil
		}
		if len(words) > 3 && words[2] == "frequency" {
			for _, value := range words[3:] {
				if err := addScanFrequency(&frequencies, value); err != nil {
					return "", "", nil, err
				}
			}
			return "scan", words[1], frequencies, nil
		}
	}
	if len(words) == 2 && words[0] == "show" {
		switch words[1] {
		case "version":
			return "device", "", nil, nil
		case "pending":
			return "pending", "", nil, nil
		case "device", "capabilities", "wlans", "radios", "clients", "neighbors", "survey", "regulatory", "visual", "running-config":
			return words[1], "", nil, nil
		}
	}
	return "", "", nil, invalid("expected show RESOURCE or scan RADIO [frequency MHZ ...]")
}

func (s *console) read(ctx context.Context, words []string) error {
	operation, radio, frequencies, err := readCommand(words)
	if err != nil {
		return err
	}
	if words[0] == "show" {
		ctx = readsnapshot.Ensure(ctx)
	}
	switch operation {
	case "running-config":
		return s.showRunningConfig(ctx, words[2:])
	case wireless.DisconnectClient:
		mutation, apply, err := parseClientDisconnectCommand(words)
		if err != nil {
			return err
		}
		change, err := runMutation(ctx, s.backend, s.caps, mutation, apply)
		if err != nil {
			return err
		}
		target := change.ClientDisconnect
		if target == nil {
			return wireless.OperationFailed("client disconnect did not return a station")
		}
		action := "Would disconnect"
		if change.Applied {
			action = "Disconnected"
		}
		_, err = fmt.Fprintf(s.out, "%s %s on %s; reconnect block: %d seconds.\n",
			action, display.Value(target.MAC), display.Value(target.Interface), change.ReconnectBlockSeconds)
		return err
	case "visual":
		return s.showVisual(ctx)
	case "images available":
		return s.showAvailableImages(ctx)
	case "rf":
		report, err := wireless.ReadRFReport(ctx, s.backend, s.caps)
		if err != nil {
			return err
		}
		return printRFReport(s.out, report, radio, words[len(words)-1] == "detail")
	case "device":
		_, err = fmt.Fprintf(s.out, "%s %s\nFirmware: %s\n",
			display.Value(s.device.Vendor), display.Value(s.device.Model), display.Value(s.device.Firmware))
		if err != nil {
			return err
		}
		return s.showOperatingMode()
	case "capabilities":
		return s.showCapabilities(nil)
	case "pending":
		if s.draft == nil {
			_, err = fmt.Fprintln(s.out, "No pending change.")
		} else {
			err = describeChange(s.out, "Pending", *s.draft)
		}
		return err
	}
	result, err := runRead(ctx, s.backend, operation, radio, s.caps, frequencies...)
	if err != nil {
		return err
	}
	if clients, ok := result.([]wireless.Client); ok {
		return printClients(s.out, clients, len(words) == 3)
	}
	return printObservation(s.out, result)
}

func (s *console) showCapabilities(label func(string) string) error {
	if err := s.showOperatingMode(); err != nil {
		return err
	}
	if s.mode.restriction != "" {
		if _, err := fmt.Fprintln(s.out, "Mode restriction:", display.Value(s.mode.restriction)); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(s.out, "Bands: %s\n", bands(s.caps.Bands)); err != nil {
		return err
	}
	commands := s.commands()
	if label != nil {
		for i, name := range commands {
			commands[i] = label(name)
		}
	}
	_, err := fmt.Fprintf(s.out, "Commands:\n%s\n", strings.Join(commands, "\n"))
	return err
}

func (s *console) showAvailableImages(ctx context.Context) error {
	if s.releases == nil {
		return wireless.Unsupported("firmware release checks are not available on this connection")
	}
	releases, err := s.releases.OpenWrtReleases(ctx)
	if err != nil {
		return wireless.OperationFailed(err.Error())
	}
	if err := shellio.ShowOpenWrtReleases(s.out, releases); err != nil {
		return err
	}
	_, err = fmt.Fprintln(s.out, firmwareUpgradeHint)
	return err
}

func parseClientDisconnectCommand(words []string) (wireless.Mutation, bool, error) {
	if len(words) != 6 || words[3] != "interface" || words[5] != "--apply" && words[5] != "--dry-run" {
		return wireless.Mutation{}, false, invalid("usage: disconnect client MAC interface IFACE {--dry-run|--apply}")
	}
	mutation := wireless.Mutation{
		Version: 1, Operation: wireless.DisconnectClient,
		Client: &wireless.ClientDisconnect{MAC: words[2], Interface: words[4]},
	}
	return mutation, words[5] == "--apply", mutation.Validate()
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
	case wireless.Regulatory:
		table = shellio.NewTable(out, "SCOPE", "COUNTRY")
		if rows.EffectiveCountry != "" {
			table.Row("Effective (global)", rows.EffectiveCountry)
		}
		for _, phy := range slices.Sorted(maps.Keys(rows.PHYCountries)) {
			table.Row("Effective ("+phy+")", rows.PHYCountries[phy])
		}
		for _, id := range slices.Sorted(maps.Keys(rows.ConfiguredCountries)) {
			country := rows.ConfiguredCountries[id]
			if country == "" {
				country = "-"
			}
			table.Row("Configured ("+id+")", country)
		}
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
		return printClients(out, rows, true)
	case wireless.Scan:
		if _, err := fmt.Fprintf(out, "Cached: %t; complete: %t\n", rows.Cached, rows.Complete); err != nil {
			return err
		}
		if len(rows.RequestedMHz) != 0 {
			if _, err := fmt.Fprintf(out, "Operating frequency (MHz): %s; requested: %v; fresh neighbors heard on: %v\n",
				number(rows.OperatingFrequencyMHz), rows.RequestedMHz, rows.ObservedMHz); err != nil {
				return err
			}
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
		return wireless.OperationFailed("unexpected wireless observation")
	}
	return table.Flush()
}

func printClients(out io.Writer, clients []wireless.Client, detail bool) error {
	if len(clients) == 0 {
		_, err := fmt.Fprintln(out, "No associated stations.")
		return err
	}
	linkHeader := "LINK"
	if detail {
		linkHeader = "LINK RATE"
	}
	clients = slices.Clone(clients)
	slices.SortFunc(clients, func(a, b wireless.Client) int {
		return cmp.Or(cmp.Compare(a.RadioID, b.RadioID), cmp.Compare(a.SSID, b.SSID),
			cmp.Compare(a.Interface, b.Interface), cmp.Compare(a.MAC, b.MAC))
	})
	table := shellio.NewTable(out, "INTERFACE", "CLIENT MAC", "HOST", "SIGNAL/NOISE/SNR", linkHeader)
	table.Column(1, shellio.MACAddress)
	for _, client := range clients {
		ssid := client.SSID
		if ssid == "" {
			ssid = "-"
		}
		iface := client.Interface
		if iface == "" {
			iface = "-"
		}
		host := client.Hostname
		parts := map[int][]shellio.CellPart{3: clientSignalParts(client)}
		var link string
		if detail {
			hints := client.IPAddresses
			if host != "" {
				hints = append([]string{host}, hints...)
			}
			host = strings.Join(hints, ", ")
			parts[4] = []shellio.CellPart{
				{Text: "RX " + formatClientLink(client.RX)},
				{Text: "TX " + formatClientLink(client.TX), BreakBefore: true},
			}
		} else {
			link = clientLinkMbps(client.RX) + " / " + clientLinkMbps(client.TX)
			if host == "" && len(client.IPAddresses) > 0 {
				host = client.IPAddresses[0]
			}
		}
		if host == "" {
			host = "-"
		}
		table.RowWithParts(parts, iface+"/"+ssid, client.MAC, host, "", link)
	}
	return table.Flush()
}

func clientSignalParts(client wireless.Client) []shellio.CellPart {
	var snr *int
	if client.SignalDBm != nil && client.NoiseDBm != nil {
		snr = new(*client.SignalDBm - *client.NoiseDBm)
	}
	return []shellio.CellPart{
		rfReading(client.SignalDBm, -67, -75, false),
		{Text: " / "},
		rfReading(client.NoiseDBm, -90, -81, true),
		{Text: " / "},
		rfReading(snr, 25, 15, false),
	}
}

func rfReading(value *int, green, yellow int, lowerIsBetter bool) shellio.CellPart {
	if value == nil {
		return shellio.CellPart{Text: "-"}
	}
	score := *value
	if lowerIsBetter {
		score, green, yellow = -score, -green, -yellow
	}
	role := shellio.Fault
	switch {
	case score >= green:
		role = shellio.Success
	case score >= yellow:
		role = shellio.Warning
	}
	return shellio.CellPart{Text: strconv.Itoa(*value), Role: role}
}

func clientLinkMbps(link *wireless.ClientLink) string {
	if link == nil || link.BitrateKbps == 0 {
		return "-"
	}
	return strconv.FormatFloat(float64(link.BitrateKbps)/1000, 'f', -1, 64)
}

func formatClientLink(link *wireless.ClientLink) string {
	mbps := clientLinkMbps(link)
	if mbps == "-" {
		return mbps
	}
	parts := []string{mbps + " Mb/s"}
	if link.WidthMHz != 0 {
		parts = append(parts, fmt.Sprintf("%d MHz", link.WidthMHz))
	}
	if link.MCS != nil {
		parts = append(parts, fmt.Sprintf("MCS %d", *link.MCS))
	}
	if link.SpatialStreams != 0 {
		parts = append(parts, fmt.Sprintf("%d streams", link.SpatialStreams))
	}
	if link.ShortGI != nil && *link.ShortGI {
		parts = append(parts, "short GI")
	}
	if link.GuardIntervalNS != 0 {
		parts = append(parts, fmt.Sprintf("%d ns GI", link.GuardIntervalNS))
	}
	return strings.Join(parts, ", ")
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
