package omada

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const fixtureDir = "testdata/eap773-v2"

func TestReplayReadResultsCannotModifyTheLoadedCapture(t *testing.T) {
	dir := copyFixture(t, "", "")
	backend, err := OpenReplay(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	// Re-reading a replay uses the loaded capture, not mutable files.
	for _, sample := range []string{wlanSample, radioSample} {
		if err := os.Remove(filepath.Join(dir, sample)); err != nil {
			t.Fatal(err)
		}
	}
	wlan := backend.(wireless.WLANReader)
	radio := backend.(wireless.RadioReader)
	first, err := wlan.WLANs(t.Context())
	if err != nil || len(first) == 0 || len(first[0].Bands) == 0 || len(first[0].Instances) == 0 {
		t.Fatalf("missing WLAN sample: %v", err)
	}
	band, id := first[0].Bands[0], first[0].Instances[0].RadioID
	first[0].Bands[0], first[0].Instances[0].RadioID = "", "changed"
	second, err := wlan.WLANs(readsnapshot.Refresh(t.Context()))
	if err != nil || second[0].Bands[0] != band || second[0].Instances[0].RadioID != id {
		t.Fatal("WLAN caller modified the loaded sample")
	}
	radios, err := radio.Radios(t.Context())
	if err != nil || len(radios) != 1 || radios[0].Channel == nil {
		t.Fatalf("missing radio sample: %v", err)
	}
	channel := *radios[0].Channel
	*radios[0].Channel = 0
	radios, err = radio.Radios(readsnapshot.Refresh(t.Context()))
	if err != nil || *radios[0].Channel != channel {
		t.Fatal("radio caller modified the loaded sample")
	}
}

func TestOpenReplayEAP773V2(t *testing.T) {
	backend, err := OpenReplay(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()

	ctx := context.Background()
	device, err := backend.Device(ctx)
	wantDevice := wireless.Device{Vendor: "TP-Link", Model: "EAP773", Board: "2.0", Firmware: "1.0.0 Build 20251203 Rel. 57193(5553)"}
	if err != nil || device != wantDevice {
		t.Fatalf("Device() = %+v, %v; want %+v", device, err, wantDevice)
	}
	caps, err := backend.Capabilities(ctx)
	wantCaps := wireless.Capabilities{
		Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz, wireless.Band6GHz},
		WLANs: true, Radios: true,
		RadioCapabilities: map[string]wireless.RadioCapability{"0": {}},
	}
	if err != nil || !reflect.DeepEqual(caps, wantCaps) {
		t.Fatalf("Capabilities() = %+v, %v; want %+v", caps, err, wantCaps)
	}
	body, err := json.Marshal(caps)
	if err != nil || !strings.Contains(string(body), `"radio_capabilities":{"0":{"radio_write":false,"active_scan":false}}`) {
		t.Fatalf("replay capabilities = %s, %v", body, err)
	}
	if _, ok := backend.(wireless.Mutator); ok {
		t.Fatal("replay implements mutation")
	}

	reader, ok := backend.(wireless.WLANReader)
	if !ok {
		t.Fatal("replay does not implement WLAN reads")
	}
	wlans, err := reader.WLANs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	vlan := 123
	wantWLANs := []wireless.WLANState{
		{
			SSID: "fixture-2g", NativeSecurity: "WPA-Personal", Bands: []wireless.Band{wireless.Band2GHz},
			Instances: []wireless.Instance{{RadioID: "0", Band: wireless.Band2GHz, Networks: []string{}, NativeSecurity: "WPA-Personal"}},
		},
		{
			SSID: "fixture-5g", NativeSecurity: "WPA-Personal", Bands: []wireless.Band{wireless.Band5GHz}, VLAN: &vlan,
			Instances: []wireless.Instance{{RadioID: "1", Band: wireless.Band5GHz, VLAN: &vlan, Networks: []string{}, NativeSecurity: "WPA-Personal"}},
		},
		{
			SSID: "fixture-6g", NativeSecurity: "WPA3-Personal", Security: wireless.WPA3, Bands: []wireless.Band{wireless.Band6GHz},
			Instances: []wireless.Instance{{RadioID: "3", Band: wireless.Band6GHz, Networks: []string{}, NativeSecurity: "WPA3-Personal", Security: wireless.WPA3}},
		},
	}
	if !reflect.DeepEqual(wlans, wantWLANs) {
		t.Fatalf("WLANs() = %+v; want %+v", wlans, wantWLANs)
	}

	radioReader, ok := backend.(wireless.RadioReader)
	if !ok {
		t.Fatal("replay does not implement radio reads")
	}
	radios, err := radioReader.Radios(ctx)
	channel, frequency, width, power, enabled := 6, 2437, 20, 20, true
	wantRadios := []wireless.Radio{{
		ID: "0", Band: wireless.Band2GHz, Enabled: &enabled, Channel: &channel, FrequencyMHz: &frequency,
		WidthMHz: &width, NativeWidth: "20MHz", TxPowerDBm: &power, Country: "US",
	}}
	if err != nil || !reflect.DeepEqual(radios, wantRadios) {
		t.Fatalf("Radios() = %+v, %v; want only %+v", radios, err, wantRadios)
	}
}

func TestReplayPreservesEvidencedSecurityLabelsWithoutAdvertisingPPSK(t *testing.T) {
	dir := copyFixture(t, wlanSample, `{"success":true,"timeout":false,"data":[
		{"SSID":"A","Radio":0,"security":0},
		{"SSID":"B","Radio":0,"security":1},
		{"SSID":"C","Radio":0,"security":2},
		{"SSID":"D","Radio":0,"security":4},
		{"SSID":"E","Radio":0,"security":5},
		{"SSID":"F","Radio":0,"security":6},
		{"SSID":"G","Radio":1,"security":8},
		{"SSID":"H","Radio":3,"security":9},
		{"SSID":"I","Radio":3,"security":101}
	]}`)
	backend, err := OpenReplay(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	caps, err := backend.Capabilities(t.Context())
	if err != nil || caps.PPSK || caps.CredentialVLAN || caps.WLANWrite {
		t.Fatalf("replay capabilities = %+v, %v", caps, err)
	}
	wlans, err := backend.(wireless.WLANReader).WLANs(t.Context())
	want := []string{"None", "WEP", "WPA-Enterprise", "PPSK without RADIUS", "PPSK with RADIUS",
		"Enhanced Open", "WPA3-Enterprise", "OWE", "101"}
	if err != nil || len(wlans) != len(want) {
		t.Fatalf("WLANs() = %+v, %v", wlans, err)
	}
	for i, wlan := range wlans {
		if wlan.NativeSecurity != want[i] || wlan.Security != "" || wlan.CredentialCount != nil {
			t.Errorf("WLAN %s: security = %q / %q; want native %q only",
				wlan.SSID, wlan.Security, wlan.NativeSecurity, want[i])
		}
	}
}

func TestOpenReplayRadioEvidence(t *testing.T) {
	t.Run("missing radio sample", func(t *testing.T) {
		dir := copyFixture(t, "status.wireless.radio.json", "")
		backend, err := OpenReplay(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer backend.Close()
		caps, err := backend.Capabilities(context.Background())
		if err != nil || !caps.WLANs || caps.Radios || len(caps.RadioCapabilities) != 0 {
			t.Fatalf("Capabilities() = %+v, %v; want WLANs only", caps, err)
		}
		if _, ok := backend.(wireless.RadioReader); ok {
			t.Fatal("replay exposed a radio reader without a sample")
		}
	})
	t.Run("ambiguous width", func(t *testing.T) {
		dir := copyFixture(t, "status.wireless.radio.json", strings.ReplaceAll(fixtureText(t, "status.wireless.radio.json"), "20MHz", "20/40MHz"))
		backend, err := OpenReplay(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer backend.Close()
		reader, ok := backend.(wireless.RadioReader)
		if !ok {
			t.Fatal("replay does not implement radio reads")
		}
		radios, err := reader.Radios(context.Background())
		if err != nil || len(radios) != 1 {
			t.Fatalf("Radios() = %+v, %v; want one radio", radios, err)
		}
		if radios[0].NativeWidth != "20/40MHz" || radios[0].WidthMHz != nil {
			t.Fatalf("radio width = %+v; want only native width", radios[0])
		}
	})
	t.Run("unqualified region", func(t *testing.T) {
		dir := copyFixture(t, radioSample, strings.ReplaceAll(fixtureText(t, radioSample), "841", "150"))
		backend, err := OpenReplay(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer backend.Close()
		radios, err := backend.(wireless.RadioReader).Radios(t.Context())
		if err != nil || len(radios) != 1 || radios[0].Country != "" {
			t.Fatalf("unqualified region: Radios() = %+v, %v", radios, err)
		}
	})
}

func TestOpenReplayRejectsInvalidFixtures(t *testing.T) {
	device := fixtureText(t, "status.device.json")
	wlans := fixtureText(t, "status.wireless.ssid.json")
	radio := fixtureText(t, "status.wireless.radio.json")
	for _, tc := range []struct {
		name, file, content string
	}{
		{"unknown model", "status.device.json", strings.ReplaceAll(device, "EAP773", "EAP783")},
		{"unknown hardware", "status.device.json", strings.ReplaceAll(device, `"2.0"`, `"1.0"`)},
		{"unknown build", "status.device.json", strings.ReplaceAll(device, "57193", "57194")},
		{"missing firmware", "status.device.json", strings.ReplaceAll(device, `"firmwareVersion"`, `"build"`)},
		{"duplicate model", "status.device.json", strings.ReplaceAll(device, `"deviceModel":`, `"deviceModel": "EAP783", "deviceModel":`)},
		{"failed response", "status.device.json", strings.ReplaceAll(device, `"error": 0`, `"error": 1`)},
		{"timed out response", "status.device.json", strings.ReplaceAll(device, `"false"`, `"true"`)},
		{"extra document", "status.device.json", device + `{}`},
		{"missing WLAN file", "status.wireless.ssid.json", ""},
		{"null WLAN data", "status.wireless.ssid.json", `{"success":true,"timeout":false,"data":null}`},
		{"unknown WLAN radio", "status.wireless.ssid.json", strings.ReplaceAll(wlans, `"Radio": 1`, `"Radio": 2`)},
		{"missing WLAN radio", "status.wireless.ssid.json", strings.ReplaceAll(wlans, `"Radio": 0,`, "")},
		{"out of range VLAN", "status.wireless.ssid.json", strings.ReplaceAll(wlans, `"vlan": 123`, `"vlan": 4095`)},
		{"malformed radio JSON", "status.wireless.radio.json", `{"data":`},
		{"empty radio status", "status.wireless.radio.json", `{"error":0,"success":true,"timeout":false,"data":{}}`},
		{"radio channel mismatch", "status.wireless.radio.json", strings.ReplaceAll(radio, "2437MHz", "5180MHz")},
		{"conflicting radio selector", "status.wireless.radio.json", strings.ReplaceAll(radio, `"region":`, `"radioID": 1, "region":`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, err := OpenReplay(copyFixture(t, tc.file, tc.content))
			if err == nil || backend != nil {
				t.Fatalf("OpenReplay() = %T, %v; want no backend and an error", backend, err)
			}
		})
	}
}

func copyFixture(t *testing.T, replace, replacement string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"status.device.json", "status.wireless.ssid.json", "status.wireless.radio.json"} {
		text := replacement
		if name != replace {
			text = fixtureText(t, name)
		}
		if text != "" {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func fixtureText(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixtureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
