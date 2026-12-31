package arubainstant

import (
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const runningRFAudit = `show amp-audit | include ^[[:space:]]*(per-ap-settings|(a|g)-channel|wifi[01]-mode|swarm-mode)[[:space:]]`

const runningRFDefaults = `per-ap-settings 02:00:00:00:00:01
    swarm-mode standalone
    wifi0-mode access
    wifi1-mode access
    g-channel 0 0
    a-channel 0 0`

func TestRunningConfigDistinguishesARMAutoFromObservedChannel(t *testing.T) {
	ap, f := runningStock(t)
	f.extra[runningRFAudit] = runningRFDefaults
	f.networks = strings.Join(strings.Split(exampleNetworks, "\n")[:4], "\n") // No WLANs configured.
	f.extra[instantRunningWLANConfig] = "version " + instantConfigVersion
	got, err := ap.RunningConfig(t.Context())
	if err != nil || !slices.Equal(got.Radios, []wireless.RunningRadioConfig{
		{ID: "radio1", Band: wireless.Band2GHz, Channel: "auto"},
		{ID: "radio0", Band: wireless.Band5GHz, Channel: "auto"},
	}) || len(got.WLANs) != 0 || slices.Contains(f.commands, showBSS) {
		t.Fatalf("expected configured ARM policy, not current channel or power: %+v, %v", got, err)
	}

	// An unqualified override is not automatic and does not hide the other radio.
	f.extra[runningRFAudit] = strings.Replace(runningRFDefaults, "a-channel 0 0", "a-channel 36E 15", 1)
	got, err = ap.RunningConfig(t.Context())
	if err != nil || len(got.Radios) != 1 || got.Radios[0] != (wireless.RunningRadioConfig{ID: "radio1", Band: wireless.Band2GHz, Channel: "auto"}) {
		t.Fatalf("incorrect display with a fixed override: %+v, %v", got, err)
	}
}

func TestRadioInventoryKeepsConfiguredAutoSeparateFromOperatingChannel(t *testing.T) {
	ap, f := runningStock(t)
	f.extra[runningRFAudit] = strings.Replace(runningRFDefaults, "a-channel 0 0", "a-channel 36E 15", 1)
	radios, err := ap.Radios(t.Context())
	if err != nil || len(radios) != 2 {
		t.Fatalf("expected both operational radios: %+v, %v", radios, err)
	}
	for _, radio := range radios {
		wantPolicy, wantChannel := "auto", 1
		if radio.Band == wireless.Band5GHz {
			wantPolicy, wantChannel = "", 36
		}
		if radio.Channel == nil || *radio.Channel != wantChannel || radio.Config.Channel != wantPolicy || radio.Config.Width != "" || radio.Config.TxPowerDBm != nil {
			t.Fatalf("configured and operational RF were not kept separate: %+v", radio)
		}
	}
}

func TestRunningConfigDoesNotInferARMFromAmbiguousAudit(t *testing.T) {
	for _, audit := range []string{
		strings.Replace(runningRFDefaults, "standalone", "cluster", 1),
		strings.Replace(runningRFDefaults, "a-channel 0 0", "a-channel 0 9", 1),
		strings.Replace(runningRFDefaults, "a-channel 0 0", "", 1),
		strings.Replace(runningRFDefaults, "02:00:00:00:00:01", "02:00:00:00:00:02", 1),
		runningRFDefaults + "\nper-ap-settings 02:00:00:00:00:02",
		runningRFDefaults + "\na-channel 0 0",
		runningRFDefaults + "\nunexpected synthetic-canary",
	} {
		ap, f := runningStock(t)
		f.extra[runningRFAudit] = audit
		got, err := ap.RunningConfig(t.Context())
		if err != nil || len(got.WLANs) != 2 || len(got.Radios) != 2 || slices.ContainsFunc(got.Radios, func(r wireless.RunningRadioConfig) bool { return r.Channel != "" }) {
			t.Fatalf("bad RF evidence affected WLAN display or asserted a channel: %+v, %v", got, err)
		}
	}
}
