package openwrt

import (
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	nativeFixtureSSID = "Fixture Admin"
	nativeFixtureBSS  = "wifinet4"
	nativeFixtureNet  = networkFixture + `,"admin":{".type":"interface",".anonymous":false,"device":"br-lan.8","proto":"static"},
		"vid8":{".type":"bridge-vlan","device":"br-lan","vlan":"8","ports":["lan1:t"]}`
)

func nativeFixtureConfig(encryption string) string {
	return mutationConfig(wifiFixtureRadios+`,"wifinet4":{".type":"wifi-iface",".anonymous":false,
		"device":"radio0","mode":"ap","ssid":"Fixture Admin","network":["admin"],
		"encryption":"`+encryption+`","key":"synthetic-admin-key","ocv":"0","isolate":"1"}`, nativeFixtureNet)
}

func nativeFixtureRuntime(encryption string) string {
	return strings.Replace(wifiFixtureRuntime, `"interfaces":[]`, `"interfaces":[{"section":"wifinet4",
		"ifname":"phy0-ap3","ssid":"Fixture Admin","mode":"ap","encryption":"`+encryption+`","network":["admin"]}]`, 1)
}

func nativeFixtureUpdate(security wireless.Security) wireless.Mutation {
	return wireless.Mutation{Version: 1, Operation: wireless.UpdateWLAN, SSID: nativeFixtureSSID, WLAN: &wireless.WLAN{
		SSID: nativeFixtureSSID, Security: security, Bands: []wireless.Band{wireless.Band2GHz}, VLAN: new(8),
	}}
}

func TestNativeWLANChangesPersonalSecurityInPlace(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		security wireless.Security
	}{
		{"sae-mixed", "sae", wireless.WPA3},
		{"sae", "psk2", wireless.WPA2},
		{"psk2", "sae-mixed", wireless.Transition},
	} {
		t.Run(tc.to, func(t *testing.T) {
			device, f := newMutationFixture(t)
			f.config[0], f.runtime[0] = nativeFixtureConfig(tc.from), nativeFixtureRuntime(tc.from)
			req := nativeFixtureUpdate(tc.security)
			preview, err := device.Mutate(t.Context(), req, false)
			if err != nil || !preview.Changed || preview.Applied || f.writeCommand != "" {
				t.Fatalf("could not preview the native WLAN update: %+v, %v", preview, err)
			}
			f.appliedFixture(nativeFixtureConfig(tc.to), nativeFixtureRuntime(tc.to))
			result, err := device.Mutate(t.Context(), req, true)
			if err != nil || !result.Applied || !result.SavedConfigurationVerified {
				t.Fatalf("native security update did not verify: %+v, %v", result, err)
			}
			edits := f.payload()
			if len(edits) != 1 || edits[0].Section != nativeFixtureBSS || edits[0].Option != "encryption" || edits[0].Value != tc.to {
				t.Fatal("changing security should leave the key, network and LuCI settings untouched")
			}
		})
	}
}

func TestLanctlCreatedWLANCanSwitchToWPA3(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config[0], f.runtime[0] = fixtureManagedConfig(mutationFixtureKey, "guest"), fixtureManagedRuntime("guest")
	f.appliedFixture(strings.Replace(f.config[0], `"psk2"`, `"sae"`, 1), strings.Replace(f.runtime[0], `"psk2"`, `"sae"`, 1))
	req := fixtureCreate()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	req.WLAN.Security, req.WLAN.Credentials = wireless.WPA3, nil
	result, err := device.Mutate(t.Context(), req, true)
	if err != nil || !result.Applied {
		t.Fatalf("managed WLAN did not verify the switch to WPA3: %+v, %v", result, err)
	}
	edits := f.payload()
	if len(edits) != 1 || edits[0].Section != fixtureBSS || edits[0].Option != "encryption" || edits[0].Value != "sae" {
		t.Fatal("the WPA3 update recreated the managed WLAN or touched unrelated settings")
	}
}

func TestNativeWLANCredentialReplacementReportsUnconfirmedReload(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config[0], f.runtime[0] = nativeFixtureConfig("sae-mixed"), nativeFixtureRuntime("sae-mixed")
	f.appliedFixture(strings.Replace(f.config[0], "synthetic-admin-key", "replacement-fixture-key", 1), f.runtime[0])
	req := nativeFixtureUpdate(wireless.Transition)
	req.WLAN.Credentials = []wireless.Credential{{Passphrase: "replacement-fixture-key"}}
	result, err := device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "apply_uncertain")
	if result.Applied || !result.SavedConfigurationVerified || strings.Contains(f.writeCommand, "replacement-fixture-key") {
		t.Fatal("credential replacement leaked the key or claimed verification beyond saved readback")
	}
	edits := f.payload()
	if len(edits) != 1 || edits[0].Section != nativeFixtureBSS || edits[0].Option != "key" {
		t.Fatal("credential replacement required writes beyond the selected WLAN key")
	}
}

func TestNativeWLANDeleteFromConfigurationSession(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config[0], f.runtime[0] = nativeFixtureConfig("sae-mixed"), nativeFixtureRuntime("sae-mixed")
	req := wireless.Mutation{Version: 1, Operation: wireless.DeleteWLAN, SSID: nativeFixtureSSID}
	ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: req}}
	preview, err := device.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" || f.writeCommand != "" {
		t.Fatalf("could not preview deletion of the native WLAN: %+v, %v", preview.Steps, err)
	}
	before, ok := preview.Steps[0].Before.(wlanChangeSetState)
	if !ok || before.Security != wireless.Transition || before.VLAN != 8 || len(before.Bands) != 1 || before.Bands[0] != wireless.Band2GHz {
		t.Fatalf("incorrect native WLAN preview: %+v", preview.Steps[0].Before)
	}
	f.config = append(f.config, mutationConfig(wifiFixtureRadios, nativeFixtureNet))
	f.runtime = append(f.runtime, wifiFixtureRuntime)
	result, err := device.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || !result.Attempted || result.Steps[0].Status != "verified" {
		t.Fatalf("native WLAN removal did not verify: %+v, %v", result, err)
	}
	edits := f.payload()
	if len(edits) != 1 || edits[0].Section != nativeFixtureBSS || edits[0].Option != "" || !edits[0].Delete {
		t.Fatal("deleting the native WLAN affected another section or network")
	}
}

func TestNativeWLANSessionRejectsExternalChangesAfterPreview(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config[0], f.runtime[0] = nativeFixtureConfig("sae-mixed"), nativeFixtureRuntime("sae-mixed")
	ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: nativeFixtureUpdate(wireless.WPA3)}}
	preview, err := device.PreviewChangeSet(t.Context(), ops)
	if err != nil {
		t.Fatal(err)
	}
	f.config[0] = strings.Replace(f.config[0], wifiFixtureHash, strings.Repeat("c", 64), 1)
	result, err := device.CommitChangeSet(t.Context(), ops, &preview)
	assertMutationCode(t, err, "conflict")
	if result.Attempted || f.writeCommand != "" {
		t.Fatal("the session applied a native WLAN change from a stale preview")
	}
}

func TestNativeWLANRejectsDependenciesAndUnqualifiedSecurityOverrides(t *testing.T) {
	for _, tc := range []struct{ name, config string }{
		{"station reference", strings.Replace(nativeFixtureConfig("sae-mixed"), `},"network":{`, `,
			"other-key":{".type":"wifi-station","iface":["wifinet4"]}},"network":{`, 1)},
		{"PMF override", strings.Replace(nativeFixtureConfig("sae-mixed"), `"ocv":"0"`, `"ocv":"0","ieee80211w":"1"`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device, f := newMutationFixture(t)
			f.config[0], f.runtime[0] = tc.config, nativeFixtureRuntime("sae-mixed")
			_, err := device.Mutate(t.Context(), nativeFixtureUpdate(wireless.WPA3), true)
			if err == nil || f.writeCommand != "" {
				t.Fatal("unqualified native WLAN configuration reached apply")
			}
		})
	}
}
