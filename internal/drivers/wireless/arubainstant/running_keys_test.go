package arubainstant

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	keyFixture    = "Synthetic-Shared-PSK"
	keyFilter     = ` | include ^([[:blank:]]*$|wlan[[:blank:]]+ssid-profile[[:blank:]]|[[:blank:]]+(essid|opmode|rf-band|vlan|type|wpa-passphrase)[[:blank:]]|[[:blank:]]+(enable|disable)[[:blank:]]*$)`
	keyView       = "show running-config no-encrypt" + keyFilter
	maskedView    = "show running-config" + keyFilter
	keyProjection = `wlan ssid-profile secure
 enable
 type employee
 essid Test Lab
 wpa-passphrase ` + keyFixture + `
 opmode wpa2-psk-aes
 vlan 3997
 rf-band all

 vlan example-wired-policy`
)

var keyMaskFixture = strings.Repeat("0f", 64)

func keyStock(t *testing.T) (*AP, *fixture) {
	t.Helper()
	ap, f := runningStock(t)
	f.networks = strings.Replace(f.networks, "Default VLAN", "VLAN 3997", 1)
	f.extra[runningProfileRead] = strings.Replace(runningDetails, "VLAN                   :", "VLAN                   :3997", 1)
	f.extra[instantRunningWLANConfig] += "\n vlan 3997"
	f.extra[maskedView] = strings.Replace(keyProjection, keyFixture, keyMaskFixture, 1)
	f.extra[keyView] = keyProjection
	f.extra[instantPending] = ""
	return ap, f
}

func TestArubaPrivateRunningProjectionReadsOneSharedKey(t *testing.T) {
	ap, f := keyStock(t)
	got, err := ap.readBackupRunningWLANs(t.Context())
	if err != nil || len(got.WLANs) != 2 {
		t.Fatal("private snapshot did not project the existing dual-band WLAN", err)
	}
	for _, wlan := range got.WLANs {
		if wlan.ID != "secure" || wlan.Security != wireless.WPA2 || wlan.VLAN == nil || *wlan.VLAN != 3997 ||
			!wlan.CredentialPolicyKnown || wlan.CredentialCount == nil || *wlan.CredentialCount != 1 || len(wlan.Credentials) != 1 || wlan.Credentials[0].Passphrase != keyFixture {
			t.Fatal("private snapshot did not join the exact VLAN and credential to the native profile")
		}
	}
	body, err := json.Marshal(got)
	if err != nil || strings.Contains(string(body), keyFixture) {
		t.Fatal("structured output exposed the passphrase")
	}
	if slices.Index(f.commands, maskedView) < 0 || slices.Index(f.commands, keyView) <= slices.Index(f.commands, maskedView) {
		t.Fatal("private view bypassed the masked filter preflight")
	}
}

func TestArubaPrivateRunningProjectionRejectsIncompleteOrMismatchedInput(t *testing.T) {
	for _, tc := range []struct {
		name, edit string
		replace    string
	}{
		{"missing key", " wpa-passphrase " + keyFixture + "\n", ""},
		{"duplicate key", " wpa-passphrase " + keyFixture, " wpa-passphrase " + keyFixture + "\n wpa-passphrase " + keyFixture},
		{"duplicate profile", " vlan example-wired-policy", keyProjection},
		{"opmode drift", "wpa2-psk-aes", "wpa3-sae"},
		{"band drift", "rf-band all", "rf-band 5.0"},
		{"VLAN drift", "vlan 3997", "vlan 3996"},
		{"secret outside WLAN", " vlan example-wired-policy", " wpa-passphrase " + keyFixture},
		{"filter not applied", " essid Test Lab", " auth-server secret-canary\n essid Test Lab"},
		{"wrong profile", "ssid-profile secure", "ssid-profile unknown"},
		{"missing stanza boundary", "\n\n vlan example-wired-policy", "\n vlan example-wired-policy"},
		{"disabled profile", " enable\n", " disable\n"},
		{"masked fallback", keyFixture, keyMaskFixture},
		{"same hex value in both views", keyFixture, strings.Repeat("0f", 24)},
		{"CLI metacharacters in key", keyFixture, "synthetic|ambiguous"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, f := keyStock(t)
			if tc.name == "same hex value in both views" {
				f.extra[maskedView] = strings.Replace(f.extra[maskedView], keyMaskFixture, tc.replace, 1)
			}
			f.extra[keyView] = strings.Replace(keyProjection, tc.edit, tc.replace, 1)
			got, err := ap.readBackupRunningWLANs(t.Context())
			if err == nil || len(got.WLANs) != 0 || strings.Contains(err.Error(), keyFixture) || strings.Contains(err.Error(), "secret-canary") {
				t.Fatal("invalid native projection did not fail closed")
			}
		})
	}
}

func TestArubaPrivateRunningProjectionDoesNotRequestSecretsWithoutPreflight(t *testing.T) {
	for _, name := range []string{"pending", "unqualified VLAN", "default with a numeric native stanza", "masked profile mismatch", "malformed masked projection", "mask contains plaintext"} {
		t.Run(name, func(t *testing.T) {
			ap, f := keyStock(t)
			switch name {
			case "pending":
				f.extra[instantPending] = "unrelated pending edit"
			case "unqualified VLAN":
				f.networks = strings.Replace(exampleNetworks, "Default VLAN", "NAT", 1)
				f.extra[runningProfileRead] = runningDetails
			case "default with a numeric native stanza":
				f.networks = exampleNetworks
				f.extra[runningProfileRead] = runningDetails
			case "masked profile mismatch":
				f.extra[maskedView] = strings.Replace(f.extra[maskedView], "essid Test Lab", "essid Other Lab", 1)
			case "malformed masked projection":
				f.extra[maskedView] = "unfiltered synthetic-canary"
			case "mask contains plaintext":
				f.extra[maskedView] = keyProjection
			}
			got, err := ap.readBackupRunningWLANs(t.Context())
			if err == nil || len(got.WLANs) != 0 || slices.Contains(f.commands, keyView) {
				t.Fatal("failed preflight reached the privileged plaintext command")
			}
		})
	}
}

func TestArubaPrivateRunningProjectionDistinguishesDefaultVLAN(t *testing.T) {
	ap, f := keyStock(t)
	f.networks = exampleNetworks
	f.extra[runningProfileRead] = runningDetails
	for _, cmd := range []string{keyView, maskedView} {
		f.extra[cmd] = strings.Replace(f.extra[cmd], "\n vlan 3997", "", 1)
	}
	f.extra[maskedView] = strings.Replace(f.extra[maskedView], keyMaskFixture, strings.Repeat("0f", 24), 1)
	got, err := ap.readBackupRunningWLANs(t.Context())
	if err != nil || len(got.WLANs) != 2 {
		t.Fatal("private read did not recognize the exact native default attachment", err)
	}
	for _, wlan := range got.WLANs {
		if wlan.VLAN != nil || !wlan.DefaultVLAN || len(wlan.Credentials) != 1 || wlan.Credentials[0].Passphrase != keyFixture {
			t.Fatal("native default was guessed as a numeric VLAN or lost its key")
		}
	}
}

type keyReadDriftFixture struct {
	*fixture
	onRead func(*fixture)
}

func (f keyReadDriftFixture) Command(ctx context.Context, description, cmd string) (string, error) {
	out, err := f.fixture.Command(ctx, description, cmd)
	if cmd == keyView {
		f.onRead(f.fixture)
	}
	return out, err
}

func TestArubaPrivateRunningProjectionRejectsDriftAfterKeyRead(t *testing.T) {
	for name, drift := range map[string]func(*fixture){
		"configured VLAN changed": func(f *fixture) {
			f.networks = strings.Replace(f.networks, "VLAN 3997", "VLAN 3996", 1)
			f.extra[runningProfileRead] = strings.Replace(f.extra[runningProfileRead], ":3997", ":3996", 1)
		},
		"pending edit appeared": func(f *fixture) { f.extra[instantPending] = "pending synthetic edit" },
		"mode changed":          func(f *fixture) { f.mode = "Cluster" },
	} {
		t.Run(name, func(t *testing.T) {
			ap, f := keyStock(t)
			ap.ssh = keyReadDriftFixture{f, drift}
			got, err := ap.readBackupRunningWLANs(t.Context())
			if err == nil || len(got.WLANs) != 0 || len(got.Radios) != 0 || strings.Contains(err.Error(), keyFixture) || !slices.Contains(f.commands, keyView) {
				t.Fatal("read drift was not rejected without a partial result")
			}
		})
	}
}
