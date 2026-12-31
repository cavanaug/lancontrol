package wificli

import (
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestDualBandNativeProfileBacksUpAsOneWLAN(t *testing.T) {
	config := exampleCredentialConfig()
	config.Radios = append(config.Radios, wireless.RunningRadioConfig{ID: "radio24", Band: wireless.Band2GHz})
	other := config.WLANs[0]
	other.RadioID = "radio24"
	config.WLANs = append(config.WLANs, other)
	text, err := renderRunningConfig(config, nil, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(text, "\nwlan ") != 1 || strings.Count(text, "set-key ascii 0") != 1 || !strings.Contains(text, "   radio policy dot11 24ghz\n   radio policy dot11 5ghz\n") {
		t.Fatal("expected one WLAN, one credential, and two explicit bands")
	}
	desired, err := parseWirelessBackup([]byte(text), nil)
	if err != nil {
		t.Fatal(err)
	}
	current := config
	current.WLANs = current.WLANs[:1] // Same native profile, different band policy.
	caps := wireless.Capabilities{WLANWrite: true, Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}}
	ops, err := backupWLANOperations(desired, current, caps)
	if err != nil || len(ops) != 1 || ops[0].Mutation.Operation != wireless.UpdateWLAN {
		t.Fatalf("expected one WLAN update, got %d steps: %v", len(ops), err)
	}
	w := ops[0].Mutation.WLAN
	if !slices.Equal(w.Bands, caps.Bands) || len(w.Credentials) != 1 || w.Credentials[0].Passphrase != config.WLANs[0].Credentials[0].Passphrase {
		t.Fatal("backup plan did not retain both bands and the shared credential")
	}
	ambiguous := config
	ambiguous.WLANs = slices.Clone(config.WLANs)
	ambiguous.WLANs[1].ID += "-independent"
	if ops, err := backupWLANOperations(desired, ambiguous, caps); err == nil || len(ops) != 0 {
		t.Fatal("restore planned a write to multiple independent destination profiles")
	}
	for _, bad := range []string{
		strings.Replace(text, "dot11 24ghz\n", "dot11 5ghz\n", 1),
		strings.Replace(text, "radio 24ghz\n!\n", "", 1),
	} {
		if _, err := parseWirelessBackup([]byte(bad), nil); err == nil {
			t.Fatal("backup accepted duplicate or unbound bands")
		}
	}
}

func TestBackupRejectsAmbiguousDualBandSSID(t *testing.T) {
	for name, change := range map[string]func(*wireless.RunningWLANConfig){
		"different native profile": func(w *wireless.RunningWLANConfig) { w.ID += "-other" },
		"different VLAN":           func(w *wireless.RunningWLANConfig) { w.VLAN = new(4093) },
	} {
		t.Run(name, func(t *testing.T) {
			config := exampleCredentialConfig()
			config.Radios = append(config.Radios, wireless.RunningRadioConfig{ID: "radio24", Band: wireless.Band2GHz})
			other := config.WLANs[0]
			other.RadioID = "radio24"
			change(&other)
			config.WLANs = append(config.WLANs, other)
			if text, err := renderRunningConfig(config, nil, false, true); err == nil || text != "" {
				t.Fatal("export merged incompatible BSS settings")
			}
		})
	}
}
