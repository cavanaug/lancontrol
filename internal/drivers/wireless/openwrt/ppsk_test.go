package openwrt

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const secondFixtureKey = "fixture-second-credential"

const fixtureStationFile = anyStationMAC + " " + mutationFixtureKey + "\n" +
	anyStationMAC + " " + secondFixtureKey + "\n"

func ppskRequest() wireless.Mutation {
	req := fixtureCreate()
	req.WLAN.Credentials = append(req.WLAN.Credentials, wireless.Credential{Passphrase: secondFixtureKey})
	return req
}

func TestOpenWrtCredentialVLANPlanKeepsEachPasswordOnItsNetwork(t *testing.T) {
	device, _ := newMutationFixture(t)
	req := ppskRequest()
	req.WLAN.Credentials[1].VLAN = new(40)
	candidate, err := device.planWLAN(t.Context(), req, req.WLAN.SSID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []wlanEdit{
		{Section: fixtureBSS, Option: "dynamic_vlan", Value: "2"},
		{Section: fixtureBSS + "_s1", Option: "vid", Value: "50"},
		{Section: fixtureBSS + "_s2", Option: "vid", Value: "40"},
		{Section: fixtureBSS + "_v50", Option: "network", Value: "guest"},
		{Section: fixtureBSS + "_v40", Option: "network", Value: "iot"},
	} {
		if !slices.Contains(candidate.edits, want) {
			t.Errorf("missing scoped edit for %s.%s", want.Section, want.Option)
		}
	}
	if slices.ContainsFunc(candidate.edits, func(edit wlanEdit) bool {
		return edit.Section == fixtureBSS && (edit.Option == "key" || edit.Option == "network")
	}) {
		t.Fatal("split VLANs configured a fallback credential or network")
	}
	if _, err := candidate.writeCommand(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenWrtCredentialVLANPlanRequiresEveryAttachment(t *testing.T) {
	device, _ := newMutationFixture(t)
	req := ppskRequest()
	req.WLAN.Credentials[1].VLAN = new(70)
	_, err := device.planWLAN(t.Context(), req, req.WLAN.SSID)
	assertMutationCode(t, err, "conflict")
}

func TestOpenWrtCredentialVLANApplyAndPreserve(t *testing.T) {
	device, fixture := newMutationFixture(t)
	req := ppskRequest()
	req.WLAN.Credentials[1].VLAN = new(40)
	saved := splitVLANConfig()
	runtime := splitVLANRuntime()
	fixture.appliedFixture(saved, runtime)
	fixture.runtimeKeys = []string{splitVLANStationFile}
	change, err := device.Mutate(t.Context(), req, true)
	if err != nil || !change.Applied || !change.SavedConfigurationVerified {
		t.Fatalf("could not verify the request with two credential VLANs: %v", err)
	}
	for _, probe := range []string{"apk list", "/usr/sbin/hostapd", "/usr/share/ucode/wifi/ap.uc", "/lib/netifd/wireless-device.uc"} {
		if strings.Contains(fixture.writeCommand, probe) {
			t.Errorf("the PPSK write still checks installed software: %s", probe)
		}
	}
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	req.WLAN.Credentials, req.WLAN.VLAN = nil, nil
	fixture.writeCommand = ""
	change, err = device.Mutate(t.Context(), req, true)
	if err != nil || change.Changed || fixture.writeCommand != "" {
		t.Fatalf("omitting credentials did not preserve the VLAN assignments: %v", err)
	}
	fixture.runtimeKeys = []string{strings.Replace(splitVLANStationFile, "vlanid=50", "vlanid=40", 1)}
	_, err = device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "conflict")
}

func TestOpenWrtCredentialVLANDeletionRemovesAllOwnedSections(t *testing.T) {
	device, fixture := newMutationFixture(t)
	fixture.config = []string{splitVLANConfig()}
	fixture.runtime = []string{splitVLANRuntime()}
	fixture.runtimeKeys = []string{splitVLANStationFile}
	fixture.appliedFixture(mutationConfig(wifiFixtureRadios, networkFixture), wifiFixtureRuntime)
	change, err := device.Mutate(t.Context(), wireless.Mutation{
		Version: 1, Operation: wireless.DeleteWLAN, SSID: fixtureCreate().WLAN.SSID,
	}, true)
	if err != nil || !change.Applied {
		t.Fatalf("could not verify removal of the WLAN and its VLAN attachments: %v", err)
	}
	edits := fixture.payload()
	for _, suffix := range []string{"", "_s1", "_s2", "_v40", "_v50"} {
		if !slices.Contains(edits, wlanEdit{Section: fixtureBSS + suffix, Delete: true}) {
			t.Errorf("missing removal of owned section %s", fixtureBSS+suffix)
		}
	}
}

const splitVLANStationFile = "vlanid=50 " + anyStationMAC + " " + mutationFixtureKey + "\n" +
	"vlanid=40 " + anyStationMAC + " " + secondFixtureKey + "\n"

func splitVLANConfig() string {
	config := ppskConfig(mutationFixtureKey, secondFixtureKey)
	header, body, _ := strings.Cut(config, "\n")
	var state mutationConfigState
	_ = json.Unmarshal([]byte(body), &state)
	delete(state.Wireless[fixtureBSS], "network")
	state.Wireless[fixtureBSS]["dynamic_vlan"] = "2"
	state.Wireless[fixtureBSS+"_s1"]["vid"] = "50"
	state.Wireless[fixtureBSS+"_s2"]["vid"] = "40"
	for vid, network := range map[string]string{"50": "guest", "40": "iot"} {
		state.Wireless[fixtureBSS+"_v"+vid] = mutationOptions{
			".type": "wifi-vlan", ".anonymous": false, "iface": []string{fixtureBSS},
			"name": "v" + vid, "vid": vid, "network": []string{network},
		}
	}
	raw, _ := json.Marshal(state)
	return header + "\n" + string(raw)
}

func splitVLANRuntime() string {
	return strings.Replace(fixtureManagedRuntime("guest"), `"network":["guest"]`,
		`"network":[],"dynamic_vlan":"2","vlans":[`+
			`{"section":"`+fixtureBSS+`_v40","ifname":"phy1-ap1-v40","vid":"40","network":["iot"]},`+
			`{"section":"`+fixtureBSS+`_v50","ifname":"phy1-ap1-v50","vid":"50","network":["guest"]}]`, 1)
}

func TestOpenWrtPPSKCreateOnOneVLAN(t *testing.T) {
	device, fixture := newMutationFixture(t)
	req := ppskRequest()
	change, err := device.Mutate(t.Context(), req, false)
	if err != nil || !change.Changed || fixture.writeCommand != "" {
		t.Fatalf("PPSK preview failed or wrote configuration: %v", err)
	}
	fixture.appliedFixture(ppskConfig(mutationFixtureKey, secondFixtureKey), fixtureManagedRuntime("guest"))
	fixture.runtimeKeys = []string{fixtureStationFile}
	change, err = device.Mutate(t.Context(), req, true)
	if err != nil || !change.Applied || !change.SavedConfigurationVerified {
		t.Fatalf("PPSK apply did not verify: %v", err)
	}
	edits := fixture.payload()
	var stations, keys int
	for _, edit := range edits {
		if edit.Section == fixtureBSS && edit.Option == "key" {
			t.Fatal("PPSK create sets a shared fallback credential")
		}
		if edit.Value == "wifi-station" && edit.Option == "" {
			stations++
		}
		if edit.Option == "key" && strings.HasPrefix(edit.Section, fixtureBSS+"_s") {
			keys++
		}
	}
	if stations != 2 || keys != 2 || strings.Contains(strings.Join(change.Steps, " "), secondFixtureKey) {
		t.Fatal("PPSK create did not set two private station credentials")
	}
}

func TestStationKeyFileRejectsUnexpectedKeysAndAssignments(t *testing.T) {
	expected := []stationCredential{{key: "fixture-first-credential"}, {key: secondFixtureKey}}
	valid := anyStationMAC + " " + expected[1].key + "\n" + anyStationMAC + " " + expected[0].key + "\n"
	if !stationKeyFileMatches(valid, expected) {
		t.Fatal("PPSK readback order should not matter")
	}
	for _, bad := range []string{
		anyStationMAC + " " + expected[1].key + "\n",
		strings.Replace(valid, anyStationMAC, "02:00:00:00:00:01", 1),
		"vlanid=40 " + valid,
		valid + anyStationMAC + " fixture-unexpected-credential\n",
	} {
		if stationKeyFileMatches(bad, expected) {
			t.Fatal("accepted incomplete or unexpected generated credential policy")
		}
	}
}

func TestOpenWrtPPSKPreservesCredentialsAndRespectsFirmwarePolicy(t *testing.T) {
	device, fixture := newMutationFixture(t)
	fixture.config = []string{ppskConfig(mutationFixtureKey, secondFixtureKey)}
	fixture.runtime = []string{fixtureManagedRuntime("guest")}
	fixture.runtimeKeys = []string{fixtureStationFile}
	req := ppskRequest()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	req.WLAN.Credentials = nil
	change, err := device.Mutate(t.Context(), req, false)
	if err != nil || change.Changed {
		t.Fatalf("omitting credentials should preserve the PPSK set: %v", err)
	}
	req.WLAN.Credentials = []wireless.Credential{
		{Passphrase: secondFixtureKey}, {Passphrase: mutationFixtureKey},
	}
	change, err = device.Mutate(t.Context(), req, false)
	if err != nil || change.Changed {
		t.Fatalf("reordering the same credentials should be a no-op: %v", err)
	}
	req.WLAN.Credentials = ppskRequest().WLAN.Credentials
	req.WLAN.Credentials[1].VLAN = new(40)
	device.identity.Firmware = "25.12.11 r33553-0000000000"
	device.verifiedOnly = true
	fixture.commands = nil
	_, err = device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "unsupported")
	if len(fixture.commands) != 0 {
		t.Fatal("verified-only allowed an unlisted build to reach the mutation planner")
	}
}

func TestOpenWrtPPSKReplacementClearsOldSectionsButDoesNotAssumeHostapdAcceptedIt(t *testing.T) {
	device, fixture := newMutationFixture(t)
	fixture.config = []string{ppskConfig(mutationFixtureKey, secondFixtureKey)}
	fixture.runtime = []string{fixtureManagedRuntime("guest")}
	fixture.runtimeKeys = []string{fixtureStationFile, fixtureStationFile, ""}
	fixture.appliedFixture(fixtureManagedConfig(mutationFixtureKey, "guest"), fixtureManagedRuntime("guest"))
	req := fixtureCreate()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	change, err := device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "apply_uncertain")
	if change.Applied || !change.SavedConfigurationVerified {
		t.Fatalf("wanted a saved but unconfirmed credential change: %+v", change)
	}
	var deleted int
	for _, edit := range fixture.payload() {
		if strings.HasPrefix(edit.Section, fixtureBSS+"_s") && edit.Delete && edit.Option == "" {
			deleted++
		}
	}
	if deleted != 2 {
		t.Fatal("replacing the PPSK set did not remove its old station credentials")
	}
}

func TestOpenWrtPPSKReplacementGuardsGeneratedFileUnderLock(t *testing.T) {
	device, fixture := newMutationFixture(t)
	fixture.config = []string{ppskConfig(mutationFixtureKey, secondFixtureKey)}
	fixture.runtime = []string{fixtureManagedRuntime("guest")}
	fixture.runtimeKeys = []string{fixtureStationFile}
	fixture.writeStatus = "stale"
	req := ppskRequest()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	req.WLAN.Credentials[1].Passphrase = "synthetic-replacement"
	_, err := device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "conflict")
	guard, _, found := strings.Cut(fixture.writeCommand, "\n}\nguard ||")
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(fixtureStationFile)))
	if !found || !strings.Contains(guard, "sha256sum /var/run/hostapd-phy1-ap1.psk") ||
		!strings.Contains(guard, digest) {
		t.Fatal("the locked pre-commit guard did not verify the baseline credential file")
	}
}

func TestOpenWrtPPSKRejectsRunningCredentialDisagreement(t *testing.T) {
	device, fixture := newMutationFixture(t)
	fixture.config = []string{ppskConfig(mutationFixtureKey, secondFixtureKey)}
	fixture.runtime = []string{fixtureManagedRuntime("guest")}
	fixture.runtimeKeys = []string{anyStationMAC + " " + mutationFixtureKey + "\n"}
	req := ppskRequest()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	_, err := device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "conflict")
	if fixture.writeCommand != "" {
		t.Fatal("mutated a BSS whose generated credentials disagree with saved configuration")
	}
}

func ppskConfig(keys ...string) string {
	wirelessConfig := fixtureManagedConfig(mutationFixtureKey, "guest")
	_, body, _ := strings.Cut(wirelessConfig, "\n")
	var config mutationConfigState
	_ = json.Unmarshal([]byte(body), &config)
	delete(config.Wireless[fixtureBSS], "key")
	for i, key := range keys {
		config.Wireless[fixtureBSS+"_s"+strconv.Itoa(i+1)] = mutationOptions{
			".type": "wifi-station", ".anonymous": false, "iface": []string{fixtureBSS},
			"mac": []string{"00:00:00:00:00:00"}, "key": key,
		}
	}
	raw, _ := json.Marshal(config)
	return wifiFixtureHash + " " + networkFixtureHash + " " + mutationBootID + "\n" + string(raw)
}
