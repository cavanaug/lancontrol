package openwrt

import (
	"context"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/cavanaug/switchctl/internal/wireless"
)

func TestInterfaceInfoDoesNotAttributeUnnamedInterfaceToNamedAP(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["LC_ALL=C iw dev"] = `phy#1
	Interface phy1-ap0
		ifindex 17
		wdev 0x100000001
		addr 02:00:00:00:00:01
		type AP
		channel 36 (5180 MHz), width: 80 MHz, center1: 5210 MHz
		txpower 20.00 dBm
	Unnamed/non-netdev interface
		wdev 0x100000002
		addr 02:00:00:00:00:02
		type P2P-device
		channel 44 (5220 MHz), width: 40 MHz, center1: 5230 MHz
		txpower 10.00 dBm
	Interface phy1-ap1
		ifindex 18
		wdev 0x100000003
		addr 02:00:00:00:00:03
		type AP
		channel 36 (5180 MHz), width: 80 MHz, center1: 5210 MHz
		txpower 20.00 dBm`
	d := Device{session: f}
	interfaces, err := d.interfaceInfo(t.Context())
	want := map[string]interfaceObservation{
		"phy1-ap0": {phy: "phy1", mac: "02:00:00:00:00:01", mode: "AP", nativeWidth: "80 MHz",
			channel: new(36), frequency: new(5180), width: new(80), center: new(5210), txPower: new(20)},
		"phy1-ap1": {phy: "phy1", mac: "02:00:00:00:00:03", mode: "AP", nativeWidth: "80 MHz",
			channel: new(36), frequency: new(5180), width: new(80), center: new(5210), txPower: new(20)},
	}
	if err != nil || !reflect.DeepEqual(interfaces, want) {
		t.Fatalf("unnamed interface changed named AP observations: %+v, %v", interfaces, err)
	}
}

func TestClientsKeepRadioAndInterfaceAttribution(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["LC_ALL=C iw dev ap-a station dump"] = `Station 02:00:5e:00:53:01 (on ap-a)
	signal: -54 [-61, -56, -63, -60] dBm
	signal avg: -50 dBm
Station 02:00:5e:00:53:02 (on ap-a)
	inactive time: 1 ms`
	f.outputs["LC_ALL=C iw dev ap-aa station dump"] = ""
	f.outputs["LC_ALL=C iw dev ap-b station dump"] = `Station 02:00:5e:00:53:03 (on ap-b)
	signal: -62 dBm`
	d := Device{session: f}
	clients, err := d.Clients(context.Background())
	if err != nil || len(clients) != 3 {
		t.Fatalf("clients = %+v, %v", clients, err)
	}
	if clients[0].MAC != "02:00:5e:00:53:01" || clients[0].RadioID != "radio_a" || clients[0].Interface != "ap-a" ||
		clients[0].SignalDBm == nil || *clients[0].SignalDBm != -54 || clients[1].SignalDBm != nil ||
		clients[2].RadioID != "radio_b" || clients[2].Interface != "ap-b" {
		t.Fatalf("clients = %+v", clients)
	}
}

func TestSurveyKeepsNativeCountersAndUsesOnlyOneObserverPerRadio(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["LC_ALL=C iw dev ap-a survey dump"] = `Survey data from ap-a
	frequency:			2437 MHz [in use]
	noise:				-91 dBm
	channel active time:		4000000001 ms
	channel busy time:		2000000000 ms
	channel receive time:		4321 ms
	channel BSS receive time:	123 ms
	channel transmit time:		0 ms
Survey data from ap-a
	frequency:			2462 MHz
	channel active time:		0 ms
	channel busy time:		0 ms`
	f.outputs["LC_ALL=C iw dev ap-b survey dump"] = `Survey data from ap-b
	frequency:			5180 MHz [in use]`
	d := Device{session: f}
	survey, err := d.Survey(context.Background())
	if err != nil || len(survey) != 3 {
		t.Fatalf("survey = %+v, %v", survey, err)
	}
	first := survey[0]
	if first.RadioID != "radio_a" || first.FrequencyMHz != 2437 || !first.InUse || first.NoiseDBm == nil ||
		*first.NoiseDBm != -91 || first.ActiveMS == nil || *first.ActiveMS != 4000000001 ||
		first.BusyMS == nil || *first.BusyMS != 2000000000 || first.RxMS == nil || *first.RxMS != 4321 ||
		first.TxMS == nil || *first.TxMS != 0 || first.Utilization == nil || math.Abs(*first.Utilization-50) > 1e-6 {
		t.Fatalf("first survey = %+v", first)
	}
	if survey[1].Utilization != nil || survey[1].NoiseDBm != nil || survey[2].BusyMS != nil || survey[2].RadioID != "radio_b" {
		t.Fatalf("remaining survey = %+v", survey[1:])
	}
}

func TestNeighborsReadsCacheWithoutClaimingScanCoverage(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["LC_ALL=C iw dev ap-a scan dump"] = `BSS 02:00:5e:00:53:10(on ap-a)
	freq: 2412.0
	signal: -77.50 dBm
	SSID: Synthetic \x5cNetwork
	HT operation:
		 * secondary channel offset: no secondary
		 * STA channel width: 20 MHz
BSS 02:00:5e:00:53:11(on ap-a)
	freq: 2462
	SSID: `
	f.outputs["LC_ALL=C iw dev ap-b scan dump"] = `BSS 02:00:5e:00:53:12(on ap-b)
	freq: 5180.0
	SSID: Synthetic VHT
	VHT operation:
		 * channel width: 1 (80 MHz)
		 * center freq segment 1: 42
		 * center freq segment 2: 0`
	d := Device{session: f, identity: wireless.Device{Hostname: "fixture-ap"}}
	before := time.Now()
	scan, err := d.Neighbors(context.Background())
	if err != nil || len(scan.Neighbors) != 3 {
		t.Fatalf("neighbors = %+v, %v", scan, err)
	}
	if scan.Observer != "fixture-ap" || !scan.Cached || scan.Complete ||
		scan.Started.Before(before) || scan.Finished.Before(scan.Started) ||
		len(scan.RequestedMHz) != 0 || !reflect.DeepEqual(scan.ObservedMHz, []int{2412, 2462, 5180}) {
		t.Fatalf("scan metadata = %+v", scan)
	}
	first := scan.Neighbors[0]
	if first.BSSID != "02:00:5e:00:53:10" || first.RadioID != "radio_a" ||
		first.SSID == nil || *first.SSID != `Synthetic \Network` || first.SignalDBm == nil ||
		*first.SignalDBm != -78 || first.Channel == nil || *first.Channel != 1 || first.WidthMHz == nil || *first.WidthMHz != 20 ||
		scan.Neighbors[1].SSID != nil || scan.Neighbors[1].SignalDBm != nil || scan.Neighbors[1].WidthMHz != nil ||
		scan.Neighbors[2].WidthMHz == nil || *scan.Neighbors[2].WidthMHz != 80 {
		t.Fatalf("neighbors = %+v", scan.Neighbors)
	}
}

func TestNeighborsReportOnlyUnambiguousAdvertisedWidths(t *testing.T) {
	for _, tc := range []struct {
		name, information string
		want              *int
	}{
		{"legacy VHT 160", "\tfreq: 5180\n\tVHT operation:\n\t\t * channel width: 2 (160 MHz)\n\t\t * center freq segment 1: 50\n\t\t * center freq segment 2: 0", new(160)},
		{"revised VHT 160", "\tfreq: 5180\n\tVHT operation:\n\t\t * channel width: 1 (80 MHz)\n\t\t * center freq segment 1: 42\n\t\t * center freq segment 2: 50", new(160)},
		{"revised VHT 80+80", "\tfreq: 5180\n\tVHT operation:\n\t\t * channel width: 1 (80 MHz)\n\t\t * center freq segment 1: 42\n\t\t * center freq segment 2: 106", nil},
		{"VHT 80+80", "\tfreq: 5180\n\tVHT operation:\n\t\t * channel width: 3 (80+80 MHz)\n\t\t * center freq segment 1: 42\n\t\t * center freq segment 2: 106", nil},
		{"HE 6 GHz 80", "\tfreq: 5955\n\tHE Operation:\n\t\t6 GHz Operation Information: 0x0102070006\n\t\t\tChannel Width: 80 MHz", new(80)},
		{"ambiguous HE wide", "\tfreq: 5955\n\tHE Operation:\n\t\t6 GHz Operation Information: 0x0103070f06\n\t\t\tChannel Width: 80+80 or 160 MHz", nil},
		{"EHT supersedes HE", "\tfreq: 5955\n\tHE Operation:\n\t\t6 GHz Operation Information: 0x0102070006\n\t\t\tChannel Width: 80 MHz\n\tEHT Operation:\n\t\tEHT Operation Info: 0x041f1f\n\t\t\tChannel Width: 320 MHz", new(320)},
		{"malformed EHT supersedes HE", "\tfreq: 5955\n\tHE Operation:\n\t\t6 GHz Operation Information: 0x0102070006\n\t\t\tChannel Width: 80 MHz\n\tEHT Operation:\n\t\tEHT Operation Info: Invalid", nil},
		{"unrelated width field", "\tfreq: 5955\n\tHE Operation:\n\t\t6 GHz Operation Information: 0x0102070006\n\tVendor specific:\n\t\t\tChannel Width: 80 MHz", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := parseNeighbors("radio1", "BSS 02:00:5e:00:53:10(on ap-b)\n"+tc.information)
			if len(rows) != 1 || !reflect.DeepEqual(rows[0].WidthMHz, tc.want) {
				t.Fatalf("neighbor width mismatch for %s: %+v", tc.name, rows)
			}
		})
	}
}
