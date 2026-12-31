package wificli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

type editMode uint8

const (
	editNone editMode = iota
	editWLAN
	editRadio
)

func (s *console) configure(ctx context.Context, args []string) error {
	switch {
	case !s.configuring && slices.Equal(args, []string{"configure", "session"}):
		if !s.canEditWLAN() && !s.canEditRadio() {
			return wireless.Unsupported("configuration is not available on this access point")
		}
		s.configuring = true
		fmt.Fprintln(s.out, "Configuration is staged until commit. Enter ? for commands.")
		return nil
	case s.configuring && (slices.Equal(args, []string{"exit"}) || slices.Equal(args, []string{"quit"})):
		if s.editMode == editNone {
			s.configuring = false
		}
		s.leaveEditMode()
		return nil
	case slices.Equal(args, []string{"end"}) && s.configuring:
		s.configuring = false
		s.leaveEditMode()
		return nil
	case slices.Equal(args, []string{"abort"}) && (s.configuring || s.draft != nil):
		s.resetConfiguration()
		fmt.Fprintln(s.out, "Pending changes discarded.")
		return nil
	case slices.Equal(args, []string{"commit"}) || slices.Equal(args, []string{"commit", "--dry-run"}):
		return s.commit(ctx, len(args) == 1)
	case s.configuring && s.editMode == editWLAN:
		return s.editWLAN(args)
	case s.configuring && s.editMode == editRadio:
		return s.editRadio(args)
	case s.configuring && len(args) == 2 && args[0] == "wlan":
		return s.enterWLAN(ctx, args[1], false)
	case s.configuring && len(args) == 3 && args[0] == "no" && args[1] == "wlan":
		return s.enterWLAN(ctx, args[2], true)
	case s.configuring && len(args) == 2 && args[0] == "radio":
		return s.enterRadio(ctx, args[1])
	default:
		return invalid("unknown command in this mode; enter ? for commands")
	}
}

func (s *console) leaveEditMode() {
	s.editMode = editNone
	if s.draft == nil {
		s.wlanTarget, s.radioTarget = wlanEditor{}, radioSelection{}
	}
}

func (s *console) resetConfiguration() {
	s.draft, s.configuring = nil, false
	s.leaveEditMode()
}

func (s *console) setDraft(m wireless.Mutation) {
	if s.draft == nil {
		fmt.Fprintln(s.out, "Change staged. Use commit --dry-run to preview.")
	}
	s.draft = &m
}

func oneDraftError() error {
	return invalid("only one WLAN or radio change can be staged; commit or abort first")
}

func (s *console) commit(ctx context.Context, apply bool) error {
	if apply {
		if err := shellio.CheckApply(ctx); err != nil {
			return err
		}
	}
	if s.draft == nil {
		return invalid("no pending change")
	}
	if err := s.validateDraft(ctx); err != nil {
		return err
	}
	caps, err := s.backend.Capabilities(ctx)
	if err != nil {
		return err
	}
	change, err := runMutation(ctx, s.backend, caps, *s.draft, apply)
	if err != nil {
		var failure *wireless.Failure
		if apply && errors.As(err, &failure) && failure.Code == "apply_uncertain" {
			s.resetConfiguration()
			return &wireless.Failure{Code: failure.Code, Message: "apply outcome uncertain; reread current state before staging another change"}
		}
		return err
	}
	if apply {
		s.resetConfiguration()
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
		channel := number(radio.Channel)
		if radio.Channel != nil && *radio.Channel == 0 {
			channel = "auto"
		}
		_, err := fmt.Fprintf(out, "%s: %s %s; channel %s, width %s MHz, power %s dBm (- means unchanged)\n",
			label, mutation.Operation, display.Value(radio.ID), channel, number(radio.WidthMHz), number(radio.TxPowerDBm))
		return err
	case mutation.WLAN != nil:
		wlan := mutation.WLAN
		credential := "preserve"
		if len(wlan.Credentials) != 0 {
			credential = "set"
		} else if mutation.Operation == wireless.CreateWLAN {
			credential = "required"
		}
		security := string(wlan.Security)
		if security == "" {
			security = "incomplete"
		}
		_, err := fmt.Fprintf(out, "%s: %s %s; security %s, bands %s, VLAN %s; passphrase: %s\n",
			label, mutation.Operation, display.Value(wlan.SSID), security, bands(wlan.Bands), number(wlan.VLAN), credential)
		return err
	default:
		_, err := fmt.Fprintf(out, "%s: %s %s\n", label, mutation.Operation, display.Value(mutation.SSID))
		return err
	}
}
