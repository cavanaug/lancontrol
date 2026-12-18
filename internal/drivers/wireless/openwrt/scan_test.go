package openwrt

import (
	"context"
	"strings"
	"testing"
)

type scanFixtureRunner struct {
	*wirelessFixtureRunner
	response  string
	triggered bool
}

func (f *scanFixtureRunner) Read(ctx context.Context, label, command string) (string, error) {
	if !strings.Contains(command, " scan freq ") {
		return f.wirelessFixtureRunner.Read(ctx, label, command)
	}
	if !strings.Contains(command, "station dump") || !strings.HasSuffix(command, "iw dev ap-b scan freq 5180 passive") {
		f.t.Fatalf("unexpected scan scope: %q", command)
	}
	f.triggered = true
	return f.response, nil
}

func TestExplicitScanIsSameChannelAndRequiresIdleRadio(t *testing.T) {
	f := &scanFixtureRunner{wirelessFixtureRunner: newReadFixture(t), response: scanBusy}
	f.outputs[snapshotCommand] = strings.ReplaceAll(snapshotFixture, "radio_b", "radio1")
	device, err := qualify(t.Context(), f)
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
	f.outputs["LC_ALL=C iw dev"] = "phy#2\n\tInterface ap-b" + ap
	if _, err := device.Scan(t.Context(), "radio1"); err == nil || !strings.Contains(err.Error(), "associated stations") {
		t.Fatalf("busy radio should reject scan: %v", err)
	}
	f.response = "wifictl-scan-start 429.05\nscan aborted!\n"
	if scan, err := device.Scan(t.Context(), "radio1"); err != nil || scan.Complete || len(scan.Neighbors) != 0 {
		t.Fatalf("aborted scan = %+v, %v", scan, err)
	}
	f.response = `wifictl-scan-start 429.05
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
`
	scan, err := device.Scan(t.Context(), "radio1")
	if err != nil || scan.Cached || !scan.Complete || len(scan.RequestedMHz) != 1 || scan.RequestedMHz[0] != 5180 ||
		len(scan.ObservedMHz) != 1 || scan.ObservedMHz[0] != 5180 || len(scan.Neighbors) != 1 {
		t.Fatalf("scan = %+v, %v", scan, err)
	}
	f.response = "wifictl-scan-start 429.05\n"
	if scan, err := device.Scan(t.Context(), "radio1"); err != nil || !scan.Complete || len(scan.Neighbors) != 0 {
		t.Fatalf("successful empty scan = %+v, %v", scan, err)
	}
}
