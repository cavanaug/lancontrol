package openwrt

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestProtectedWirelessCopyPPSKRoundTrip(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_FIXTURE_SYMMETRIC_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_FIXTURE_SYMMETRIC_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{42}, 64)))
	quotedKey, _ := json.Marshal(mutationFixtureKey)
	raw := `{"section":"` + fixtureBSS + `","ifname":"phy1-ap1","config":{"mode":"ap","ssid":"fixture's guest","encryption":"psk2","dynamic_vlan":2},"stations":[` +
		`{"section":"` + fixtureBSS + `_s1","config":{"iface":["` + fixtureBSS + `"],"mac":["00:00:00:00:00:00"],"key":` + string(quotedKey) + `,"vid":"50"}},` +
		`{"section":"` + fixtureBSS + `_s2","config":{"iface":["` + fixtureBSS + `"],"mac":["00:00:00:00:00:00"],"key":"` + secondFixtureKey + `","vid":"40"}}],"vlans":[` +
		`{"section":"` + fixtureBSS + `_v50","config":{"name":"v50","vid":"50","network":["guest"]}},` +
		`{"section":"` + fixtureBSS + `_v40","config":{"name":"v40","vid":"40","network":["iot"]}}]}`
	beforeNative, afterNative := nativeRunningFixture(), nativeRunningFixture(raw)
	// Native array order differs from both alphabetical section and VLAN order.
	sourceNative := strings.NewReplacer(fixtureBSS+"_s1", "source_station_omega",
		fixtureBSS+"_s2", "source_station_alpha", fixtureBSS, "source_bss",
		`"radio1"`, `"source_5g"`).Replace(afterNative)
	source := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), native: sourceNative}
	source.outputs[clientBootCommand] = mutationBootID
	original, err := qualify(t.Context(), source, false)
	if err != nil {
		t.Fatal(err)
	}
	destination, f := newMutationFixture(t)
	destination.bands = []wireless.Band{wireless.Band5GHz}
	f.config[0] = restoreFixtureRadioOptions(f.config[0])
	beforeNative, afterNative = restoreFixtureNative(t, beforeNative), restoreFixtureNative(t, afterNative)
	target := &backupDestinationFixture{
		mutationFixture: f,
		before:          runNativeWirelessProjection(t, runningConfigCommand, beforeNative),
		after:           runNativeWirelessProjection(t, runningConfigCommand, afterNative),
		nativeBefore:    beforeNative,
		nativeAfter:     afterNative,
	}
	destination.session = target
	cli := wificli.CLI{Connect: func(_ context.Context, target wificli.Target) (wireless.Backend, error) {
		if target.Host == "source" {
			return original, nil
		}
		return destination, nil
	}}
	qualifiedBackup := filepath.Join(dir, "wireless.cfg")
	invoke := func(args ...string) (string, string, int) {
		var out, stderr bytes.Buffer
		rc := cli.Run(t.Context(), args, strings.NewReader(""), &out, &stderr)
		return out.String(), stderr.String(), rc
	}
	if _, stderr, rc := invoke("command", "--host", "source", "copy", "running-config", "client:"+qualifiedBackup); rc != 0 {
		t.Fatalf("export failed: %s", stderr)
	}
	before, err := os.ReadFile(qualifiedBackup)
	if err != nil || bytes.Contains(before, []byte("fixture'PSK")) || bytes.Contains(before, []byte(secondFixtureKey)) || bytes.Count(before, []byte("ascii 7 siv-v1:")) != 2 {
		t.Fatal("protected export did not contain two ciphertexts without plaintext")
	}
	if !bytes.HasPrefix(before, []byte("! lancontrol wireless backup v3\n")) || bytes.Contains(before, []byte("source_")) || bytes.Contains(before, []byte(fixtureBSS)) ||
		!bytes.Contains(before, []byte("      key 1 vlan 50 set-key ascii 7 ")) ||
		!bytes.Contains(before, []byte("      key 2 vlan 40 set-key ascii 7 ")) {
		t.Fatal("export used native names or failed to number PPSKs in native order")
	}
	if _, stderr, rc := invoke("command", "--host", "source", "copy", "running-config", "client:"+qualifiedBackup); rc != 0 {
		t.Fatalf("repeat export failed: %s", stderr)
	}
	second, err := os.ReadFile(qualifiedBackup)
	if err != nil || !bytes.Equal(before, second) {
		t.Fatal("unchanged source produced a backup diff")
	}
	args := []string{"command", "--host", "destination", "copy", "client:" + qualifiedBackup, "running-config"}
	out, stderr, rc := invoke(append(slices.Clone(args), "--dry-run")...)
	if rc != 0 || !strings.Contains(out, "VLAN 40") || !strings.Contains(out, "VLAN 50") || f.writeCommand != "" {
		t.Fatalf("restore preview failed or wrote to the destination: %s", stderr)
	}
	target.nativeAtLock = strings.Replace(beforeNative, `"channel":"auto"`, `"channel":"149"`, 1)
	if _, stderr, rc = invoke(append(slices.Clone(args), "--apply")...); rc == 0 || !strings.Contains(stderr, "changed before commit") || f.writeCommand != "" {
		t.Fatal("restore failed to reject RF drift at the native write lock")
	}
	target.nativeAtLock = ""
	f.appliedFixture(restoreFixtureRadioOptions(splitVLANConfig()), splitVLANRuntime())
	f.runtimeKeys = []string{splitVLANStationFile}
	if _, stderr, rc = invoke(append(slices.Clone(args), "--apply")...); rc != 0 || f.writeCommand == "" {
		t.Fatalf("restore failed: %s", stderr)
	}
	for _, expected := range []wlanEdit{
		{Section: fixtureBSS + "_s1", Option: "key", Value: mutationFixtureKey},
		{Section: fixtureBSS + "_s1", Option: "vid", Value: "50"},
		{Section: fixtureBSS + "_s2", Option: "key", Value: secondFixtureKey},
		{Section: fixtureBSS + "_s2", Option: "vid", Value: "40"},
	} {
		if !slices.Contains(f.payload(), expected) {
			t.Fatalf("missing independently verified credential edit: %s.%s", expected.Section, expected.Option)
		}
	}
	f.writeCommand = ""
	out, stderr, rc = invoke(append(slices.Clone(args), "--apply")...)
	if rc != 0 || !strings.Contains(out, "unchanged:") || f.writeCommand != "" {
		t.Fatalf("idempotent reapply failed or wrote changes: %s", stderr)
	}
}

type backupDestinationFixture struct {
	*mutationFixture
	before, after                           string
	private                                 string
	nativeBefore, nativeAfter, nativeAtLock string
	vlanBefore, vlanAfter, vlanAtLock       string
	kernelAfter                             string
	lastSaved                               string
	written                                 bool
}

func restoreFixtureRadioOptions(config string) string {
	return strings.Replace(config, `"band":"5g"`, `"band":"5g","channel":"auto","country":"US"`, 1)
}

func restoreFixtureNative(t *testing.T, raw string) string {
	t.Helper()
	var status map[string]map[string]any
	if json.Unmarshal([]byte(raw), &status) != nil {
		t.Fatal("invalid native wireless fixture")
	}
	radio := status["radio1"]
	radio["autostart"] = true
	config := radio["config"].(map[string]any)
	delete(config, "key") // The display-only fixture puts a canary on its radio.
	config["type"] = "mac80211"
	for _, row := range radio["interfaces"].([]any) {
		config := row.(map[string]any)["config"].(map[string]any)
		config["device"], config["radios"] = "radio1", []int{}
		for _, vlan := range row.(map[string]any)["vlans"].([]any) {
			vlan.(map[string]any)["config"].(map[string]any)["iface"] = []string{fixtureBSS}
		}
	}
	status["radio0"] = map[string]any{"autostart": true, "up": true, "pending": false, "disabled": false, "retry_setup_failed": false,
		"config": map[string]any{"type": "mac80211", "band": "2g"}, "interfaces": []any{}}
	body, err := json.Marshal(status)
	if err != nil {
		t.Fatal("could not encode native wireless fixture")
	}
	return string(body)
}

func TestOpenWrtRestoreRejectsSavedLoadedDrift(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	key, _ := json.Marshal(mutationFixtureKey)
	shared := `{"section":"` + fixtureBSS + `","ifname":"phy1-ap1","config":{"mode":"ap","ssid":"fixture's guest",` +
		`"encryption":"psk2","network":["guest"],"key":` + string(key) + `},"stations":[],"vlans":[]}`
	for _, tt := range []struct {
		name, saved, runtime, loaded string
	}{
		{"RF drift before WLAN create", strings.Replace(restoreFixtureRadioOptions(mutationConfig(wifiFixtureRadios, networkFixture)), `"channel":"auto"`, `"channel":"149"`, 1), wifiFixtureRuntime, nativeRunningFixture()},
		{"shared key drift before reported no-op", restoreFixtureRadioOptions(fixtureManagedConfig(mutationFixtureKey, "guest")), fixtureManagedRuntime("guest"), nativeRunningFixture(strings.Replace(shared, string(key), `"different-loaded-fixture-key"`, 1))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, f := newMutationFixture(t)
			d.bands = []wireless.Band{wireless.Band5GHz}
			f.config, f.runtime = []string{tt.saved}, []string{tt.runtime}
			source := nativeRunningFixture(shared)
			target := &backupDestinationFixture{mutationFixture: f,
				before:  runNativeWirelessProjection(t, runningConfigCommand, source),
				private: runNativeWirelessProjection(t, runningConfigPrivateCommand, source),
			}
			d.session = target
			cli := wificli.CLI{Connect: func(context.Context, wificli.Target) (wireless.Backend, error) { return d, nil }}
			run := func(words ...string) (string, string, int) {
				var out, stderr bytes.Buffer
				rc := cli.Run(t.Context(), append([]string{"command", "--host", "fixture"}, words...), strings.NewReader(""), &out, &stderr)
				return out.String(), stderr.String(), rc
			}
			path := filepath.Join(dir, "restore.cfg")
			if _, _, rc := run("copy", "running-config", "client:"+path); rc != 0 {
				t.Fatal("could not export the source fixture")
			}
			target.nativeBefore = restoreFixtureNative(t, tt.loaded)
			target.before = runNativeWirelessProjection(t, runningConfigCommand, target.nativeBefore)
			target.private = runNativeWirelessProjection(t, runningConfigPrivateCommand, target.nativeBefore)
			for _, flag := range []string{"--dry-run", "--apply"} {
				out, stderr, rc := run("copy", "client:"+path, "running-config", flag)
				if rc == 0 || !strings.Contains(stderr, "saved and loaded wireless configuration") || f.writeCommand != "" ||
					strings.Contains(out+stderr, mutationFixtureKey) || strings.Contains(out+stderr, "different-loaded-fixture-key") {
					t.Fatalf("%s did not reject saved/loaded drift before writing (exit %d, write %t)", flag, rc, f.writeCommand != "")
				}
			}
		})
	}
}

func TestOpenWrtRestoreRejectsComparisonWLANDriftBeforeNativePreview(t *testing.T) {
	const open = `{"section":"comparison_bss","ifname":"phy1-ap2","config":{"mode":"ap","ssid":"Comparison WLAN","encryption":"none"},"stations":[],"vlans":[]}`
	const current = `"comparison_bss":{".type":"wifi-iface",".anonymous":false,"device":"radio1","mode":"ap","ssid":"Renamed WLAN","encryption":"none"}`
	key, _ := json.Marshal(mutationFixtureKey)
	shared := `{"section":"` + fixtureBSS + `","ifname":"phy1-ap1","config":{"mode":"ap","ssid":"fixture's guest",` +
		`"encryption":"psk2","network":["guest"],"key":` + string(key) + `},"stations":[],"vlans":[]}`
	d, f := newMutationFixture(t)
	d.bands = []wireless.Band{wireless.Band5GHz}
	f.config[0] = restoreFixtureRadioOptions(mutationConfig(wifiFixtureRadios+","+current, networkFixture))
	// Save and netifd agree on the renamed WLAN by the time the native
	// preview starts; the earlier CLI comparison saw the original name.
	target := &backupDestinationFixture{mutationFixture: f,
		before:       runNativeWirelessProjection(t, runningConfigCommand, restoreFixtureNative(t, nativeRunningFixture(open))),
		private:      runNativeWirelessProjection(t, runningConfigPrivateCommand, restoreFixtureNative(t, nativeRunningFixture(open, shared))),
		nativeBefore: restoreFixtureNative(t, nativeRunningFixture(strings.Replace(open, "Comparison WLAN", "Renamed WLAN", 1))),
	}
	d.session = target
	path, run := openWrtRestoreCLI(t, d)
	if _, _, rc := run("copy", "running-config", "client:"+path); rc != 0 {
		t.Fatal("could not export the source fixture")
	}
	target.private = runNativeWirelessProjection(t, runningConfigBackupCommand, restoreFixtureNative(t, nativeRunningFixture(open)))
	for _, flag := range []string{"--dry-run", "--apply"} {
		out, stderr, rc := run("copy", "client:"+path, "running-config", flag)
		if rc == 0 || !strings.Contains(stderr, "preview is stale") || f.writeCommand != "" || strings.Contains(out+stderr, "fixture'PSK") {
			t.Fatalf("%s did not reject comparison-only WLAN drift (exit %d, write %t)", flag, rc, f.writeCommand != "")
		}
	}
}

func TestOpenWrtRadioOnlyRestoreVerifiesSavedLoadedParity(t *testing.T) {
	d, f := newMutationFixture(t)
	d.bands = []wireless.Band{wireless.Band5GHz}
	saved := restoreFixtureRadioOptions(f.config[0])
	f.config[0] = saved
	native := restoreFixtureNative(t, nativeRunningFixture())
	target := &backupDestinationFixture{mutationFixture: f,
		before:       runNativeWirelessProjection(t, runningConfigCommand, native),
		private:      runNativeWirelessProjection(t, runningConfigPrivateCommand, native),
		nativeBefore: native,
	}
	d.session = target
	path, run := openWrtRestoreCLI(t, d)
	if _, _, rc := run("copy", "running-config", "client:"+path); rc != 0 {
		t.Fatal("could not export the radio-only fixture")
	}
	if out, _, rc := run("copy", "client:"+path, "running-config", "--apply"); rc != 0 || !strings.Contains(out, "No WLAN changes") || f.writeCommand != "" {
		t.Fatal("matching radio-only restore did not report a write-free no-op")
	}
	f.config[0] = strings.Replace(saved, `"channel":"auto"`, `"channel":"149"`, 1)
	for _, flag := range []string{"--dry-run", "--apply"} {
		out, stderr, rc := run("copy", "client:"+path, "running-config", flag)
		if rc == 0 || !strings.Contains(stderr, "saved and loaded wireless configuration") || strings.Contains(out, "No WLAN changes") || f.writeCommand != "" {
			t.Fatalf("%s did not reject a radio-only restore with saved/loaded drift (exit %d, write %t)", flag, rc, f.writeCommand != "")
		}
	}
}

func TestOpenWrtRestoreGuardsComparisonWLANVLAN(t *testing.T) {
	const open = `{"section":"comparison_bss","ifname":"phy1-ap2","config":{"mode":"ap","ssid":"Comparison WLAN","encryption":"none","network":["guest"]},"stations":[],"vlans":[]}`
	const savedOpen = `,"comparison_bss":{".type":"wifi-iface",".anonymous":false,"device":"radio1","mode":"ap","ssid":"Comparison WLAN","encryption":"none","network":"guest"}`
	const vlans = "br-lan.50 | 50 | br-lan\nbr-lan.40 | 40 | br-lan" + vlanObservationSeparator +
		`{"interface":[{"interface":"guest","device":"br-lan.50","up":true},{"interface":"iot","device":"br-lan.40","up":true}]}`
	drift := strings.Replace(vlans, `"device":"br-lan.50","up":true`, `"device":"br-lan.50","up":false`, 1)
	key, _ := json.Marshal(mutationFixtureKey)
	shared := `{"section":"` + fixtureBSS + `","ifname":"phy1-ap1","config":{"mode":"ap","ssid":"fixture's guest",` +
		`"encryption":"psk2","network":["iot"],"key":` + string(key) + `},"stations":[],"vlans":[]}`
	for _, phase := range []string{"unchanged", "locked guard", "readback"} {
		t.Run(phase, func(t *testing.T) {
			d, f := newMutationFixture(t)
			d.bands = []wireless.Band{wireless.Band5GHz}
			f.config[0] = restoreFixtureRadioOptions(mutationConfig(wifiFixtureRadios+savedOpen, networkFixture))
			after := strings.Replace(fixtureManagedConfig(mutationFixtureKey, "iot"), `},"network":`, savedOpen+`},"network":`, 1)
			f.appliedFixture(restoreFixtureRadioOptions(after), fixtureManagedRuntime("iot"))
			beforeNative := restoreFixtureNative(t, nativeRunningFixture(open))
			afterNative := restoreFixtureNative(t, nativeRunningFixture(open, shared))
			target := &backupDestinationFixture{mutationFixture: f,
				before:       runNativeWirelessProjection(t, runningConfigCommand, beforeNative),
				private:      runNativeWirelessProjection(t, runningConfigPrivateCommand, afterNative),
				nativeBefore: beforeNative, nativeAfter: afterNative, vlanBefore: vlans,
			}
			d.session = target
			path, run := openWrtRestoreCLI(t, d)
			if _, _, rc := run("copy", "running-config", "client:"+path); rc != 0 {
				t.Fatal("could not export the source fixture")
			}
			target.private = ""
			if body, err := os.ReadFile(path); err != nil || !bytes.Contains(body, []byte(`wlan "Comparison WLAN"`)) || !bytes.Contains(body, []byte("   vlan 50\n")) {
				t.Fatal("the backup did not preserve the comparison-only WLAN and its VLAN")
			}
			switch phase {
			case "unchanged":
				target.vlanAtLock = vlans
			case "locked guard":
				target.vlanAtLock = drift
			case "readback":
				target.vlanAfter = drift
			}
			out, stderr, rc := run("copy", "client:"+path, "running-config", "--apply")
			if phase == "unchanged" {
				if rc != 0 || f.writeCommand == "" {
					t.Fatalf("unchanged comparison VLAN blocked the targeted write (exit %d)", rc)
				}
				return
			}
			want := "changed before commit"
			if phase == "readback" {
				want = "running WLAN status could not be verified"
			}
			if rc == 0 || !strings.Contains(stderr, want) || (f.writeCommand != "") != (phase == "readback") || strings.Contains(out+stderr, "fixture'PSK") {
				t.Fatalf("comparison WLAN VLAN drift was not rejected in %s (exit %d, write %t)", phase, rc, f.writeCommand != "")
			}
		})
	}
}

func TestOpenWrtNoOpRestoreVerifiesNativeWLANVLAN(t *testing.T) {
	d, target := nativeWLANBackupFixture(t, "psk2", "psk2", "guest", "guest")
	path, run := openWrtRestoreCLI(t, d)
	if _, _, rc := run("copy", "running-config", "client:"+path); rc != 0 {
		t.Fatal("could not export the native WLAN fixture")
	}
	for _, flag := range []string{"--dry-run", "--apply"} {
		if out, stderr, rc := run("copy", "client:"+path, "running-config", flag); rc != 0 || !strings.Contains(out, "unchanged:") || target.writeCommand != "" {
			t.Fatalf("%s did not report a write-free no-op with a live attachment: %s", flag, stderr)
		}
	}
	// Netifd still names the expected attachment, but the kernel no longer
	// has the configured tagged uplink for that VLAN.
	target.kernel = `[["br-lan",[[50,0,null]]]]`
	for _, flag := range []string{"--dry-run", "--apply"} {
		if _, stderr, rc := run("copy", "client:"+path, "running-config", flag); rc == 0 || !strings.Contains(stderr, "bridge and wired port membership") || target.writeCommand != "" {
			t.Errorf("%s accepted the missing live bridge membership (exit %d, write %t)", flag, rc, target.writeCommand != "")
		}
	}
	// Neither the earlier running comparison nor the locked parity probe
	// sees the requested VLAN, even though the targeted attachment probe did.
	target.kernel = `[["br-lan",[[50,0,null]]],["lan1",[[50,0,null]]]]`
	target.vlanBefore = strings.Replace(target.vlanBefore, `"device":"br-lan.50","up":true`, `"device":"br-lan.50","up":false`, 1)
	for _, flag := range []string{"--dry-run", "--apply"} {
		if _, stderr, rc := run("copy", "client:"+path, "running-config", flag); rc == 0 || !strings.Contains(stderr, "live WLAN VLAN") || target.writeCommand != "" {
			t.Errorf("%s accepted a VLAN missing from the live WLAN projection (exit %d, write %t)", flag, rc, target.writeCommand != "")
		}
	}
}

func TestOpenWrtRestoreDoesNotExportUnrelatedDestinationCipher(t *testing.T) {
	d, f := nativeWLANBackupFixture(t, "psk2", "sae", "guest", "guest")
	path, run := openWrtRestoreCLI(t, d)
	if _, stderr, rc := run("copy", "running-config", "client:"+path); rc != 0 {
		t.Fatalf("could not export the source fixture: %s", stderr)
	}
	f.private = ""
	// A destination-only WLAN uses an explicit cipher. It remains in both
	// saved and loaded state for the restore's whole-device parity guard.
	const other = `{"section":"other_bss","ifname":"phy1-ap3","config":{"device":"radio1","radios":[],"mode":"ap","ssid":"Other WLAN","encryption":"psk2+ccmp+tkip","network":["guest"],"key":"unrelated-fixture-key"},"stations":[],"vlans":[]}`
	const saved = `,"other_bss":{".type":"wifi-iface",".anonymous":false,"device":"radio1","mode":"ap","ssid":"Other WLAN","encryption":"psk2+ccmp+tkip","network":"guest","key":"unrelated-fixture-key"}`
	for i, body := range f.config {
		f.config[i] = strings.Replace(body, `},"network":`, saved+`},"network":`, 1)
	}
	for _, native := range []*string{&f.nativeBefore, &f.nativeAfter} {
		var status map[string]map[string]any
		var bss map[string]any
		if json.Unmarshal([]byte(*native), &status) != nil || json.Unmarshal([]byte(other), &bss) != nil {
			t.Fatal("invalid restore fixture")
		}
		radio := status["radio1"]
		radio["interfaces"] = append(radio["interfaces"].([]any), bss)
		body, err := json.Marshal(status)
		if err != nil {
			t.Fatal(err)
		}
		*native = string(body)
	}
	f.before = runNativeWirelessProjection(t, runningConfigCommand, f.nativeBefore)
	f.after = runNativeWirelessProjection(t, runningConfigCommand, f.nativeAfter)
	if out, stderr, rc := run("copy", "client:"+path, "running-config", "--dry-run"); rc != 0 || !strings.Contains(out, "planned:") || f.writeCommand != "" {
		t.Fatalf("destination-only cipher blocked preview (exit %d): %s", rc, stderr)
	}
	// The fixture consumes one saved/loaded sample for each planning read.
	// The separate dry-run did not advance the actual destination state.
	f.config = append([]string{f.config[0]}, f.config...)
	f.runtime = append([]string{f.runtime[0]}, f.runtime...)
	if out, stderr, rc := run("copy", "client:"+path, "running-config", "--apply"); rc != 0 || !strings.Contains(out, "Wireless backup merged") {
		t.Fatalf("destination-only cipher blocked apply (exit %d): %s", rc, stderr)
	}
	if !slices.Equal(f.payload(), []wlanEdit{{Section: "restore_bss", Option: "encryption", Value: "sae", SSID: "Fixture native WLAN", Radio: "radio1"}}) {
		t.Fatal("restore changed an unrelated WLAN or failed to restore the intended one")
	}
	f.writeCommand = ""
	if out, stderr, rc := run("copy", "client:"+path, "running-config", "--apply"); rc != 0 || !strings.Contains(out, "unchanged:") || f.writeCommand != "" {
		t.Fatalf("reapply was not a write-free no-op (exit %d): %s", rc, stderr)
	}
}

func TestOpenWrtNoOpRestoreRechecksNativeWLANVLANAtCommit(t *testing.T) {
	d, target := nativeWLANBackupFixture(t, "psk2", "psk2", "guest", "guest")
	current, err := d.RunningConfigForBackup(t.Context())
	if err != nil || len(current.WLANs) != 1 || current.WLANs[0].VLAN == nil || len(current.WLANs[0].Credentials) != 1 {
		t.Fatal("could not read the native WLAN fixture for backup")
	}
	wlan := current.WLANs[0]
	ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: wireless.Mutation{
		Version: 1, Operation: wireless.UpdateWLAN, SSID: wlan.SSID, WLAN: &wireless.WLAN{
			SSID: wlan.SSID, Security: wlan.Security, VLAN: wlan.VLAN, Bands: []wireless.Band{wireless.Band5GHz},
			Credentials: []wireless.Credential{{Passphrase: wlan.Credentials[0].Passphrase}},
		},
	}}}
	preview, err := d.PreviewConfigRestore(t.Context(), ops, current)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "unchanged" {
		t.Fatal("could not preview a matching, live native WLAN")
	}
	target.kernel = `[["br-lan",[[50,0,null]]]]`
	result, err := d.CommitConfigRestore(t.Context(), ops, &preview)
	assertMutationCode(t, err, "conflict")
	if result.Attempted || target.writeCommand != "" {
		t.Fatal("no-op restore reached the writer after VLAN drift")
	}
}

func TestOpenWrtRestoreReadsBackRequestedNativeWLANVLAN(t *testing.T) {
	for _, tc := range []struct{ binding, desired string }{{"unchanged", "guest"}, {"reassigned", "iot"}} {
		t.Run(tc.binding, func(t *testing.T) {
			for _, phase := range []string{"verified", "netifd readback drift", "kernel readback drift"} {
				t.Run(phase, func(t *testing.T) {
					d, target := nativeWLANBackupFixture(t, "psk2", "sae", "guest", tc.desired)
					path, run := openWrtRestoreCLI(t, d)
					if _, _, rc := run("copy", "running-config", "client:"+path); rc != 0 {
						t.Fatal("could not export the native WLAN fixture")
					}
					target.private = ""
					switch phase {
					case "netifd readback drift":
						// The independent dump no longer shows the target VLAN
						// despite the expected saved UCI and loaded BSS option.
						active := `"interface":"` + tc.desired + `","device":"`
						target.vlanAfter = strings.Replace(target.vlanBefore, active, `"interface":"missing","device":"`, 1)
					case "kernel readback drift":
						target.kernelAfter = `[["br-lan",[[40,0,null],[50,0,null]]]]`
					}
					out, stderr, rc := run("copy", "client:"+path, "running-config", "--apply")
					if target.writeCommand == "" {
						t.Fatalf("restore never reached the native writer: %s", stderr)
					}
					if phase == "verified" {
						if rc != 0 || !strings.Contains(out, "Wireless backup merged") {
							t.Fatalf("restore with a live attachment did not verify: %s", stderr)
						}
						wantEdits := []wlanEdit{{Section: "restore_bss", Option: "encryption", Value: "sae", SSID: "Fixture native WLAN", Radio: "radio1"}}
						if tc.binding == "reassigned" {
							wantEdits = append(wantEdits, wlanEdit{Section: "restore_bss", Option: "network", Value: tc.desired, SSID: "Fixture native WLAN", Radio: "radio1"})
						}
						if !slices.Equal(target.payload(), wantEdits) {
							t.Fatal("restore did not write only the intended native settings")
						}
						target.writeCommand = ""
						if out, stderr, rc := run("copy", "client:"+path, "running-config", "--apply"); rc != 0 || !strings.Contains(out, "unchanged:") || target.writeCommand != "" {
							t.Fatalf("restore reapply did not verify without writing: %s", stderr)
						}
					} else if rc == 0 || !strings.Contains(stderr, "running WLAN status could not be verified") || strings.Contains(out, "Wireless backup merged") {
						t.Errorf("restore claimed verification without the requested live VLAN (exit %d)", rc)
					}
				})
			}
		})
	}
}

func nativeWLANBackupFixture(t *testing.T, beforeEncryption, afterEncryption, beforeNetwork, afterNetwork string) (*Device, *backupDestinationFixture) {
	t.Helper()
	d, f := newMutationFixture(t)
	d.bands = []wireless.Band{wireless.Band5GHz}
	const ssid = "Fixture native WLAN"
	key, _ := json.Marshal(mutationFixtureKey)
	const bss = `"restore_bss"`
	makeState := func(encryption, network string) (saved, runtime, native string) {
		shared := `"mode":"ap","ssid":"` + ssid + `","encryption":"` + encryption + `","network":["` + network + `"]`
		bssRuntime := `"section":` + bss + `,"ifname":"phy1-ap2"`
		saved = restoreFixtureRadioOptions(mutationConfig(wifiFixtureRadios+`,`+bss+`:{".type":"wifi-iface",".anonymous":false,"device":"radio1",`+shared+`,"key":`+string(key)+`}`, networkFixture))
		radio0, radio1, _ := strings.Cut(wifiFixtureRuntime, `"radio1":`)
		runtime = radio0 + `"radio1":` + strings.Replace(radio1, `"interfaces":[]`, `"interfaces":[{`+bssRuntime+`,`+shared+`}]`, 1)
		native = restoreFixtureNative(t, nativeRunningFixture(`{`+bssRuntime+`,"config":{`+shared+`,"key":`+string(key)+`},"stations":[],"vlans":[]}`))
		return
	}
	beforeSaved, beforeRuntime, beforeNative := makeState(beforeEncryption, beforeNetwork)
	afterSaved, afterRuntime, afterNative := makeState(afterEncryption, afterNetwork)
	f.config[0], f.runtime[0] = beforeSaved, beforeRuntime
	if beforeSaved != afterSaved {
		f.appliedFixture(afterSaved, afterRuntime)
	}
	target := &backupDestinationFixture{mutationFixture: f,
		before:       runNativeWirelessProjection(t, runningConfigCommand, beforeNative),
		after:        runNativeWirelessProjection(t, runningConfigCommand, afterNative),
		private:      runNativeWirelessProjection(t, runningConfigPrivateCommand, afterNative),
		nativeBefore: beforeNative, nativeAfter: afterNative,
		vlanBefore: "br-lan.50 | 50 | br-lan\nbr-lan.40 | 40 | br-lan" + vlanObservationSeparator +
			`{"interface":[{"interface":"guest","device":"br-lan.50","up":true},{"interface":"iot","device":"br-lan.40","up":true}]}`,
	}
	d.session = target
	return d, target
}

func openWrtRestoreCLI(t *testing.T, d *Device) (string, func(...string) (string, string, int)) {
	t.Helper()
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	cli := wificli.CLI{Connect: func(context.Context, wificli.Target) (wireless.Backend, error) { return d, nil }}
	return filepath.Join(dir, "restore.cfg"), func(words ...string) (string, string, int) {
		var out, stderr bytes.Buffer
		rc := cli.Run(t.Context(), append([]string{"command", "--host", "fixture"}, words...), strings.NewReader(""), &out, &stderr)
		return out.String(), stderr.String(), rc
	}
}

func TestRunningConfigDisplaysLegacyMixedPSKWithoutClaimingRestore(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_FIXTURE_SYMMETRIC_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_FIXTURE_SYMMETRIC_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{42}, 64)))
	bss := strings.NewReplacer(`"section":"shared_bss"`, `"section":"default_radio0"`, `"encryption":"psk2"`, `"encryption":"psk-mixed"`).Replace(nativeRunningShared)
	native := strings.NewReplacer(`"radio1"`, `"radio0"`, `"band":"5g"`, `"band":"2g"`).Replace(nativeRunningFixture(bss))
	f := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), native: native}
	f.outputs[clientBootCommand] = mutationBootID
	f.outputs[runningConfigCommand] = runNativeWirelessProjection(t, runningConfigCommand, native)
	if strings.Contains(f.outputs[runningConfigCommand], "synthetic-canary") {
		t.Fatal("sanitized projection leaked a passphrase")
	}
	d, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	cli := wificli.CLI{Connect: func(context.Context, wificli.Target) (wireless.Backend, error) { return d, nil }}
	run := func(words ...string) (string, string, int) {
		var out, stderr bytes.Buffer
		rc := cli.Run(t.Context(), append([]string{"command", "--host", "fixture"}, words...), strings.NewReader(""), &out, &stderr)
		return out.String(), stderr.String(), rc
	}
	out, diagnostic, rc := run("show", "running-config")
	if rc != 0 || !strings.Contains(out, "   security psk-mixed\n") || !strings.Contains(out, "ascii 7 siv-v1:") ||
		strings.Contains(out, "wpa2-wpa3-personal") || strings.Contains(out, "synthetic-canary") {
		t.Fatalf("credential display did not preserve the actual security mode: %s", diagnostic)
	}
	out, diagnostic, rc = run("show", "running-config", "sanitized")
	if rc != 0 || !strings.Contains(out, "   security psk-mixed\n") || !strings.Contains(out, "set-key <redacted>") ||
		strings.Contains(out, "synthetic-canary") || f.transfers != 1 {
		t.Fatalf("sanitized configuration did not preserve the mode without retrieving the key: %s", diagnostic)
	}
	path := filepath.Join(dir, "restore.cfg")
	_, diagnostic, rc = run("copy", "running-config", "client:"+path)
	if rc != 1 || !strings.Contains(diagnostic, "psk-mixed") || !strings.Contains(diagnostic, "default_radio0") {
		t.Fatalf("copy did not report the unsupported restore scope: %s", diagnostic)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("copy wrote a file despite an unrestorable WLAN")
	}
}

func TestOpenWrtCopyRejectsExplicitCipherWithoutChangingRunningReads(t *testing.T) {
	for _, tc := range []struct{ name, bss, id, ssid string }{
		{"shared layered cipher", strings.Replace(nativeRunningShared, `"psk2"`, `"psk2+ccmp+tkip"`, 1), "shared_bss", "Guest"},
		{"PPSK single cipher", strings.Replace(nativeRunningPPSK, `"psk2"`, `"psk2+tkip"`, 1), "private_bss", "Private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native := nativeRunningFixture(tc.bss)
			f := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), native: native}
			f.outputs[clientBootCommand] = mutationBootID
			f.outputs[runningConfigCommand] = runNativeWirelessProjection(t, runningConfigCommand, native)
			f.outputs[vlanObservationCommand] = "br-lan.50 | 50 | br-lan" + vlanObservationSeparator +
				`{"interface":[{"interface":"guest","device":"br-lan.50","up":true}]}`
			d, err := qualify(t.Context(), f, false)
			if err != nil {
				t.Fatal(err)
			}
			path, run := openWrtRestoreCLI(t, d)
			if out, _, rc := run("show", "running-config", "sanitized"); rc != 0 || !strings.Contains(out, "security wpa akm psk") || strings.Contains(out, "synthetic-canary") || f.transfers != 0 {
				t.Fatal("sanitized display stopped projecting the existing WPA2 policy")
			}
			for _, read := range []func(context.Context) (wireless.RunningConfig, error){d.RunningConfigWithSecrets, func(ctx context.Context) (wireless.RunningConfig, error) {
				return d.RunningWLANConfigWithSecrets(ctx, tc.ssid)
			}} {
				config, err := read(t.Context())
				if err != nil || len(config.WLANs) != 1 || config.WLANs[0].Security != wireless.WPA2 || len(config.WLANs[0].Credentials) == 0 {
					t.Fatal("private running read stopped projecting the existing WPA2 policy")
				}
			}
			for _, mode := range []string{"plaintext", "protected"} {
				t.Run(mode, func(t *testing.T) {
					if mode == "protected" {
						client := filepath.Join(t.TempDir(), "client.yaml")
						if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_FIXTURE_SYMMETRIC_KEY\nbackup_key: fixture\n"), 0600); err != nil {
							t.Fatal(err)
						}
						t.Setenv("LANCONTROL_CONFIG", client)
						t.Setenv("LANCTL_FIXTURE_SYMMETRIC_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{42}, 64)))
					}
					newPath := path + "." + mode
					existingPath := newPath + ".existing"
					const sentinel = "existing backup must survive"
					if err := os.WriteFile(existingPath, []byte(sentinel), 0600); err != nil {
						t.Fatal(err)
					}
					for _, dest := range []string{newPath, existingPath} {
						if out, stderr, rc := run("copy", "running-config", "client:"+dest); rc == 0 || !strings.Contains(stderr, "explicit cipher") || !strings.Contains(stderr, tc.id) || strings.Contains(out+stderr, "synthetic-canary") || f.sentKeys {
							t.Errorf("%s copy did not reject the unrepresentable cipher safely (exit %d)", mode, rc)
						}
					}
					if _, err := os.Stat(newPath); !os.IsNotExist(err) {
						t.Error("rejected copy created a new backup")
					}
					if body, err := os.ReadFile(existingPath); err != nil || string(body) != sentinel {
						t.Error("rejected copy replaced the existing backup")
					}
				})
			}
			// Even a reply from the less restrictive private projection
			// must not be accepted by the backup decoder.
			f.reply = runNativeWirelessProjection(t, runningConfigPrivateCommand, native)
			f.native = ""
			backup, err := d.RunningConfigForBackup(t.Context())
			assertMutationCode(t, err, "unsupported")
			if len(backup.WLANs) != 0 || !strings.Contains(err.Error(), "explicit cipher") {
				t.Fatal("backup decoder accepted a private reply with an explicit cipher")
			}
		})
	}
}

func (f *backupDestinationFixture) Command(ctx context.Context, label, command string) (string, error) {
	if label == "Read bridge VLANs" && f.written && f.kernelAfter != "" {
		return f.kernelAfter, nil
	}
	if label == "Read WLAN config" {
		out, err := f.mutationFixture.Command(ctx, label, command)
		f.lastSaved = out
		return out, err
	}
	if label == "Check WLAN reload state" {
		native := f.nativeBefore
		if f.written {
			native = f.nativeAfter
		}
		baseline := f.lastSaved
		if baseline == "" {
			baseline = f.config[0] // No WLAN mutation baseline for a comparison-only file.
		}
		header, saved, _ := strings.Cut(baseline, "\n")
		probe := strings.ReplaceAll(command, wlanPendingCheck, ":")
		probe = strings.ReplaceAll(probe, wlanBaselineCommand, "printf '%s' '"+header+"'")
		out := runNativeWirelessProjectionWithVLANs(f.t, probe, native, saved, f.vlanObservation())
		if strings.Contains(out, mutationFixtureKey) || strings.Contains(out, secondFixtureKey) || strings.Contains(out, "different-loaded-fixture-key") {
			f.t.Fatal("reload guard emitted private credentials")
		}
		return out, nil
	}
	if label == "Read boot ID" {
		return mutationBootID, nil
	}
	if label == "Read WLAN VLANs" {
		return f.vlanObservation(), nil
	}
	if label == "Read running WLAN config" {
		if f.written {
			return f.after, nil
		}
		return f.before, nil
	}
	return f.mutationFixture.Command(ctx, label, command)
}

func (f *backupDestinationFixture) vlanObservation() string {
	if f.written && f.vlanAfter != "" {
		return f.vlanAfter
	}
	if f.vlanBefore != "" {
		return f.vlanBefore
	}
	return "br-lan.50 | 50 | br-lan" + vlanObservationSeparator + `{"interface":[{"interface":"guest","device":"br-lan.50","up":true}]}`
}

func (f *backupDestinationFixture) Transfer(_ context.Context, _, _, script string, _ io.Reader, out io.Writer) error {
	reply := f.private
	if reply == "" {
		native := f.nativeBefore
		if f.written {
			native = f.nativeAfter
		}
		reply = runNativeWirelessProjection(f.t, script, native)
	}
	_, err := io.WriteString(out, reply)
	return err
}

func (f *backupDestinationFixture) RunTransaction(ctx context.Context, label, boot, command string, verify func(context.Context, string)) (string, error) {
	if f.nativeAtLock != "" || f.vlanAtLock != "" {
		beforeStage, _, present := strings.Cut(command, "guard || { report stale; exit 0; }")
		if !present || !strings.Contains(beforeStage, transactionStart) || !strings.Contains(beforeStage, restoreParityProbe) ||
			strings.Count(command, "guard || { report stale; exit 0; }") != 2 {
			f.t.Fatal("restore parity is not a guard before both staging and committing under the shared lock")
		}
		_, projection, _ := strings.Cut(beforeStage, "  projection=$(")
		projection, _, _ = strings.Cut(projection, `  [ "$(read_baseline)" = "$baseline" ]`)
		if projection == "" {
			f.t.Fatal("missing locked restore projection check")
		}
		_, saved, _ := strings.Cut(f.lastSaved, "\n")
		native := f.nativeAtLock
		if native == "" {
			native = f.nativeBefore
		}
		probe := "check() {\n  projection=$(" + projection + "}\ncheck \"$1\" \"$2\" || printf stale"
		vlans := f.vlanAtLock
		if vlans == "" {
			vlans = f.vlanObservation()
		}
		if out := runNativeWirelessProjectionWithVLANs(f.t, probe, native, saved, vlans); out == "stale" {
			return "stale", nil
		} else if out != "" {
			f.t.Fatal("unexpected native output from the locked guard")
		}
	}
	return f.mutationFixture.RunTransaction(ctx, label, boot, command, func(ctx context.Context, status string) {
		f.written = f.written || status == "committed"
		verify(ctx, status)
	})
}
