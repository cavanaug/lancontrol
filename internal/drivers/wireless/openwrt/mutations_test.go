package openwrt

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/wireless"
)

const (
	wifiFixtureHash    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	networkFixtureHash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	mutationBootID     = "6ae17c1d-cc19-4f11-a934-974ca2797963"
	mutationFixtureKey = `fixture'PSK "$HOME" \; $(true)`
	fixtureBSS         = "wifictl_e900034a9eb17670f766c906_radio1"
	wifiFixtureRadios  = `"radio0":{".type":"wifi-device",".anonymous":false,"type":"mac80211","band":"2g"},
		"radio1":{".type":"wifi-device",".anonymous":false,"type":"mac80211","band":"5g"}`
	networkFixture = `"br":{".type":"device","name":"br-lan","type":"bridge"},
		"guest":{".type":"interface",".anonymous":false,"device":"br-lan.50","proto":"none"},
		"iot":{".type":"interface",".anonymous":false,"device":"br-lan.40","proto":"none"},
		"vid50":{".type":"bridge-vlan","device":"br-lan","vlan":"50","ports":["lan1:t"]},
		"vid40":{".type":"bridge-vlan","device":"br-lan","vlan":"40","ports":["lan1:t"]}`
	wifiFixtureRuntime = `{"radio0":{"up":true,"pending":false,"interfaces":[]},
		"radio1":{"up":true,"pending":false,"interfaces":[]}}`
)

type mutationFixture struct {
	t            *testing.T
	config       []string
	runtime      []string
	runtimeKeys  []string
	runtimeVLANs string
	kernel       string
	writeStatus  string
	writeError   error
	runtimeError error
	commands     []string
	writeCommand string
}

func (f *mutationFixture) Read(_ context.Context, label, command string) (string, error) {
	f.commands = append(f.commands, label)
	switch label {
	case "WLAN mutation configuration":
		if len(f.config) > 1 {
			defer func() { f.config = f.config[1:] }()
		}
		return f.config[0], nil
	case "WLAN mutation runtime":
		if f.writeCommand != "" && f.runtimeError != nil {
			return "", f.runtimeError
		}
		if len(f.runtime) > 1 {
			defer func() { f.runtime = f.runtime[1:] }()
		}
		return f.runtime[0], nil
	case "WLAN mutation bridge VLANs":
		return f.kernel, nil
	case "WLAN running credential list":
		if len(f.runtimeKeys) == 0 {
			return "", nil
		}
		if len(f.runtimeKeys) > 1 {
			defer func() { f.runtimeKeys = f.runtimeKeys[1:] }()
		}
		return f.runtimeKeys[0], nil
	case "WLAN running VLAN list":
		if f.runtimeVLANs != "" {
			return f.runtimeVLANs, nil
		}
		return "40 phy1-ap1-v40\n50 phy1-ap1-v50\n", nil
	case "WLAN hostapd status":
		return `{"status":"ENABLED"}`, nil
	case "WLAN mutation attachment":
		switch {
		case strings.Contains(command, "network.interface.lan"):
			return `{"up":true,"pending":false,"dynamic":false,"proto":"dhcp","device":"br-lan.1","l3_device":"br-lan.1"}`, nil
		case strings.Contains(command, "network.interface.guest"):
			return `{"up":true,"pending":false,"dynamic":false,"proto":"none","device":"br-lan.50","l3_device":"br-lan.50"}`, nil
		case strings.Contains(command, "network.interface.iot"):
			return `{"up":true,"pending":false,"dynamic":false,"proto":"none","device":"br-lan.40","l3_device":"br-lan.40"}`, nil
		default:
			f.t.Fatalf("unexpected attachment read")
		}
	case "WLAN mutation apply":
		f.writeCommand = command
		return f.writeStatus, f.writeError
	default:
		f.t.Fatalf("unexpected mutation operation %q", label)
	}
	return "", nil
}

func (*mutationFixture) Close() {}

func (f *mutationFixture) RunTransaction(ctx context.Context, label, bootID, command string, verify func(context.Context, string)) (string, error) {
	if bootID != mutationBootID {
		f.t.Fatal("write channel did not require the planned boot identity")
	}
	status, err := f.Read(ctx, label, command)
	if err == nil {
		verify(ctx, status)
	}
	return status, err
}

type mutationReadOnlyRunner struct{ runner }

func mutationConfig(wlan, network string) string {
	return wifiFixtureHash + " " + networkFixtureHash + " " + mutationBootID + "\n" +
		`{"wireless":{` + wlan + `},"network":{` + network + `}}`
}

func newMutationFixture(t *testing.T) (*Device, *mutationFixture) {
	t.Helper()
	f := &mutationFixture{
		t:           t,
		config:      []string{mutationConfig(wifiFixtureRadios, networkFixture)},
		runtime:     []string{wifiFixtureRuntime},
		kernel:      `[["br-lan",[[40,0,null],[50,0,null]]],["lan1",[[40,0,null],[50,0,null]]]]`,
		writeStatus: "committed",
	}
	device := &Device{
		identity: wireless.Device{Board: "glinet,gl-mt6000", Firmware: "25.12.6 r33311-981c978eff"},
		session:  f,
	}
	return device, f
}

func fixtureCreate() wireless.Mutation {
	vlan := 50
	return wireless.Mutation{Version: 1, Operation: wireless.CreateWLAN, WLAN: &wireless.WLAN{
		SSID: "fixture's guest", Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band5GHz},
		VLAN: &vlan, Credentials: []wireless.Credential{{Passphrase: mutationFixtureKey}},
	}}
}

func assertMutationCode(t *testing.T, err error, code string) {
	t.Helper()
	var failure *wireless.Failure
	if !errors.As(err, &failure) {
		t.Fatalf("wanted redacted %s failure; got %T", code, err)
	}
	if failure.Code != code || strings.Contains(failure.Message, mutationFixtureKey) {
		t.Fatalf("wanted redacted %s failure; got code %s", code, failure.Code)
	}
}

func TestWLANMutationPreviewDoesNotStage(t *testing.T) {
	device, f := newMutationFixture(t)
	change, err := device.Mutate(context.Background(), fixtureCreate(), false)
	if err != nil || !change.Changed || change.Applied || f.writeCommand != "" || len(change.Steps) == 0 {
		t.Fatalf("preview did not return a read-only plan: %+v, %v", change, err)
	}
	b, err := json.Marshal(change)
	if err != nil || strings.Contains(string(b), "fixture'PSK") {
		t.Fatal("preview exposed credential data")
	}
}

func TestWLANMutationRejectsUnqualifiedBand(t *testing.T) {
	device, f := newMutationFixture(t)
	req := fixtureCreate()
	req.WLAN.Bands = []wireless.Band{wireless.Band2GHz}
	_, err := device.Mutate(t.Context(), req, true)
	assertMutationCode(t, err, "unsupported")
	if f.writeCommand != "" {
		t.Fatal("unqualified band reached the write path")
	}
}

func TestWLANMutationRequiresTaggedBridgeVLAN(t *testing.T) {
	for name, kernel := range map[string]string{
		"missing uplink": `[["br-lan",[[50,0,null]]]]`,
		"untagged":       `[["br-lan",[[50,0,null]]],["lan1",[[50,4,null]]]]`,
		"pvid":           `[["br-lan",[[50,0,null]]],["lan1",[[50,2,null]]]]`,
		"unknown range":  `[["br-lan",[[50,0,52]]],["lan1",[[50,0,null]]]]`,
	} {
		t.Run(name, func(t *testing.T) {
			device, f := newMutationFixture(t)
			f.kernel = kernel
			_, err := device.Mutate(context.Background(), fixtureCreate(), true)
			assertMutationCode(t, err, "conflict")
			if f.writeCommand != "" {
				t.Fatal("unsafe attachment reached the write path")
			}
		})
	}
}

func TestWLANMutationAcceptsBareLANMemberOnlyWhenUntagged(t *testing.T) {
	for _, tc := range []struct {
		name, entries string
		allowed       bool
	}{
		{"implicit PVID", `[[50,6,null]]`, true},
		{"PVID on another VLAN", `[[40,6,null],[50,4,null]]`, true},
		{"tagged", `[[50,0,null]]`, false},
		{"missing", `[]`, false},
		{"unsupported flags", `[[50,7,null]]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			device, f := newMutationFixture(t)
			network := strings.Replace(networkFixture, `"ports":["lan1:t"]`, `"ports":["lan1:t","lan3"]`, 1)
			f.config[0] = mutationConfig(wifiFixtureRadios, network)
			f.kernel = `[["br-lan",[[40,0,null],[50,0,null]]],["lan1",[[40,0,null],[50,0,null]]],["lan3",` + tc.entries + `]]`
			change, err := device.Mutate(t.Context(), fixtureCreate(), false)
			if tc.allowed {
				if err != nil || !change.Changed || change.Applied || f.writeCommand != "" {
					t.Fatalf("read-only preview did not accept implicit access membership: %v", err)
				}
			} else {
				assertMutationCode(t, err, "conflict")
			}
		})
	}
}

func TestWLANMutationRejectsConfiguredVLANUpperOnDifferentLowerLink(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config[0] = mutationConfig(wifiFixtureRadios, networkFixture+`,
		"upper":{".type":"device","name":"br-lan.50","type":"8021q","ifname":"lan2","vid":"50"}`)
	_, err := device.Mutate(context.Background(), fixtureCreate(), true)
	assertMutationCode(t, err, "conflict")
	if f.writeCommand != "" {
		t.Fatal("different VLAN upper link reached the write path")
	}
}

func TestWLANMutationRejectsExternalSSIDAndUnknownFirmware(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config = []string{mutationConfig(wifiFixtureRadios+`,
		"external":{".type":"wifi-iface","ssid":"fixture's guest"}`, networkFixture)}
	_, err := device.Mutate(context.Background(), fixtureCreate(), true)
	assertMutationCode(t, err, "conflict")
	if f.writeCommand != "" {
		t.Fatal("foreign SSID reached the write path")
	}
	device.identity.Firmware += "-modified"
	f.commands = nil
	_, err = device.Mutate(context.Background(), fixtureCreate(), false)
	assertMutationCode(t, err, "unsupported")
	if len(f.commands) != 0 {
		t.Fatal("unknown profile reached native commands")
	}
}

func TestWLANMutationComparesFreshCandidate(t *testing.T) {
	device, f := newMutationFixture(t)
	drifted := strings.Replace(f.config[0], wifiFixtureHash, networkFixtureHash, 1)
	f.config = append(f.config, drifted)
	_, err := device.Mutate(context.Background(), fixtureCreate(), true)
	assertMutationCode(t, err, "conflict")
	if f.writeCommand != "" {
		t.Fatal("stale candidate reached the write path")
	}
}

func TestWLANMutationReportsUncertaintyWithoutNativeErrors(t *testing.T) {
	for _, lostResponse := range []bool{true, false} {
		device, f := newMutationFixture(t)
		if lostResponse {
			f.writeError = errors.New(mutationFixtureKey)
		}
		change, err := device.Mutate(context.Background(), fixtureCreate(), true)
		assertMutationCode(t, err, "apply_uncertain")
		if f.writeCommand == "" || !change.Changed || change.Applied || change.Verification != "uncertain" {
			t.Fatalf("write or saved readback failure did not report an uncertain apply: %+v", change)
		}
	}
}

func fixtureManagedConfig(key, network string) string {
	b, _ := json.Marshal(key)
	return mutationConfig(wifiFixtureRadios+`,
		"`+fixtureBSS+`":{".type":"wifi-iface",".anonymous":false,"device":"radio1",
			"mode":"ap","ssid":"fixture's guest","encryption":"psk2","network":"`+network+`","key":`+string(b)+`}`, networkFixture)
}

func TestReadManagedWLANPassphrase(t *testing.T) {
	const ssid = "fixture's guest"
	t.Run("exact match", func(t *testing.T) {
		device, fixture := newMutationFixture(t)
		fixture.config = []string{fixtureManagedConfig(mutationFixtureKey, "guest")}
		key, err := device.WLANPassphrase(t.Context(), ssid)
		if err != nil || key != mutationFixtureKey {
			t.Fatal("could not read the saved fixture passphrase")
		}
		if len(fixture.commands) != 1 || fixture.writeCommand != "" {
			t.Fatal("passphrase lookup performed more than a saved configuration read")
		}
	})
	t.Run("different SSID", func(t *testing.T) {
		device, fixture := newMutationFixture(t)
		fixture.config = []string{fixtureManagedConfig(mutationFixtureKey, "guest")}
		key, err := device.WLANPassphrase(t.Context(), "Fixture's guest")
		assertMutationCode(t, err, "not_found")
		if key != "" {
			t.Fatal("passphrase returned for a different SSID")
		}
	})
	t.Run("duplicate unmanaged SSID", func(t *testing.T) {
		device, fixture := newMutationFixture(t)
		config := strings.Replace(fixtureManagedConfig(mutationFixtureKey, "guest"), `},"network":`, `,
			"other":{".type":"wifi-iface","ssid":"fixture's guest"}},"network":`, 1)
		fixture.config = []string{config}
		key, err := device.WLANPassphrase(t.Context(), ssid)
		assertMutationCode(t, err, "conflict")
		if key != "" {
			t.Fatal("ambiguous SSID returned a passphrase")
		}
	})
	t.Run("unqualified firmware", func(t *testing.T) {
		device, fixture := newMutationFixture(t)
		device.identity.Firmware = "unqualified"
		key, err := device.WLANPassphrase(t.Context(), ssid)
		assertMutationCode(t, err, "unsupported")
		if key != "" || len(fixture.commands) != 0 {
			t.Fatal("unqualified profile read a passphrase")
		}
	})
}

func fixtureManagedRuntime(network string) string {
	return `{"radio0":{"up":true,"pending":false,"interfaces":[]},
		"radio1":{"up":true,"pending":false,"interfaces":[{"section":"` + fixtureBSS + `","ifname":"phy1-ap1",
		  "ssid":"fixture's guest","mode":"ap","encryption":"psk2","network":["` + network + `"]}]}}`
}

func (f *mutationFixture) appliedFixture(config, runtime string) {
	f.config = append(f.config, f.config[0], config)
	f.runtime = append(f.runtime, f.runtime[0], runtime)
}

func (f *mutationFixture) payload() []wlanEdit {
	f.t.Helper()
	syntax := exec.Command("sh", "-n")
	syntax.Stdin = strings.NewReader(f.writeCommand)
	if err := syntax.Run(); err != nil {
		f.t.Fatalf("generated transaction is not valid shell: %v", err)
	}
	if strings.Contains(f.writeCommand, mutationFixtureKey) || strings.Contains(f.writeCommand, "commit network") {
		f.t.Fatal("transaction contains a cleartext key or a wired commit")
	}
	_, heredoc, start := strings.Cut(f.writeCommand, "<<'WIFICTL_PAYLOAD'")
	_, payload, header := strings.Cut(heredoc, "\n")
	payload, _, end := strings.Cut(payload, "\nWIFICTL_PAYLOAD\n")
	body, err := base64.StdEncoding.DecodeString(payload)
	var edits []wlanEdit
	if !start || !header || !end || err != nil || json.Unmarshal(body, &edits) != nil {
		f.t.Fatal("could not recover typed delta from transaction stdin")
	}
	return edits
}

func TestWLANMutationCreateVerifiesSavedAndRuntimeConfiguration(t *testing.T) {
	device, f := newMutationFixture(t)
	f.appliedFixture(fixtureManagedConfig(mutationFixtureKey, "guest"), fixtureManagedRuntime("guest"))
	change, err := device.Mutate(context.Background(), fixtureCreate(), true)
	if err != nil || !change.Changed || !change.Applied || change.Verification != "saved_configuration_and_runtime_wlan_metadata" {
		t.Fatalf("create did not verify saved and running config: %+v, %v", change, err)
	}
	if !strings.Contains(f.writeCommand, "/proc/sys/kernel/random/boot_id") ||
		!strings.Contains(f.writeCommand, mutationBootID) {
		t.Fatal("the separate write connection did not guard the boot identity from the read session")
	}
	want := map[string]string{
		"": "wifi-iface", "device": "radio1", "mode": "ap", "ssid": "fixture's guest",
		"encryption": "psk2", "network": "guest", "key": mutationFixtureKey,
	}
	edits := f.payload()
	if len(edits) != len(want) {
		t.Fatalf("create used %d native operations, want %d", len(edits), len(want))
	}
	for _, edit := range edits {
		value, ok := want[edit.Option]
		if edit.Section != fixtureBSS || edit.Delete || !ok || edit.Value != value {
			t.Fatalf("create edited unexpected section, field or value (field %q)", edit.Option)
		}
		delete(want, edit.Option)
	}
}

func TestWLANMutationUpdatePreservesKeyAndNoOpDoesNotWrite(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config = []string{fixtureManagedConfig(mutationFixtureKey, "guest")}
	f.runtime = []string{fixtureManagedRuntime("guest")}
	req := fixtureCreate()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	req.WLAN.Credentials = nil
	change, err := device.Mutate(context.Background(), req, true)
	if err != nil || change.Changed || change.Applied || f.writeCommand != "" {
		t.Fatalf("unchanged update attempted a write: %+v, %v", change, err)
	}
	*req.WLAN.VLAN = 40
	f.appliedFixture(fixtureManagedConfig(mutationFixtureKey, "iot"), fixtureManagedRuntime("iot"))
	change, err = device.Mutate(context.Background(), req, true)
	if err != nil || !change.Changed || !change.Applied {
		t.Fatalf("WLAN attachment update did not apply: %+v, %v", change, err)
	}
	edits := f.payload()
	if len(edits) != 1 || edits[0] != (wlanEdit{Section: fixtureBSS, Option: "network", Value: "iot"}) {
		t.Fatal("attachment update changed unrelated settings or rewrote the omitted key")
	}
}

func TestWLANMutationDeleteOnlyNamedSectionsForExactSSID(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config = []string{fixtureManagedConfig(mutationFixtureKey, "guest")}
	f.runtime = []string{fixtureManagedRuntime("guest")}
	f.appliedFixture(mutationConfig(wifiFixtureRadios, networkFixture), wifiFixtureRuntime)
	req := wireless.Mutation{Version: 1, Operation: wireless.DeleteWLAN, SSID: "fixture's guest"}
	change, err := device.Mutate(context.Background(), req, true)
	if err != nil || !change.Changed || !change.Applied {
		t.Fatalf("delete did not verify removal: %+v, %v", change, err)
	}
	edits := f.payload()
	if len(edits) != 1 || edits[0] != (wlanEdit{Section: fixtureBSS, Delete: true}) {
		t.Fatal("delete affected an unrelated section")
	}
}

func TestWLANMutationRuntimeFailureReportsUncertainApply(t *testing.T) {
	device, f := newMutationFixture(t)
	f.appliedFixture(fixtureManagedConfig(mutationFixtureKey, "guest"), fixtureManagedRuntime("guest"))
	f.runtimeError = errors.New(mutationFixtureKey)
	change, err := device.Mutate(context.Background(), fixtureCreate(), true)
	assertMutationCode(t, err, "apply_uncertain")
	if change.Applied || change.Verification != "uncertain" || !change.SavedConfigurationVerified {
		t.Fatalf("incorrect partial verification: %+v", change)
	}
}

func TestWLANMutationReloadFailureReportsUncertainApply(t *testing.T) {
	device, f := newMutationFixture(t)
	f.appliedFixture(fixtureManagedConfig(mutationFixtureKey, "guest"), fixtureManagedRuntime("guest"))
	f.writeStatus = "reload_failed"
	change, err := device.Mutate(context.Background(), fixtureCreate(), true)
	assertMutationCode(t, err, "apply_uncertain")
	if change.Applied || change.Verification != "uncertain" || !change.SavedConfigurationVerified {
		t.Fatalf("incorrect verification after reload failure: %+v", change)
	}
}

func TestWLANMutationUnsupportedModesDoNotReachDevice(t *testing.T) {
	device, f := newMutationFixture(t)
	creation := fixtureCreate()
	creation.WLAN.Credentials = append(creation.WLAN.Credentials, wireless.Credential{Passphrase: "another fixture passphrase"})
	_, err := device.Mutate(context.Background(), creation, true)
	assertMutationCode(t, err, "unsupported")
	if len(f.commands) != 0 {
		t.Fatal("unsupported input reached device reads or writes")
	}
}

func TestWLANMutationRequiresSensitiveTransportForApply(t *testing.T) {
	device, f := newMutationFixture(t)
	device.session = mutationReadOnlyRunner{f}
	_, err := device.Mutate(context.Background(), fixtureCreate(), true)
	assertMutationCode(t, err, "unsupported")
	if f.writeCommand != "" {
		t.Fatal("a credential reached an interactive shell without sensitive handling")
	}
}
