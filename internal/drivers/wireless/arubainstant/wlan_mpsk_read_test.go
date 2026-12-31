package arubainstant

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wificli"
)

func TestInstantVisualShowsExplicitWLANVLANOnlyWhenViewsAgree(t *testing.T) {
	for _, tc := range []struct {
		name, native, want string
	}{
		{"matching VLAN", "50", "VLAN 50"},
		{"disagreeing VLAN", "40", "VLAN ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := stock("Standalone")
			f.networks = strings.Replace(f.networks, "Default VLAN", "VLAN 50", 1)
			f.extra = map[string]string{instantMPSKInventory: "wlan ssid-profile secure\n essid Test Lab\n opmode wpa2-psk-aes\n vlan " + tc.native}
			ap, err := qualify(t.Context(), f, true)
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			console, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{VerifiedOnly: true}, nil, &out, io.Discard, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(console.Close)
			if err := console.Execute(t.Context(), []string{"show", "visual"}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) || strings.Contains(out.String(), "PPSK") {
				t.Fatalf("expected %q and shared WPA2 security in panel:\n%s", tc.want, &out)
			}
		})
	}
}

func TestInstantVisualShowsLocalMPSKBindingsWithoutReadingKeys(t *testing.T) {
	const projection = `show running-config | include ^(wlan[[:blank:]]|[[:blank:]]+(essid|opmode|mpsk-local|mpsk-local-passphrase|vlan)[[:blank:]])`
	const response = `wlan access-rule private-lan
 vlan 1
wlan access-rule private-iot
 vlan 40
wlan access-rule private-guest
 vlan 50
wlan access-rule private-work
 vlan 70
wlan ssid-profile secure
 essid Test Lab
 opmode mpsk-local
 mpsk-local private
wlan mpsk-local private
 mpsk-local-passphrase k1 0123456789abcdef0123456789abcdef0123456789abcdef private-lan
 mpsk-local-passphrase k2 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef private-iot
 mpsk-local-passphrase k3 0123456789abcdef0123456789abcdef0123456789abcdef private-guest
 mpsk-local-passphrase k4 0123456789abcdef0123456789abcdef0123456789abcdef private-work
wlan mpsk-local discarded-empty-profile`
	for _, tc := range []struct {
		name, config string
		known        bool
	}{
		{"verified match", response, true},
		{"role missing", strings.Replace(response, " vlan 50\n", "", 1), false},
		{"wrong ESSID", strings.Replace(response, "essid Test Lab", "essid Other Lab", 1), false},
		{"duplicate key label", strings.Replace(response, "passphrase k4", "passphrase k3", 1), false},
		{"unexpected key shape", strings.Replace(response, "0123456789abcdef0123456789abcdef0123456789abcdef", "unexpected-canary", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := stock("Standalone")
			f.extra = map[string]string{projection: tc.config}
			ap, err := qualify(t.Context(), f, true)
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			console, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{VerifiedOnly: true}, nil, &out, io.Discard, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(console.Close)
			if err := console.Execute(t.Context(), []string{"show", "visual"}); err != nil {
				t.Fatal(err)
			}
			text := out.String()
			if !strings.Contains(text, "Test Lab") || strings.Contains(text, "0123456789abcdef") || strings.Contains(text, "unexpected-canary") || slices.ContainsFunc(f.commands, func(cmd string) bool { return strings.Contains(cmd, "no-encrypt") }) {
				t.Fatal("visual did not retain inventory without private key access or disclosure")
			}
			if tc.known {
				for _, part := range []string{"WPA2 PPSK", "VLAN 1", "VLAN 40", "VLAN 50", "VLAN 70"} {
					if !strings.Contains(text, part) {
						t.Errorf("missing %q in visual\n%s", part, text)
					}
				}
			} else if strings.Contains(text, "WPA2 PPSK") || !strings.Contains(text, "VLAN ?") {
				t.Errorf("incomplete PPSK read was presented as verified:\n%s", text)
			}
		})
	}
}
