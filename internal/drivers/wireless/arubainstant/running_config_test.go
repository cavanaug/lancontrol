package arubainstant

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const runningFilterProbe = `show network | include ^(Networks|Profile)[[:space:]]*`
const runningProfileRead = `show network secure | include ^(Name|ESSID|Band|Mode|Status|VLAN|MPSK|MPSK-local)[[:space:]]*:`

const runningDetails = `Name                   :secure
ESSID                  :Test Lab
Status                 :Enabled
Mode                   :wpa2-psk-aes
Band                   :all
VLAN                   :
MPSK                   :Disabled
MPSK-local             :Disabled`

func runningStock(t *testing.T) (*AP, *fixture) {
	t.Helper()
	f := stock("Standalone")
	f.extra = map[string]string{
		runningFilterProbe:       "Networks\n" + strings.Split(exampleNetworks, "\n")[2],
		runningProfileRead:       runningDetails,
		instantRunningWLANConfig: "version " + instantConfigVersion + "\nwlan ssid-profile secure\n essid Test Lab\n opmode wpa2-psk-aes\n rf-band all",
	}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ap.Close)
	f.commands = nil
	return ap, f
}

func TestRunningConfigSanitizedConfiguredWLAN(t *testing.T) {
	ap, f := runningStock(t)
	reader, ok := any(ap).(wireless.RunningConfigReader)
	if !ok || !reader.SupportsRunningConfig() {
		t.Fatal("standalone profile lacks the sanitized reader")
	}
	f.bss = "" // No operational BSS read must be needed for running configuration.
	config, err := reader.RunningConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.commands, []string{showMode, showAPs, showNetwork, instantRunningWLANConfig, runningRFAudit}) {
		t.Fatalf("unexpected native commands: %q", f.commands)
	}
	wantRadios := []wireless.RunningRadioConfig{{ID: "radio1", Band: wireless.Band2GHz}, {ID: "radio0", Band: wireless.Band5GHz}}
	if !slices.Equal(config.Radios, wantRadios) || len(config.WLANs) != 2 {
		t.Fatalf("unexpected configured topology: %+v", config)
	}
	for i, wlan := range config.WLANs {
		if wlan.ID != "secure" || wlan.SSID != "Test Lab" || wlan.RadioID != wantRadios[i].ID || wlan.Security != wireless.WPA2 ||
			wlan.VLAN != nil || len(wlan.Networks) != 0 || len(wlan.Credentials) != 0 || wlan.CredentialCount != nil ||
			len(wlan.CredentialVLANs) != 0 || wlan.CredentialPolicyKnown || wlan.PPSK {
			t.Fatalf("unexpected WLAN projection: %+v", wlan)
		}
	}
}

func TestRunningConfigRefusesProfileDetailsWithoutFiltering(t *testing.T) {
	ap, f := runningStock(t)
	f.extra[runningFilterProbe] = exampleNetworks // Simulate a filter that returns the unfiltered *safe* table.
	config, err := ap.readRunningConfig(t.Context())
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "operation_failed" || len(config.WLANs) != 0 || slices.Contains(f.commands, runningProfileRead) {
		t.Fatalf("filter failure did not stop detail query: %+v, %v, %q", config, err, f.commands)
	}
}

func TestRunningConfigReflectsConfiguredBandAndExplicitVLAN(t *testing.T) {
	ap, f := runningStock(t)
	reader := any(ap).(wireless.RunningConfigReader)
	f.networks = strings.NewReplacer("2.4ghz,5ghz", "5ghz", "Default VLAN", "VLAN 3997", "Enabled", "Disabled", "Yes", "No").Replace(exampleNetworks)
	f.extra[runningProfileRead] = strings.NewReplacer(
		"Band                   :all", "Band                   :5.0",
		"VLAN                   :", "VLAN                   :3997",
		"Status                 :Enabled", "Status                 :Disabled",
	).Replace(runningDetails)
	f.extra[instantRunningWLANConfig] = strings.Replace(f.extra[instantRunningWLANConfig], "rf-band all", "rf-band 5.0\n vlan 3997", 1)
	config, err := reader.RunningConfig(t.Context())
	if err != nil || len(config.WLANs) != 1 || len(config.Radios) != 1 {
		t.Fatalf("disabled WLAN's configured values were not projected: %+v, %v", config, err)
	}
	wlan := config.WLANs[0]
	if wlan.RadioID != "radio0" || wlan.VLAN == nil || *wlan.VLAN != 3997 || config.Radios[0].Disabled {
		t.Fatalf("incorrect band or VLAN binding, or fabricated radio state: %+v", config)
	}
}

func TestRunningConfigRejectsInconsistentOrUnsafeNativeInput(t *testing.T) {
	for _, tc := range []struct{ name, network, details, lastCommand string }{
		{"unexpected credential-shaped reply", exampleNetworks, runningDetails + "\nPassphrase : synthetic-canary", runningProfileRead},
		{"wrong profile", exampleNetworks, strings.Replace(runningDetails, ":secure", ":other", 1), runningProfileRead},
		{"duplicate band", strings.Replace(exampleNetworks, "2.4ghz,5ghz", "5ghz,5ghz", 1), runningDetails, runningProfileRead},
		{"VLAN disagreement", strings.Replace(exampleNetworks, "Default VLAN", "VLAN 3997", 1), strings.Replace(runningDetails, "VLAN                   :", "VLAN                   :3998", 1), runningProfileRead},
		{"unsafe profile token", strings.Replace(exampleNetworks, "secure", "x|include", 1), runningDetails, runningFilterProbe},
		{"partial reply", exampleNetworks, strings.Replace(runningDetails, "\nMPSK-local             :Disabled", "", 1), runningProfileRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, f := runningStock(t)
			f.networks, f.extra[runningProfileRead] = tc.network, tc.details
			got, err := ap.readRunningConfig(t.Context())
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != "operation_failed" || strings.Contains(err.Error(), "synthetic-canary") || len(got.WLANs) != 0 || len(f.commands) == 0 || f.commands[len(f.commands)-1] != tc.lastCommand {
				t.Fatalf("unexpected response to rejected input: %+v, %v, %q", got, err, f.commands)
			}
		})
	}
}

func TestRunningConfigLeavesUnqualifiedSecurityAndVLANUnmapped(t *testing.T) {
	ap, f := runningStock(t)
	f.networks = strings.Replace(exampleNetworks, "Default VLAN", "NAT", 1)
	f.networks = strings.Replace(f.networks, "WPA2-AES", "WPA3-SAE", 1)
	f.extra[instantRunningWLANConfig] = strings.Replace(f.extra[instantRunningWLANConfig], "wpa2-psk-aes", "wpa3-sae", 1)
	got, err := any(ap).(wireless.RunningConfigReader).RunningConfig(t.Context())
	if err != nil || len(got.WLANs) != 2 || got.WLANs[0].Security != "" || got.WLANs[0].VLAN != nil || got.WLANs[0].CredentialPolicyKnown {
		t.Fatalf("NAT or local MPSK was incorrectly mapped: %+v, %v", got, err)
	}
}

func TestInstantRunningConfigDoesNotSubstituteWLANStatusForNativeStanza(t *testing.T) {
	for _, edit := range []struct{ old, replacement string }{
		{"essid Test Lab", "essid Different Lab"},
		{"rf-band all", "rf-band 5.0"},
		{"opmode wpa2-psk-aes", "opmode opensystem"},
		{"rf-band all", "rf-band all\n vlan 50"},
		{"rf-band all", "rf-band all\n wpa-passphrase synthetic-unfiltered-canary"},
	} {
		ap, f := runningStock(t)
		f.extra[instantRunningWLANConfig] = strings.Replace(f.extra[instantRunningWLANConfig], edit.old, edit.replacement, 1)
		got, err := ap.RunningConfig(t.Context())
		if err == nil || len(got.WLANs) != 0 || strings.Contains(err.Error(), "synthetic-unfiltered-canary") {
			t.Fatal("inconsistent native WLAN statement returned partial configuration")
		}
	}
}

func TestRunningConfigStopsOnModeDrift(t *testing.T) {
	ap, f := runningStock(t)
	f.mode = "Cluster"
	got, err := any(ap).(wireless.RunningConfigReader).RunningConfig(t.Context())
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "unsupported" || len(got.WLANs) != 0 || !slices.Equal(f.commands, []string{showMode}) {
		t.Fatalf("mode drift was not rejected before WLAN reads: %+v, %v, %q", got, err, f.commands)
	}
}

func TestAP515RunningConfigCopyRejectsUnqualifiedState(t *testing.T) {
	for _, verified := range []bool{false, true} {
		t.Run(map[bool]string{false: "draft_session", true: "verified_only"}[verified], func(t *testing.T) {
			testAP515RunningConfigCopyRefuses(t, verified)
		})
	}
}

func testAP515RunningConfigCopyRefuses(t *testing.T, verified bool) {
	t.Helper()
	ap, f := runningStock(t)
	ap.verifiedOnly = verified
	f.extra[instantRunningWired] = "version " + instantConfigVersion + "\nname fixture-ap\nsyslog-server 192.0.2.17\nntp-server time.example.test"
	t.Setenv("LANCONTROL_CONFIG", filepath.Join(t.TempDir(), "absent.yaml"))
	wired := switchcli.NewLanConsole(ap.WiredConnection(), "fixture", nil, io.Discard, nil)
	defer wired.Close()
	wifi, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{VerifiedOnly: verified}, nil, io.Discard, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	const backup = "! lanctl backup v1\n! lanctl section wireless\n! synthetic fixture\n! lanctl end-section\n! lanctl end\n"
	path := filepath.Join(t.TempDir(), "running.cfg")
	if err := os.WriteFile(path, []byte(backup), 0600); err != nil {
		t.Fatal(err)
	}
	domains := []lanconfig.Domain{wired.RunningConfigDomain(), wifi.RunningConfigDomain("")}
	var before, after, report, warnings bytes.Buffer
	f.commands = nil
	if err := lanconfig.Show(t.Context(), &before, domains); err != nil ||
		!strings.Contains(before.String(), "! lanctl section wireless\n") || !strings.Contains(before.String(), "hostname fixture-ap\n") ||
		strings.Contains(before.String(), "\nlogging host ") || !strings.Contains(before.String(), "see show logging") || !strings.Contains(before.String(), "ntp server time.example.test") {
		t.Fatalf("expected both system-name and WLAN configuration: %v", err)
	}
	if !slices.Equal(f.commands, []string{showMode, showAPs, instantRunningWired, showNetwork, instantRunningWLANConfig, runningRFAudit}) {
		t.Fatalf("running-config queried telemetry or repeated native reads: %d commands", len(f.commands))
	}
	if domains[0].Export != nil || domains[0].Preview != nil {
		t.Fatal("read-only wired configuration was included in the backup contract")
	}
	domains = domains[1:]
	f.commands = nil
	f.extra[instantPending] = "unrelated pending edit"
	if err := lanconfig.Export(t.Context(), &report, &warnings, path, domains); err == nil || slices.Contains(f.commands, keyView) {
		t.Fatal("pending native edits did not block backup before the private read")
	}
	f.commands = nil
	for _, apply := range []bool{false, true} {
		if err := lanconfig.Restore(t.Context(), &report, path, domains, apply); err == nil {
			t.Fatalf("accepted malformed backup (apply=%t)", apply)
		}
	}
	if len(f.commands) != 0 || report.Len() != 0 || warnings.Len() != 0 {
		t.Fatal("unsupported copy sent native commands or printed a success report")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != backup {
		t.Fatal("unsupported copy changed the existing backup")
	}
	if err := lanconfig.Show(t.Context(), &after, []lanconfig.Domain{wired.RunningConfigDomain(), domains[0]}); err != nil || !bytes.Equal(before.Bytes(), after.Bytes()) {
		t.Fatalf("unsupported copy changed running config: %v", err)
	}
}
