package openwrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

type scopedRunningFixture struct{ *privateRunningFixture }

func (f *scopedRunningFixture) Transfer(ctx context.Context, label, boot, script string, input io.Reader, output io.Writer) error {
	var wire bytes.Buffer
	if err := f.privateRunningFixture.Transfer(ctx, label, boot, script, input, &wire); err != nil {
		return err
	}
	if bytes.Contains(wire.Bytes(), []byte("synthetic-canary-shared")) || bytes.Contains(wire.Bytes(), []byte(`"shared_bss"`)) {
		f.t.Fatal("unrelated WLAN crossed the private SSH boundary")
	}
	_, err := io.Copy(output, &wire)
	return err
}

func TestScopedRunningConfigProjectsExactSSIDOnDevice(t *testing.T) {
	const ssid = `Quotes ' " $(exit 9) café`
	quoted, err := json.Marshal(ssid)
	if err != nil {
		t.Fatal(err)
	}
	otherSSID, err := json.Marshal(strings.ToUpper(ssid))
	if err != nil {
		t.Fatal(err)
	}
	selected := strings.Replace(nativeRunningPPSK, `"Private"`, string(quoted), 1)
	unsupported := strings.ReplaceAll(nativeRunningShared, "shared_bss", "unsupported_bss")
	unsupported = strings.Replace(unsupported, `"key":`, `"ppsk":true,"key":`, 1)
	other := strings.Replace(nativeRunningShared, `"Guest"`, string(otherSSID), 1)
	station := strings.Replace(nativeRunningStation, `"Uplink"`, string(quoted), 1)
	f := &scopedRunningFixture{&privateRunningFixture{wirelessFixtureRunner: newReadFixture(t),
		native: nativeRunningFixture(other, selected, unsupported, station)}}
	f.outputs[clientBootCommand] = mutationBootID
	d, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := any(d).(wireless.RunningWLANConfigSecretsReader)
	if !ok || !reader.SupportsRunningWLANConfigSecrets() {
		t.Fatal("missing scoped private running config reader")
	}
	config, err := reader.RunningWLANConfigWithSecrets(t.Context(), ssid)
	if err != nil || f.transfers != 1 || !f.sentKeys || len(config.WLANs) != 1 || len(config.Radios) != 1 {
		t.Fatalf("scoped read failed: %v", err)
	}
	wlan := config.WLANs[0]
	if wlan.SSID != ssid || wlan.Security != wireless.WPA2 || !wlan.PPSK || len(wlan.Credentials) != 2 ||
		wlan.Credentials[0].Passphrase != "synthetic-canary-worker" || wlan.Credentials[0].VLAN == nil || *wlan.Credentials[0].VLAN != 90 ||
		wlan.Credentials[1].Passphrase != "synthetic-canary-admin" || wlan.Credentials[1].VLAN == nil || *wlan.Credentials[1].VLAN != 50 {
		t.Fatal("scoped read lost the selected WLAN or its ordered credential VLANs")
	}
}

func TestScopedRunningConfigCoversMatchingBSSesOnEveryRadio(t *testing.T) {
	secondBSS := strings.Replace(nativeRunningPPSK, "private_bss", "another_bss", 1)
	first := nativeRunningFixture(nativeRunningPPSK)
	second := strings.ReplaceAll(nativeRunningFixture(secondBSS), `"radio1"`, `"radio0"`)
	second = strings.Replace(second, `"5g"`, `"2g"`, 1)
	fixture := func(second string) string {
		return strings.TrimSuffix(first, "}") + "," + strings.TrimPrefix(second, "{")
	}
	f := &scopedRunningFixture{&privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), native: fixture(second)}}
	f.outputs[clientBootCommand] = mutationBootID
	d, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	config, err := d.RunningWLANConfigWithSecrets(t.Context(), "Private")
	if err != nil || len(config.Radios) != 2 || len(config.WLANs) != 2 || config.WLANs[0].RadioID == config.WLANs[1].RadioID {
		t.Fatalf("scoped read did not cover both radios: %v", err)
	}
	for _, wlan := range config.WLANs {
		if len(wlan.Credentials) != 2 || !wlan.PPSK {
			t.Fatal("scoped read lost a matching BSS policy")
		}
	}
	for _, tc := range []struct{ name, native, ssid, code string }{
		{"case mismatch", fixture(second), "private", "not_found"},
		{"matching unsupported policy", fixture(strings.Replace(second, `"psk2"`, `"wpa2"`, 1)), "Private", "unsupported"},
		{"unrelated radio reload", fixture(strings.ReplaceAll(strings.ReplaceAll(second, `"Private"`, `"Other"`), `"pending":false`, `"pending":true`)), "Private", "conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.native = tc.native
			config, err := d.RunningWLANConfigWithSecrets(t.Context(), tc.ssid)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != tc.code || f.sentKeys || len(config.WLANs) != 0 || len(config.Radios) != 0 {
				t.Fatal("scoped rejection exposed keys or partial configuration")
			}
		})
	}
	before := f.transfers
	for _, ssid := range []string{"", strings.Repeat("X", 33)} {
		if _, err := d.RunningWLANConfigWithSecrets(t.Context(), ssid); err == nil || f.transfers != before {
			t.Fatal("invalid selector reached the private channel")
		}
	}
	d.verifiedOnly = true
	if _, err := d.RunningWLANConfigWithSecrets(t.Context(), "Private"); err == nil || d.SupportsRunningWLANConfigSecrets() || f.transfers != before {
		t.Fatal("scoped read bypassed the draft profile gate")
	}
}
