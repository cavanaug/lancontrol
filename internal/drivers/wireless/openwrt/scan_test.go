package openwrt

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/wireless"
)

type scanFixtureRunner struct {
	*wirelessFixtureRunner
	response  string
	want      string
	triggered bool
}

func TestScanSelectedFrequenciesOnRadio0(t *testing.T) {
	f := &scanFixtureRunner{wirelessFixtureRunner: newReadFixture(t)}
	f.outputs[snapshotCommand] = strings.ReplaceAll(snapshotFixture, "radio_a", "radio0")
	f.outputs[phyInfoCommand("phy0")] = `Wiphy phy0
	* 2412.0 MHz [1] (20.0 dBm)
	* 2437.0 MHz [6] (20.0 dBm)
	* 2462.0 MHz [11] (20.0 dBm)
	* 2472.0 MHz [13] (disabled)`
	device, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	caps, err := device.Capabilities(t.Context())
	radio := caps.RadioCapabilities["radio0"]
	if err != nil || !radio.ActiveScan || !reflect.DeepEqual(radio.ScanFrequenciesMHz, []int{2412, 2437, 2462}) {
		t.Fatalf("radio0 capabilities: %+v, %v", radio, err)
	}
	for _, frequencies := range [][]int{{5180}, {2472}, {2412, 2412}} {
		if _, err := device.Scan(t.Context(), "radio0", frequencies...); err == nil || f.triggered {
			t.Fatalf("invalid frequencies %v reached a scan: %v", frequencies, err)
		}
	}
	f.want = "iw dev ap-a scan freq 2437 passive"
	f.response = "wifictl-scan-start 429.05\n"
	scan, err := device.Scan(t.Context(), "radio0")
	if err != nil || !reflect.DeepEqual(scan.RequestedMHz, []int{2437}) {
		t.Fatalf("current channel: %+v, %v", scan, err)
	}
	f.want = "iw dev ap-a scan freq 2412 2462 passive"
	f.response = `wifictl-scan-start 429.05
BSS 02:00:5e:10:20:28(on ap-a)
	freq: 2462.0
	last seen: 429.157s [boottime]
	signal: -40.00 dBm
	SSID: Channel 11
BSS 02:00:5e:10:20:29(on ap-a)
	freq: 2412.0
	last seen: 429.151s [boottime]
	SSID: Channel 1
BSS 02:00:5e:10:20:30(on ap-a)
	freq: 2437.0
	last seen: 429.159s [boottime]
	SSID: Unrequested
BSS 02:00:5e:10:20:31(on ap-a)
	freq: 2412.0
	last seen: 420.125s [boottime]
	SSID: Cached
`
	scan, err = device.Scan(t.Context(), "radio0", 2462, 2412)
	want := []int{2412, 2462}
	if err != nil || !scan.Complete || scan.Cached || scan.OperatingFrequencyMHz == nil || *scan.OperatingFrequencyMHz != 2437 ||
		!reflect.DeepEqual(scan.RequestedMHz, want) || !reflect.DeepEqual(scan.ObservedMHz, want) ||
		len(scan.Neighbors) != 2 {
		t.Fatalf("selected channels: %+v, %v", scan, err)
	}
	f.response = scanTopologyChanged
	f.want = "iw dev ap-a scan freq 2412 passive"
	var failure *wireless.Failure
	if _, err := device.Scan(t.Context(), "radio0", 2412); !errors.As(err, &failure) || failure.Code != "conflict" {
		t.Fatalf("changed topology: %v", err)
	}
}

func (f *scanFixtureRunner) Read(ctx context.Context, label, command string) (string, error) {
	if !strings.Contains(command, " scan freq ") {
		return f.wirelessFixtureRunner.Read(ctx, label, command)
	}
	if !strings.HasSuffix(command, f.want) {
		f.t.Fatalf("unexpected scan scope: %q", command)
	}
	f.triggered = true
	return f.response, nil
}

func TestExplicitScanUsesLiveCurrentChannel(t *testing.T) {
	f := &scanFixtureRunner{wirelessFixtureRunner: newReadFixture(t), want: "iw dev ap-b scan freq 5220 passive"}
	f.outputs[snapshotCommand] = strings.ReplaceAll(snapshotFixture, "radio_b", "radio1")
	device, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	if _, err := device.Scan(t.Context(), "radio_a"); err == nil || f.triggered {
		t.Fatal("unqualified radio reached scan command")
	}
	if _, err := device.Scan(t.Context(), "radio1"); err == nil || f.triggered {
		t.Fatal("a PHY with a managed uplink reached the scan command")
	}
	_, ap, _ := strings.Cut(iwFixture, "\n\tInterface ap-b")
	f.outputs["LC_ALL=C iw dev"] = "phy#2\n\tInterface ap-b" + strings.ReplaceAll(ap, "channel 36 (5180 MHz)", "channel 44 (5220 MHz)")
	f.response = "wifictl-scan-start 429.05\nscan aborted!\n"
	if scan, err := device.Scan(t.Context(), "radio1"); err != nil || scan.Complete || len(scan.Neighbors) != 0 {
		t.Fatalf("aborted scan = %+v, %v", scan, err)
	}
	f.response = strings.ReplaceAll(`wifictl-scan-start 429.05
BSS 02:00:5e:10:20:28(on ap-b)
	freq: 5180.0
	last seen: 429.157s [boottime]
	last seen: 15 ms ago
	signal: -40.00 dBm
	SSID: Fixture
BSS 02:00:5e:10:20:29(on ap-b)
	freq: 5180.0
	last seen: 420.125s [boottime]
BSS 02:00:5e:10:20:30(on ap-b)
	freq: 5180.0
`, "5180.0", "5220.0")
	scan, err := device.Scan(t.Context(), "radio1")
	if err != nil || scan.Cached || !scan.Complete || !reflect.DeepEqual(scan.RequestedMHz, []int{5220}) ||
		!reflect.DeepEqual(scan.ObservedMHz, []int{5220}) || len(scan.Neighbors) != 1 {
		t.Fatalf("scan = %+v, %v", scan, err)
	}
	f.response = "wifictl-scan-start 429.05\n"
	if scan, err := device.Scan(t.Context(), "radio1"); err != nil || !scan.Complete || len(scan.Neighbors) != 0 {
		t.Fatalf("successful empty scan = %+v, %v", scan, err)
	}
}
