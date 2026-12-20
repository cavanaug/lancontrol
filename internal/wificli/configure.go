package wificli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/display"
	"github.com/cavanaug/switchctl/internal/wireless"
)

func (s *console) configure(ctx context.Context, args []string) error {
	switch {
	case slices.Equal(args, []string{"configure"}) || slices.Equal(args, []string{"configure", "session"}):
		if !s.caps.WLANWrite && !s.caps.RadioWrite {
			return wireless.Unsupported("configuration is not available on this access point")
		}
		s.configuring = true
		fmt.Fprintln(s.out, "Configuration is staged until commit. Enter ? for commands.")
		return nil
	case slices.Equal(args, []string{"end"}) && s.configuring:
		s.configuring = false
		return nil
	case slices.Equal(args, []string{"abort"}) && (s.configuring || s.draft != nil):
		s.draft, s.configuring = nil, false
		fmt.Fprintln(s.out, "Pending changes discarded.")
		return nil
	case slices.Equal(args, []string{"commit"}) || slices.Equal(args, []string{"commit", "--dry-run"}):
		return s.commit(ctx, len(args) == 1)
	case s.configuring && (args[0] == "wlan" || args[0] == "radio"):
		return s.stage(args)
	default:
		return invalid("unknown command in this mode; enter ? for commands")
	}
}

func (s *console) stage(args []string) error {
	if s.draft != nil {
		return invalid("only one WLAN or radio change can be staged; commit or abort first")
	}
	var mutation wireless.Mutation
	var err error
	switch args[0] {
	case "wlan":
		if !s.caps.WLANWrite {
			return wireless.Unsupported("WLAN configuration is not available on this access point")
		}
		mutation, err = s.wlanChange(args[1:])
	case "radio":
		if !s.caps.RadioWrite {
			return wireless.Unsupported("radio configuration is not available on this access point")
		}
		mutation, err = radioChange(args[1:])
	}
	if err != nil {
		return err
	}
	if err := mutation.Validate(); err != nil {
		return err
	}
	if err := mutation.CheckCapabilities(s.caps); err != nil {
		return err
	}
	s.draft = &mutation
	fmt.Fprintln(s.out, "Change staged. Use commit --dry-run to preview.")
	return nil
}

func (s *console) commit(ctx context.Context, apply bool) error {
	if s.draft == nil {
		return invalid("no pending change")
	}
	caps, err := s.backend.Capabilities(ctx)
	if err != nil {
		return err
	}
	change, err := runMutation(ctx, s.backend, caps, *s.draft, apply)
	if err != nil {
		var failure *wireless.Failure
		if apply && errors.As(err, &failure) && failure.Code == "apply_uncertain" {
			s.draft, s.configuring = nil, false
			return &wireless.Failure{Code: failure.Code, Message: "apply outcome uncertain; reread current state before staging another change"}
		}
		return err
	}
	if apply {
		s.draft, s.configuring = nil, false
	} else {
		description := *s.draft
		if change.Proposed != nil {
			description.Radio = change.Proposed
		}
		if err := describeChange(s.out, "Preview", description); err != nil {
			return err
		}
	}
	switch {
	case !change.Changed:
		fmt.Fprintln(s.out, "No changes needed.")
	case change.Verification == "dfs_cac_pending":
		fmt.Fprintln(s.out, "Settings saved; the radio is checking for radar before it can operate.")
	case apply:
		fmt.Fprintln(s.out, "Change committed.")
	default:
		fmt.Fprintln(s.out, "Preview only. Planned steps:")
	}
	for _, step := range change.Steps {
		fmt.Fprintln(s.out, " -", step)
	}
	if !apply && change.DFSCACRequired {
		fmt.Fprintln(s.out, "The requested channel requires a DFS radar check before operation.")
	}
	if !apply && change.OperatingBefore != nil {
		fmt.Fprintf(s.out, "Operating before change: channel %d, %d MHz wide.\n", change.OperatingBefore.Channel, change.OperatingBefore.WidthMHz)
	}
	if change.AssociatedStations != nil && *change.AssociatedStations > 0 {
		fmt.Fprintf(s.out, "Associated stations before change: %d. Clients may briefly disconnect and reassociate.\n", *change.AssociatedStations)
	}
	return nil
}

func describeChange(out io.Writer, label string, mutation wireless.Mutation) error {
	switch {
	case mutation.Radio != nil:
		radio := mutation.Radio
		_, err := fmt.Fprintf(out, "%s: %s %s; channel %s, width %s MHz, power %s dBm (- means unchanged)\n",
			label, mutation.Operation, display.Value(radio.ID), number(radio.Channel), number(radio.WidthMHz), number(radio.TxPowerDBm))
		return err
	case mutation.WLAN != nil:
		wlan := mutation.WLAN
		credential := "preserve"
		if len(wlan.Credentials) != 0 {
			credential = "set"
		}
		_, err := fmt.Fprintf(out, "%s: %s %s; security %s, bands %s, VLAN %s; passphrase: %s\n",
			label, mutation.Operation, display.Value(wlan.SSID), wlan.Security, bands(wlan.Bands), number(wlan.VLAN), credential)
		return err
	default:
		_, err := fmt.Fprintf(out, "%s: %s %s\n", label, mutation.Operation, display.Value(mutation.SSID))
		return err
	}
}

func (s *console) wlanChange(args []string) (wireless.Mutation, error) {
	m := wireless.Mutation{Version: 1}
	if len(args) == 2 && args[0] == "delete" {
		m.Operation, m.SSID = wireless.DeleteWLAN, args[1]
		return m, nil
	}
	if len(args) < 5 || len(args) > 6 || (args[0] != "create" && args[0] != "update") ||
		len(args) == 6 && (args[0] != "update" || args[5] != "replace-key") {
		return m, invalid("usage: wlan create|update SSID SECURITY BANDS VLAN [replace-key], or wlan delete SSID")
	}
	vlan, err := strconv.Atoi(args[4])
	if err != nil || vlan < 1 || vlan > 4094 {
		return m, invalid("VLAN ID must be between 1 and 4094")
	}
	wlan := &wireless.WLAN{SSID: args[1], Security: wireless.Security(args[2]), VLAN: &vlan}
	for _, band := range strings.Split(args[3], ",") {
		wlan.Bands = append(wlan.Bands, wireless.Band(band))
	}
	// Validate the nonsecret fields before prompting. An update without
	// credentials uses the same desired WLAN shape as a create.
	m.Operation, m.SSID, m.WLAN = wireless.UpdateWLAN, wlan.SSID, wlan
	if err := m.Validate(); err != nil {
		return m, err
	}
	if err := m.CheckCapabilities(s.caps); err != nil {
		return m, err
	}
	if args[0] == "create" || len(args) == 6 {
		if s.readKey == nil {
			return m, invalid("a passphrase requires an interactive terminal; use the JSON API for automation")
		}
		passphrase, err := s.readKey()
		if err != nil {
			return m, invalid("passphrase input canceled")
		}
		wlan.Credentials = []wireless.Credential{{Passphrase: passphrase}}
	}
	if args[0] == "create" {
		m.Operation, m.SSID = wireless.CreateWLAN, ""
	}
	return m, nil
}

func radioChange(args []string) (wireless.Mutation, error) {
	m := wireless.Mutation{Version: 1, Operation: wireless.UpdateRadio}
	if len(args) < 3 || len(args)%2 == 0 {
		return m, invalid("usage: radio ID [channel NUMBER] [width MHZ] [tx-power DBM]")
	}
	radio := &wireless.RadioUpdate{ID: args[0]}
	for i := 1; i < len(args); i += 2 {
		value, err := strconv.Atoi(args[i+1])
		if err != nil {
			return m, invalid("radio settings require integer values")
		}
		var field **int
		switch args[i] {
		case "channel":
			field = &radio.Channel
		case "width":
			field = &radio.WidthMHz
		case "tx-power":
			field = &radio.TxPowerDBm
		default:
			return m, invalid("expected channel, width, or tx-power")
		}
		if *field != nil {
			return m, invalid("each radio setting can be supplied only once")
		}
		*field = &value
	}
	m.Radio = radio
	return m, nil
}
