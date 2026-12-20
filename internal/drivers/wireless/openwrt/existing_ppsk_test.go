package openwrt

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/wireless"
)

const (
	fixtureExistingBSS  = "default_radio1"
	fixtureIoTKey       = "third-fixture-key"
	fixturePrimaryKey   = "primary-fixture-key"
	fixtureGuestKey     = "guest-fixture-key"
	existingStationPSKs = "vlanid=1 " + anyStationMAC + " " + fixturePrimaryKey + "\n" +
		"vlanid=40 " + anyStationMAC + " " + fixtureIoTKey + "\n" +
		"vlanid=50 " + anyStationMAC + " " + fixtureGuestKey + "\n"
	existingStationVLANs = "1 phy1-ap1-v1\n40 phy1-ap1-v40\n50 phy1-ap1-v50\n"
)

func TestExistingWLANConvertsToExplicitCredentialVLANsInPlace(t *testing.T) {
	device, fixture, req := existingPPSKFixture(t)
	change, err := device.Mutate(t.Context(), req, false)
	if err != nil || !change.Changed || change.Applied || fixture.writeCommand != "" {
		t.Fatalf("in-place preview failed or tried to write: %v", err)
	}
	preview, err := json.Marshal(change)
	if err != nil {
		t.Fatal(err)
	}
	for _, credential := range req.WLAN.Credentials {
		if strings.Contains(string(preview), credential.Passphrase) {
			t.Fatal("in-place preview exposed a key")
		}
	}
	fixture.appliedFixture(existingPPSKConfig(true), existingPPSKRuntime(true))
	fixture.runtimeKeys = []string{"", "", existingStationPSKs}
	fixture.runtimeVLANs = existingStationVLANs
	change, err = device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "apply_uncertain")
	if !change.SavedConfigurationVerified || change.Applied {
		t.Fatal("in-place update must verify the saved policy without assuming hostapd loaded it")
	}
	edits := fixture.payload()
	for _, edit := range edits {
		if !strings.HasPrefix(edit.Section, fixtureExistingBSS+"_") &&
			(edit.Section != fixtureExistingBSS || !slices.Contains([]string{"network", "key", "dynamic_vlan"}, edit.Option)) {
			t.Fatalf("unexpected section or operation: %s.%s", edit.Section, edit.Option)
		}
	}
	for _, want := range []wlanEdit{
		{Section: fixtureExistingBSS, Option: "network", Delete: true},
		{Section: fixtureExistingBSS, Option: "key", Delete: true},
		{Section: fixtureExistingBSS, Option: "dynamic_vlan", Value: "2"},
		{Section: fixtureExistingBSS + "_v1", Option: "network", Value: "lan"},
		{Section: fixtureExistingBSS + "_v40", Option: "network", Value: "iot"},
		{Section: fixtureExistingBSS + "_v50", Option: "network", Value: "guest"},
		{Section: fixtureExistingBSS + "_s1", Option: "vid", Value: "50"},
		{Section: fixtureExistingBSS + "_s2", Option: "vid", Value: "1"},
		{Section: fixtureExistingBSS + "_s3", Option: "vid", Value: "40"},
	} {
		if !slices.Contains(edits, want) {
			t.Errorf("missing expected operation: %s.%s", want.Section, want.Option)
		}
	}
	fixture.writeCommand = ""
	change, err = device.Mutate(t.Context(), req, false)
	if err != nil || change.Changed {
		t.Fatalf("repeating the same policy should be a no-op: %v", err)
	}
}

func TestExistingWLANCanRemoveCredentialAndRestoreSinglePrimaryKey(t *testing.T) {
	device, fixture, req := existingPPSKFixture(t)
	fixture.config = []string{existingPPSKConfig(true)}
	fixture.runtime = []string{existingPPSKRuntime(true)}
	fixture.runtimeKeys = []string{existingStationPSKs}
	fixture.runtimeVLANs = existingStationVLANs

	req.WLAN.Credentials = req.WLAN.Credentials[:2]
	plan, err := device.planWLAN(t.Context(), req, req.SSID)
	if err != nil {
		t.Fatalf("removing one PPSK failed: %v", err)
	}
	if !slices.Contains(plan.edits, wlanEdit{Section: fixtureExistingBSS + "_v40", Delete: true}) ||
		!slices.Contains(plan.edits, wlanEdit{Section: fixtureExistingBSS + "_s3", Delete: true}) ||
		plan.desired[qualified5GHzRadio].network != "" || len(plan.desired[qualified5GHzRadio].keys) != 2 {
		t.Fatal("partial removal did not preserve the remaining PPSK VLAN assignments")
	}

	req.WLAN.Credentials = req.WLAN.Credentials[:1]
	fixture.appliedFixture(existingPPSKConfig(false), existingPPSKRuntime(false))
	fixture.runtimeKeys = []string{existingStationPSKs, existingStationPSKs, ""}
	change, err := device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "apply_uncertain")
	if !change.SavedConfigurationVerified || change.Applied {
		t.Fatal("restoring the single key should verify saved state without claiming an on-air result")
	}
	edits := fixture.payload()
	for _, want := range []wlanEdit{
		{Section: fixtureExistingBSS, Option: "network", Value: "lan"},
		{Section: fixtureExistingBSS, Option: "key", Value: fixturePrimaryKey},
		{Section: fixtureExistingBSS, Option: "dynamic_vlan", Delete: true},
		{Section: fixtureExistingBSS + "_v1", Delete: true},
		{Section: fixtureExistingBSS + "_v40", Delete: true},
		{Section: fixtureExistingBSS + "_v50", Delete: true},
		{Section: fixtureExistingBSS + "_s1", Delete: true},
		{Section: fixtureExistingBSS + "_s2", Delete: true},
		{Section: fixtureExistingBSS + "_s3", Delete: true},
	} {
		if !slices.Contains(edits, want) {
			t.Errorf("missing restoration operation: %s.%s", want.Section, want.Option)
		}
	}
	fixture.runtimeKeys = []string{existingStationPSKs}
	fixture.writeCommand = ""
	_, err = device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "conflict")
	if fixture.writeCommand != "" {
		t.Fatal("restoration retry accepted a stale generated PPSK list")
	}
}

func TestExistingWLANRejectsUnsafePPSKUpdates(t *testing.T) {
	for _, name := range []string{"wrong primary key", "primary key on wrong VLAN", "extra primary key", "access port drift", "duplicate SSID", "delete existing BSS"} {
		t.Run(name, func(t *testing.T) {
			device, fixture, req := existingPPSKFixture(t)
			switch name {
			case "wrong primary key":
				req.WLAN.Credentials[0].Passphrase = "different-fixture-passphrase"
			case "primary key on wrong VLAN":
				req.WLAN.Credentials[0].VLAN = new(40)
				req.WLAN.Credentials[1].VLAN = new(1)
			case "extra primary key":
				req.WLAN.Credentials = append(req.WLAN.Credentials, wireless.Credential{Passphrase: "fourth-fixture-key", VLAN: new(1)})
			case "access port drift":
				fixture.kernel = strings.Replace(fixture.kernel, "[40,6,null]", "[40,0,null]", 1)
			case "duplicate SSID":
				duplicate := strings.Replace(fixtureManagedConfig(mutationFixtureKey, "guest"), `},"network":`, `,
				"default_radio1":{".type":"wifi-iface",".anonymous":false,"device":"radio1","mode":"ap","encryption":"psk2",
				  "ssid":"fixture's guest","network":"lan","key":"primary-fixture-key"}},"network":`, 1)
				fixture.config[0] = duplicate
			case "delete existing BSS":
				req.Operation, req.WLAN = wireless.DeleteWLAN, nil
			}
			_, err := device.Mutate(t.Context(), req, true)
			assertMutationCode(t, err, "conflict")
			if fixture.writeCommand != "" {
				t.Fatal("unsafe existing WLAN request reached the write path")
			}
		})
	}
}

func existingPPSKFixture(t *testing.T) (*Device, *mutationFixture, wireless.Mutation) {
	t.Helper()
	device, fixture := newMutationFixture(t)
	device.ppskCapable, device.credentialVLANCapable = true, true
	fixture.config = []string{existingPPSKConfig(false)}
	fixture.runtime = []string{existingPPSKRuntime(false)}
	fixture.kernel = `[["br-lan",[[1,0,null],[40,0,null],[50,0,null]]],
		["lan1",[[1,6,null],[40,0,null],[50,0,null]]],["lan2",[[40,6,null]]],["lan3",[[50,6,null]]]]`
	req := fixtureCreate()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	req.WLAN.VLAN = nil
	req.WLAN.Credentials = []wireless.Credential{
		{Passphrase: fixturePrimaryKey, VLAN: new(1)},
		{Passphrase: fixtureGuestKey, VLAN: new(50)},
		{Passphrase: fixtureIoTKey, VLAN: new(40)},
	}
	return device, fixture, req
}

func existingPPSKConfig(converted bool) string {
	header, raw, _ := strings.Cut(fixtureManagedConfig(fixturePrimaryKey, "lan"), "\n")
	var state mutationConfigState
	_ = json.Unmarshal([]byte(raw), &state)
	bss := state.Wireless[fixtureBSS]
	delete(state.Wireless, fixtureBSS)
	state.Wireless[fixtureExistingBSS] = bss
	state.Wireless["guest2g"] = mutationOptions{".type": "wifi-iface", "ssid": "fixture guest 2g"}
	state.Wireless["iot2g"] = mutationOptions{".type": "wifi-iface", "ssid": "fixture IoT 2g"}
	state.Network["lan"] = mutationOptions{".type": "interface", ".anonymous": false, "device": "br-lan.1", "proto": "dhcp"}
	state.Network["vid1"] = mutationOptions{".type": "bridge-vlan", "device": "br-lan", "vlan": "1", "ports": []any{"lan1:u*"}}
	state.Network["vid40"]["ports"] = []any{"lan1:t", "lan2:u*"}
	state.Network["vid50"]["ports"] = []any{"lan1:t", "lan3:u*"}
	if converted {
		delete(bss, "key")
		delete(bss, "network")
		bss["dynamic_vlan"] = "2"
		for i, row := range []struct{ key, vid, network string }{
			{fixtureGuestKey, "50", "guest"}, {fixturePrimaryKey, "1", "lan"}, {fixtureIoTKey, "40", "iot"},
		} {
			state.Wireless[stationSection(fixtureExistingBSS, i)] = mutationOptions{
				".type": "wifi-station", ".anonymous": false, "iface": []any{fixtureExistingBSS},
				"mac": []any{anyStationMAC}, "key": row.key, "vid": row.vid,
			}
			state.Wireless[fixtureExistingBSS+"_v"+row.vid] = mutationOptions{
				".type": "wifi-vlan", ".anonymous": false, "iface": []any{fixtureExistingBSS},
				"name": "v" + row.vid, "vid": row.vid, "network": []any{row.network},
			}
		}
	}
	body, _ := json.Marshal(state)
	return header + "\n" + string(body)
}

func existingPPSKRuntime(converted bool) string {
	runtime := strings.ReplaceAll(fixtureManagedRuntime("lan"), fixtureBSS, fixtureExistingBSS)
	runtime = strings.Replace(runtime, `"interfaces":[]`, `"interfaces":[
		{"section":"guest2g","ifname":"phy0-ap0","ssid":"fixture guest 2g","mode":"ap","encryption":"psk2","network":["guest"]},
		{"section":"iot2g","ifname":"phy0-ap1","ssid":"fixture IoT 2g","mode":"ap","encryption":"psk2","network":["iot"]}]`, 1)
	if !converted {
		return runtime
	}
	var rows []string
	for _, row := range []struct{ vid, network string }{{"1", "lan"}, {"40", "iot"}, {"50", "guest"}} {
		rows = append(rows, fmt.Sprintf(`{"section":"%s_v%s","ifname":"phy1-ap1-v%s","vid":"%s","network":["%s"]}`,
			fixtureExistingBSS, row.vid, row.vid, row.vid, row.network))
	}
	return strings.Replace(runtime, `"network":["lan"]`,
		`"network":[],"dynamic_vlan":"2","vlans":[`+strings.Join(rows, ",")+`]`, 1)
}
