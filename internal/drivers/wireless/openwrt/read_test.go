package openwrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const boardFixture = `{
	"model":"GL.iNet GL-MT6000",
	"board_name":"glinet,gl-mt6000",
	"hostname":"fixture-ap",
	"release":{"distribution":"OpenWrt","version":"25.12.6","revision":"r33311-981c978eff"}
}`

const snapshotFixture = `{
  "config": {
    "radio_a":{"type":"wifi-device","band":"2g","channel":"auto","htmode":"HE20","txpower":"16","country":"US"},
    "radio_b":{"type":"wifi-device","band":"5g","channel":"36","htmode":"HE80","country":"US"},
    "radio_c":{"type":"wifi-device","band":"6g","channel":"5","htmode":"HE160","disabled":"1","country":"US"},
    "first":{"type":"wifi-iface","device":"radio_a","mode":"ap","ssid":"Synthetic Mixed","encryption":"psk-mixed","network":["example_lan"]},
    "second":{"type":"wifi-iface","device":"radio_a","mode":"ap","ssid":"Synthetic Shared","encryption":"psk2","network":["example_lan"]},
    "third":{"type":"wifi-iface","device":"radio_b","mode":"ap","ssid":"Synthetic Shared","encryption":"sae-mixed","network":["example_guest"]},
    "fourth":{"type":"wifi-iface","device":"radio_b","mode":"ap","ssid":"Synthetic Shared","encryption":"sae-mixed","network":["example_guest"]},
    "inactive":{"type":"wifi-iface","device":"radio_c","mode":"ap","ssid":"Synthetic Offline","encryption":"sae"},
    "uplink":{"type":"wifi-iface","device":"radio_b","mode":"sta","ssid":"Synthetic Uplink","encryption":"sae"}
  },
  "status": {
    "radio_a":{"up":true,"interfaces":[{"section":"first","ifname":"ap-a","ssid":"Synthetic Mixed","network":["example_lan"]},{"section":"second","ifname":"ap-aa","ssid":"Synthetic Shared","network":["example_lan"]}]},
    "radio_b":{"up":true,"interfaces":[{"section":"third","ifname":"ap-b","ssid":"Synthetic Shared","network":["example_guest"]},{"section":"uplink","ifname":"sta-b","ssid":"Synthetic Uplink"}]},
    "radio_c":{"up":false,"interfaces":[]}
  }
}`

const iwFixture = `phy#2
	Interface sta-b
		addr 02:00:5e:10:20:0a
		type managed
		channel 36 (5180 MHz), width: 80 MHz, center1: 5210 MHz
	Interface ap-b
		addr 02:00:5e:10:20:0b
		ssid Synthetic Shared
		type AP
		channel 36 (5180 MHz), width: 80 MHz, center1: 5210 MHz
		txpower 20.00 dBm
phy#0
	Interface ap-aa
		addr 02:00:5e:10:20:0c
		ssid Synthetic Shared
		type AP
		channel 6 (2437 MHz), width: 20 MHz, center1: 2437 MHz
		txpower 15.00 dBm
	Interface ap-a
		addr 02:00:5e:10:20:0d
		ssid Synthetic Mixed
		type AP
		channel 6 (2437 MHz), width: 20 MHz, center1: 2437 MHz
		txpower 15.00 dBm`

func TestWirelessViewsShareNativeInventoryWithinRead(t *testing.T) {
	f := newReadFixture(t)
	d := &Device{session: f}
	for _, channel := range []int{6, 11} {
		if channel == 11 {
			f.outputs["LC_ALL=C iw dev"] = strings.ReplaceAll(iwFixture, "channel 6 (2437 MHz)", "channel 11 (2462 MHz)")
		}
		ctx := readsnapshot.Scope(t.Context())
		f.commands = nil
		radios, err := d.Radios(ctx)
		if err != nil || len(radios) != 3 {
			t.Fatalf("radios: %d, %v", len(radios), err)
		}
		if radios[0].ID != "radio_a" || radios[0].Channel == nil || *radios[0].Channel != channel || radios[0].FrequencyMHz == nil {
			t.Fatalf("read did not observe channel %d: %+v", channel, radios[0])
		}
		*radios[0].FrequencyMHz = 0 // Mutating output must not poison the sample.
		wlans, err := d.WLANs(ctx)
		if err != nil || len(wlans) != 3 {
			t.Fatalf("WLANs: %d, %v", len(wlans), err)
		}
		if radio := wlans[0].Instances[0]; radio.FrequencyMHz == nil || *radio.FrequencyMHz == 0 {
			t.Fatal("a caller's edit to a returned radio leaked into WLAN inventory")
		}
		for _, cmd := range []string{snapshotCommand, "LC_ALL=C iw dev"} {
			count := 0
			for _, actual := range f.commands {
				if actual == cmd {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("inventory command issued %d times", count)
			}
		}
	}
}

func TestUnknownBandDoesNotHideDuplicateWLAN(t *testing.T) {
	f := newReadFixture(t)
	f.outputs[snapshotCommand] = `{
  "config": {
    "radio_a":{"type":"wifi-device","band":"60g"},
    "first":{"type":"wifi-iface","device":"radio_a","mode":"ap","ssid":"Synthetic Duplicate","encryption":"psk2"},
    "second":{"type":"wifi-iface","device":"radio_a","mode":"ap","ssid":"Synthetic Duplicate","encryption":"psk2"}
  },
  "status": {}
}`
	device := Device{session: f}
	wlans, err := device.WLANs(t.Context())
	if err != nil || len(wlans) != 1 || !wlans[0].Inconsistent {
		t.Fatalf("WLANs = %+v, %v", wlans, err)
	}
	data, err := json.Marshal(wlans[0])
	if err != nil || strings.Contains(string(data), `"band":""`) {
		t.Fatalf("invalid observed band: %s, %v", data, err)
	}
}

func TestWLANInventoryReportsConfiguredCredentialCount(t *testing.T) {
	f := newReadFixture(t)
	f.outputs[snapshotCommand] = `{"config":{
		"radio1":{"type":"wifi-device","band":"5g"},
		"wlan":{"type":"wifi-iface","device":"radio1","mode":"ap","ssid":"Fixture PPSK","encryption":"psk2","credential_count":3,"credential_vlans":[1005,70,70]}
	},"status":{}}`
	f.outputs[vlanObservationCommand] = "lab.70 | 70 | lab\n" + vlanObservationSeparator +
		`{"interface":[{"interface":"Lab","up":true,"device":"lab.70"}]}`
	d := Device{session: f}
	wlans, err := d.WLANs(t.Context())
	if err != nil || len(wlans) != 1 || wlans[0].CredentialCount == nil || *wlans[0].CredentialCount != 3 {
		t.Fatalf("WLAN inventory did not report the configured credential count: %v", err)
	}
	want := []wireless.VLANDestination{{ID: 70, Name: "Lab"}, {ID: 1005}}
	if got := wlans[0].Instances[0].VLANDestinations; !reflect.DeepEqual(got, want) {
		t.Fatalf("PPSK destinations = %+v; want %+v", got, want)
	}
}

type wirelessFixtureRunner struct {
	t        *testing.T
	outputs  map[string]string
	failures map[string]error
	commands []string
	closed   bool
}

func (f *wirelessFixtureRunner) Command(_ context.Context, _, command string) (string, error) {
	f.t.Helper()
	f.commands = append(f.commands, command)
	if err := f.failures[command]; err != nil {
		return "", err
	}
	if output, ok := f.outputs[command]; ok {
		return output, nil
	}
	f.t.Fatalf("unexpected device command: %s", command)
	return "", nil
}

func (f *wirelessFixtureRunner) Close() { f.closed = true }

func newReadFixture(t *testing.T) *wirelessFixtureRunner {
	t.Helper()
	return &wirelessFixtureRunner{t: t, outputs: map[string]string{
		"ubus call system board": boardFixture,
		snapshotCommand:          snapshotFixture,
		"LC_ALL=C iw dev":        iwFixture,
		vlanObservationCommand:   "\n--lanctl-netifd--\n{\"interface\":[]}",
		phyInfoCommand("phy0"):   "Permanent MAC: 02:00:5e:10:20:01\nWiphy phy0\n	* 2437.0 MHz [6] (20.0 dBm)",
		phyInfoCommand("phy2"):   "Permanent MAC: 00:00:00:00:00:00\nWiphy phy2\n	* 5180.0 MHz [36] (20.0 dBm)",
	}}
}

func TestWirelessInventoryFitsInteractiveShellLines(t *testing.T) {
	// The qualified BusyBox shell truncates long interactive input lines.
	// Leave room at both ends for the transport frame.
	const maxCommandLine = 440
	for i, line := range strings.Split(snapshotCommand, "\n") {
		if len(line) > maxCommandLine {
			t.Errorf("wireless inventory line %d has %d bytes, max %d", i+1, len(line), maxCommandLine)
		}
	}
}

func TestOpenWrtTargetValidation(t *testing.T) {
	for _, tc := range []struct {
		target, username string
		host, user       string
		port             uint16
	}{
		{"fixture.example", "", "fixture.example", "root", 0},
		{"192.0.2.20:2222", "operator", "192.0.2.20", "operator", 2222},
		{"ssh://operator@[2001:db8::10]:2222", "", "2001:db8::10", "operator", 2222},
		{"2001:db8::10", "", "2001:db8::10", "root", 0},
	} {
		host, user, port, err := parseTarget(tc.target, tc.username)
		if err != nil || host != tc.host || user != tc.user || port != tc.port {
			t.Errorf("%q: got %q %q %d, %v", tc.target, host, user, port, err)
		}
	}
	for _, tc := range []struct{ target, username string }{
		{"ssh://root@fixture.example/br-lan", ""},
		{"ssh://root:fixture-password@fixture.example", ""},
		{"ssh://root@fixture.example", "operator"},
		{"ssh://fixture.example?option=value", ""},
		{"ssh://fixture.example#", ""},
		{"https://fixture.example", ""},
		{"-oProxyCommand=x", ""},
		{"ssh://fixture.example", "-F"},
		{"fixture.example:", ""},
		{"fixture.example:65536", ""},
		{"fixture.example:0", ""},
	} {
		if _, _, _, err := parseTarget(tc.target, tc.username); err == nil || strings.Contains(err.Error(), "fixture-password") {
			t.Errorf("accepted unsafe target or exposed userinfo: %v", err)
		}
	}
}

func TestQualifiesWirelessWithoutWiredInventory(t *testing.T) {
	f := newReadFixture(t)
	d, err := qualify(context.Background(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	device, err := d.Device(context.Background())
	if err != nil || device.Vendor != "OpenWrt" || device.Board != "glinet,gl-mt6000" ||
		device.Firmware != "25.12.6 r33311-981c978eff" || device.Country != "US" || device.Hostname != "fixture-ap" {
		t.Fatalf("device = %+v, %v", device, err)
	}
	caps, err := d.Capabilities(context.Background())
	if err != nil || !caps.WLANs || !caps.Radios || !caps.Clients || !caps.Survey || !caps.Neighbors ||
		caps.Scan || !reflect.DeepEqual(caps.Bands, []wireless.Band{wireless.Band2GHz, wireless.Band5GHz, wireless.Band6GHz}) {
		t.Fatalf("capabilities = %+v, %v", caps, err)
	}
}

type privateReadFixture struct{ *wirelessFixtureRunner }

func (f privateReadFixture) RunTransaction(context.Context, string, string, string, func(context.Context, string)) (string, error) {
	f.t.Fatal("capability discovery attempted a write")
	return "", nil
}

func TestRadioWriteCapabilityIsPerRadio(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		radio1Write  bool
	}{
		{"radio1 country set", `"radio0":{"type":"wifi-device","band":"2g"},
			"radio1":{"type":"wifi-device","band":"5g","country":"US"}`, true},
		{"only radio0 country set", `"radio0":{"type":"wifi-device","band":"2g","country":"US"},
			"radio1":{"type":"wifi-device","band":"5g"}`, true},
		{"both countries unset", `"radio0":{"type":"wifi-device","band":"2g"},
			"radio1":{"type":"wifi-device","band":"5g"}`, true},
		{"radio1 missing", `"radio0":{"type":"wifi-device","band":"2g"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadFixture(t)
			f.outputs[snapshotCommand] = `{"config":{` + tc.config + `},"status":{}}`
			d, err := qualify(t.Context(), privateReadFixture{f}, false)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			caps, err := d.Capabilities(t.Context())
			if err != nil || !caps.RadioWrite || !caps.Scan {
				t.Fatalf("aggregate capabilities = %+v, %v", caps, err)
			}
			first, second := caps.RadioCapabilities["radio0"], caps.RadioCapabilities["radio1"]
			if !first.RadioWrite || !first.ActiveScan || second.RadioWrite != tc.radio1Write {
				t.Fatalf("per-radio capabilities = %+v", caps.RadioCapabilities)
			}
		})
	}
}

func TestPerRadioCapabilitiesPreserveExactFirmwareGate(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["ubus call system board"] = strings.Replace(boardFixture, "r33311-981c978eff", "r33311-0000000000", 1)
	f.outputs[snapshotCommand] = `{"config":{"radio1":{"type":"wifi-device","band":"5g"}},"status":{}}`
	d, err := qualify(t.Context(), privateReadFixture{f}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	caps, err := d.Capabilities(t.Context())
	if err != nil || caps.RadioWrite || caps.Scan {
		t.Fatalf("aggregate capabilities = %+v, %v", caps, err)
	}
	body, err := json.Marshal(caps)
	if err != nil || !strings.Contains(string(body), `"radio_capabilities":{"radio1":{"radio_write":false,"active_scan":false}}`) {
		t.Fatalf("unqualified firmware capabilities = %s, %v", body, err)
	}
}

func TestGLMT6000WirelessFirmwarePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, board, version, revision string
		strict, supported              bool
	}{
		{"series baseline", "glinet,gl-mt6000", "25.12.0", "r32713-f919e7899d", false, true},
		{"later micro release", "glinet,gl-mt6000", "25.12.11", "r33553-0000000000", false, true},
		{"later micro release with verified-only", "glinet,gl-mt6000", "25.12.11", "r33553-0000000000", true, false},
		{"attested build", "glinet,gl-mt6000", "25.12.7", "r33553-be3d18fc70", false, true},
		{"attested build with verified-only", "glinet,gl-mt6000", "25.12.7", "r33553-be3d18fc70", true, true},
		{"different release series", "glinet,gl-mt6000", "26.06.0", "r33553-0000000000", false, false},
		{"release candidate", "glinet,gl-mt6000", "25.12.0-rc1", "r33553-0000000000", false, false},
		{"different board", "fixture,other-ap", "25.12.7", "r33553-be3d18fc70", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadFixture(t)
			f.outputs["ubus call system board"] = strings.NewReplacer("25.12.6", tc.version,
				"r33311-981c978eff", tc.revision, "glinet,gl-mt6000", tc.board).Replace(boardFixture)
			f.outputs[snapshotCommand] = `{"config":{"radio0":{"type":"wifi-device","band":"2g"},
				"radio1":{"type":"wifi-device","band":"5g"}},"status":{}}`
			var warnings bytes.Buffer
			ctx := firmware.WithWarningOutput(t.Context(), &warnings)
			d, err := qualify(ctx, privateReadFixture{f}, tc.strict)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if (warnings.Len() == 0) != tc.supported {
				t.Errorf("supported = %t, firmware warnings = %q", tc.supported, warnings.String())
			}
			caps, err := d.Capabilities(t.Context())
			if err != nil || !caps.WLANs || !caps.Radios {
				t.Fatalf("basic inventory unavailable: %+v, %v", caps, err)
			}
			for name, enabled := range map[string]bool{
				"clients": caps.Clients, "survey": caps.Survey, "neighbors": caps.Neighbors,
				"scan": caps.Scan, "regulatory": caps.Regulatory, "wlan_write": caps.WLANWrite,
				"radio_write": caps.RadioWrite, "regulatory_write": caps.RegulatoryWrite,
				"change_set_write": caps.ChangeSetWrite, "ppsk": caps.PPSK, "credential_vlan": caps.CredentialVLAN,
				"client_disconnect": caps.ClientDisconnect, "saved key read": d.SupportsWLANPassphrase(),
			} {
				if enabled != tc.supported {
					t.Errorf("%s = %t, want %t", name, enabled, tc.supported)
				}
			}
		})
	}
}

func TestQualificationStopsOnWrongBoard(t *testing.T) {
	f := &wirelessFixtureRunner{t: t, outputs: map[string]string{
		"ubus call system board": strings.Replace(boardFixture, `"OpenWrt"`, `"OtherOS"`, 1),
	}}
	if _, err := qualify(context.Background(), f, false); err == nil || !f.closed {
		t.Fatalf("wrong firmware: err %v, closed %t", err, f.closed)
	}
}

func TestQualificationWarnsOnOlderOpenWrtAcrossBoards(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["ubus call system board"] = strings.NewReplacer(
		"GL.iNet GL-MT6000", "Other AP",
		"glinet,gl-mt6000", "fixture,ap",
		"25.12.6", "25.12.5",
	).Replace(boardFixture)
	var warnings bytes.Buffer
	ctx := firmware.WithWarningOutput(t.Context(), &warnings)
	device, err := qualify(ctx, f, false)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	if !strings.Contains(warnings.String(), "OpenWrt 25.12.5") ||
		!strings.Contains(warnings.String(), "upgrade to OpenWrt 25.12.6") {
		t.Fatalf("warning = %q", warnings.String())
	}
}

func TestQualificationSanitizesWirelessReadErrors(t *testing.T) {
	f := newReadFixture(t)
	f.failures = map[string]error{snapshotCommand: errors.New("fixture-passphrase-secret")}
	if _, err := qualify(context.Background(), f, false); err == nil || strings.Contains(err.Error(), "fixture-passphrase-secret") || !f.closed {
		t.Fatalf("unfiltered read error or unclosed session: err %v, closed %t", err, f.closed)
	}
}

func TestWLANsAggregateExactSSIDAndExposeDisagreements(t *testing.T) {
	f := newReadFixture(t)
	// Even if unexpected native data reaches the decoder, it must not reach the response.
	f.outputs[snapshotCommand] = strings.Replace(snapshotFixture, `"encryption":"psk-mixed"`,
		`"encryption":"psk-mixed","key":"fixture-passphrase-secret"`, 1)
	d := Device{session: f}
	wlans, err := d.WLANs(context.Background())
	if err != nil || len(wlans) != 3 {
		t.Fatalf("WLANs = %+v, %v", wlans, err)
	}
	mixed, offline, shared := wlans[0], wlans[1], wlans[2]
	if mixed.SSID != "Synthetic Mixed" || mixed.NativeSecurity != "psk-mixed" || mixed.Security != "" ||
		mixed.VLAN != nil || mixed.Inconsistent || len(mixed.Instances) != 1 ||
		mixed.Instances[0].BSSID != "02:00:5e:10:20:0d" || mixed.Instances[0].VLAN != nil {
		t.Fatalf("mixed WLAN = %+v", mixed)
	}
	if offline.SSID != "Synthetic Offline" || offline.Security != wireless.WPA3 ||
		len(offline.Instances) != 1 || offline.Instances[0].Interface != "" {
		t.Fatalf("offline WLAN = %+v", offline)
	}
	if shared.SSID != "Synthetic Shared" || shared.Security != "" || !shared.Inconsistent ||
		len(shared.Instances) != 3 || !reflect.DeepEqual(shared.Bands, []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}) {
		t.Fatalf("shared WLAN = %+v", shared)
	}
	out, err := json.Marshal(wlans)
	if err != nil || strings.Contains(string(out), "fixture-passphrase-secret") {
		t.Fatalf("read serialized a credential or failed: %v", err)
	}
}

func TestRadiosKeepConfiguredAndObservedSettingsSeparate(t *testing.T) {
	d := Device{session: newReadFixture(t)}
	radios, err := d.Radios(context.Background())
	if err != nil || len(radios) != 3 {
		t.Fatalf("radios = %+v, %v", radios, err)
	}
	radio := radios[0]
	if radio.ID != "radio_a" || radio.PHY != "phy0" || radio.MAC != "02:00:5e:10:20:01" ||
		radio.Config.Channel != "auto" || radio.Config.Width != "HE20" ||
		radio.Config.TxPowerDBm == nil || *radio.Config.TxPowerDBm != 16 ||
		radio.Channel == nil || *radio.Channel != 6 || radio.FrequencyMHz == nil || *radio.FrequencyMHz != 2437 ||
		radio.WidthMHz == nil || *radio.WidthMHz != 20 || radio.TxPowerDBm == nil || *radio.TxPowerDBm != 15 ||
		len(radio.Channels) != 1 || radio.Channels[0].Number != 6 || radio.Channels[0].FrequencyMHz != 2437 {
		t.Fatalf("first radio = %+v", radio)
	}
	offline := radios[2]
	if offline.Enabled == nil || *offline.Enabled || offline.Up == nil || *offline.Up ||
		offline.Channel != nil || offline.FrequencyMHz != nil || offline.TxPowerDBm != nil || offline.MAC != "" {
		t.Fatalf("offline radio = %+v", offline)
	}
	if radios[1].MAC != "" || len(radios[1].Channels) != 1 {
		t.Fatalf("unavailable permanent MAC should not hide channel options or use a BSSID: %+v", radios[1])
	}
}

func TestWLANsNormalizeStockOpenWrtSecurityAliases(t *testing.T) {
	f := newReadFixture(t)
	f.outputs[snapshotCommand] = `{"config":{
		"radio1":{"type":"wifi-device","band":"5g"},
		"one":{"type":"wifi-iface","device":"radio1","mode":"ap","ssid":"A","encryption":"psk3+gcmp"},
		"two":{"type":"wifi-iface","device":"radio1","mode":"ap","ssid":"B","encryption":"psk3-mixed+ccmp"},
		"three":{"type":"wifi-iface","device":"radio1","mode":"ap","ssid":"C","encryption":"psk2+ccmp+tkip"},
		"four":{"type":"wifi-iface","device":"radio1","mode":"ap","ssid":"D","encryption":"psk-mixed+ccmp"},
		"five":{"type":"wifi-iface","device":"radio1","mode":"ap","ssid":"E","encryption":"sae+unknown"}
	},"status":{}}`
	d := Device{session: f}
	wlans, err := d.WLANs(t.Context())
	if err != nil || len(wlans) != 5 {
		t.Fatalf("WLANs = %+v, %v", wlans, err)
	}
	want := []struct {
		security wireless.Security
		native   string
	}{
		{wireless.WPA3, "psk3+gcmp"},
		{wireless.Transition, "psk3-mixed+ccmp"},
		{wireless.WPA2, "psk2+ccmp+tkip"},
		{"", "psk-mixed+ccmp"},
		{"", "sae+unknown"},
	}
	for i, wlan := range wlans {
		if wlan.Security != want[i].security || wlan.NativeSecurity != want[i].native {
			t.Errorf("WLAN %s: security = %q / %q; want %q / %q",
				wlan.SSID, wlan.Security, wlan.NativeSecurity, want[i].security, want[i].native)
		}
	}
}

func TestRadiosQueryUnavailableChannelOptionsOncePerPHY(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["LC_ALL=C iw dev"] = strings.Replace(iwFixture, "phy#2", "phy#0", 1)
	f.failures = map[string]error{phyInfoCommand("phy0"): errors.New("fixture command unavailable")}
	d := Device{session: f}
	radios, err := d.Radios(context.Background())
	if err != nil || len(radios) != 3 || radios[0].Channels != nil || radios[1].Channels != nil {
		t.Fatalf("radio read without optional channels = %+v, %v", radios, err)
	}
	want := []string{snapshotCommand, "LC_ALL=C iw dev", phyInfoCommand("phy0")}
	if !reflect.DeepEqual(f.commands, want) {
		t.Errorf("expected a single optional read for shared phy0; got %d commands", len(f.commands))
	}
}

func TestRejectsRuntimeInterfaceThatCouldInjectShellSyntax(t *testing.T) {
	f := newReadFixture(t)
	f.outputs[snapshotCommand] = strings.Replace(snapshotFixture, `"ifname":"ap-a"`, `"ifname":"ap-a; false"`, 1)
	d := Device{session: f}
	if _, err := d.Clients(context.Background()); err == nil {
		t.Fatal("accepted invalid wireless interface")
	}
	if !reflect.DeepEqual(f.commands, []string{snapshotCommand}) {
		t.Fatalf("ran a native interface query after invalid ifname: %v", f.commands)
	}
}
