package wificli

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/inventory"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func wlanIDTestCipher(t *testing.T, path string) *configCipher {
	t.Helper()
	c, err := newConfigCipher(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{87}, 64)))
	if err != nil {
		t.Fatal(err)
	}
	c.registryPath = path
	t.Cleanup(c.close)
	return c
}

func wlanIDTestPPSK() wireless.RunningWLANConfig {
	return wireless.RunningWLANConfig{
		SSID: "Synthetic Guest", Security: wireless.WPA2, VLAN: new(50),
		CredentialPolicyKnown: true, CredentialCount: new(2), PPSK: true,
		Credentials: []wireless.RunningCredential{
			{ID: "alpha", Passphrase: "synthetic canary one"},
			{ID: "beta", Passphrase: "synthetic canary two", VLAN: new(70)},
		},
	}
}

func TestWLANIDsMatchEffectiveConfigAcrossAPs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test-wlan-ids")
	first := wlanIDTestPPSK()
	first.ID, first.RadioID, first.Networks = "nativeA", "radio0", []string{"guest"}
	second := wlanIDTestPPSK()
	second.ID, second.RadioID, second.Networks = "nativeB", "radio1", []string{"visitors"}
	second.Credentials[0].ID, second.Credentials[0].VLAN = "north", new(50)
	second.Credentials[1].ID = "south"
	slices.Reverse(second.Credentials)
	third := wlanIDTestPPSK()
	third.ID, third.RadioID = "nativeC", "radio2"
	other := wlanIDTestPPSK()
	other.SSID = "Other"

	a, err := wlanIDTestCipher(t, path).wlanIDs([]wireless.RunningWLANConfig{first, other})
	if err != nil {
		t.Fatal(err)
	}
	b, err := wlanIDTestCipher(t, path).wlanIDs([]wireless.RunningWLANConfig{other, second})
	if err != nil {
		t.Fatal(err)
	}
	c, err := wlanIDTestCipher(t, path).wlanIDs([]wireless.RunningWLANConfig{third, third})
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != 2 || len(b) != 2 || len(c) != 2 || a[0] < 1 || a[0] > 512 || a[0] == a[1] ||
		a[0] != b[1] || a[1] != b[0] || a[0] != c[0] || c[0] != c[1] {
		t.Fatalf("allocated inconsistent WLAN IDs: %v, %v, %v", a, b, c)
	}
}

func TestWLANIDsDistinguishChangedEffectiveConfig(t *testing.T) {
	c := wlanIDTestCipher(t, "")
	base, err := c.wlanIDs([]wireless.RunningWLANConfig{wlanIDTestPPSK()})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(*wireless.RunningWLANConfig)
	}{
		{"SSID", func(w *wireless.RunningWLANConfig) { w.SSID = "New Guest" }},
		{"passphrase", func(w *wireless.RunningWLANConfig) { w.Credentials[1].Passphrase += " rotated" }},
		{"typed security", func(w *wireless.RunningWLANConfig) { w.Security = wireless.Transition }},
		{"native security", func(w *wireless.RunningWLANConfig) { w.Security, w.NativeSecurity = "", "psk-mixed" }},
		{"default VLAN", func(w *wireless.RunningWLANConfig) { w.VLAN = new(51) }},
		{"credential VLAN", func(w *wireless.RunningWLANConfig) { w.Credentials[1].VLAN = new(71) }},
		{"VLAN assignment", func(w *wireless.RunningWLANConfig) {
			w.Credentials[0].VLAN, w.Credentials[1].VLAN = w.Credentials[1].VLAN, w.Credentials[0].VLAN
		}},
		{"unknown default VLAN", func(w *wireless.RunningWLANConfig) { w.VLAN = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			changed := wlanIDTestPPSK()
			test.change(&changed)
			ids, err := c.wlanIDs([]wireless.RunningWLANConfig{changed})
			if err != nil || len(ids) != 1 || ids[0] == base[0] {
				t.Fatalf("changed configuration did not receive a fresh ID: %v, %v", ids, err)
			}
		})
	}
}

func TestWLANIDsRejectMissingCredentialsBeforeOpeningRegistry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test-wlan-ids")
	c := wlanIDTestCipher(t, path)
	valid, incomplete := wlanIDTestPPSK(), wlanIDTestPPSK()
	incomplete.Credentials = nil
	if ids, err := c.wlanIDs([]wireless.RunningWLANConfig{valid, incomplete}); err == nil || ids != nil {
		t.Fatal("missing credentials received a protected WLAN ID")
	}
	for _, name := range []string{path, path + ".lock"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Fatal("allocator touched registry before validating the request")
		}
	}
}

func TestWLANRegistryPathFollowsSelectedClientConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("LANCONTROL_CONFIG", "")
	path, err := inventory.WLANRegistryPath()
	if err != nil || path != filepath.Join(dir, "lancontrol", "config.yaml.wlan-ids.v1") {
		t.Fatalf("unexpected default WLAN registry path: %q, %v", path, err)
	}
	override := filepath.Join(dir, "custom.yaml")
	t.Setenv("LANCONTROL_CONFIG", override)
	path, err = inventory.WLANRegistryPath()
	if err != nil || path != override+".wlan-ids.v1" {
		t.Fatalf("unexpected overridden WLAN registry path: %q, %v", path, err)
	}
}
