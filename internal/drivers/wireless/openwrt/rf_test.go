package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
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
	f.failures = map[string]error{
		`ubus call iwinfo assoclist '{"device":"ap-a"}'`: errors.New("iwinfo unavailable"),
		"ubus call luci-rpc getHostHints":                errors.New("host hints unavailable"),
	}
	f.outputs[`ubus call iwinfo assoclist '{"device":"ap-b"}'`] = `{"results":[{"signal":-99}]}`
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

func TestClientsExposeLuCIStationDetails(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["LC_ALL=C iw dev ap-a station dump"] = `Station 02:00:5e:00:53:01 (on ap-a)
	signal: -59 dBm`
	f.outputs["LC_ALL=C iw dev ap-aa station dump"] = ""
	f.outputs["LC_ALL=C iw dev ap-b station dump"] = `Station 02:00:5e:00:53:03 (on ap-b)`
	f.outputs[`ubus call iwinfo assoclist '{"device":"ap-a"}'`] = `{"results":[{
		"mac":"02:00:5E:00:53:01","signal":-59,"signal_avg":-61,"noise":-91,"inactive":0,"connected_time":75,
		"rx":{"ht":true,"rate":72200,"mhz":20,"mcs":7,"short_gi":true,"bytes":4294967300,"packets":19},
		"tx":{"ht":true,"rate":6500,"mhz":20,"mcs":0,"short_gi":false,"retries":0,"failed":2}
	}]}`
	f.outputs[`ubus call iwinfo assoclist '{"device":"ap-b"}'`] = `{"results":[{
		"mac":"02:00:5E:00:53:03","signal":0,"noise":0,
		"rx":{"rate":0,"mhz":0},"tx":{"he":true,"rate":600500,"mhz":80,"mcs":11,"nss":2,"he_gi":0}
	}]}`
	f.outputs["ubus call luci-rpc getHostHints"] = `{
		"02:00:5E:00:53:01":{"name":"fixture-client","ipaddrs":["192.0.2.10","bad","192.0.2.10"],"ip6addrs":["2001:db8::10"]},
		"02:00:5E:00:53:99":{"name":"unassociated-host","ipaddrs":["192.0.2.99"]}
	}`
	device := Device{session: f}
	rows, err := device.Clients(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatalf("associated station inventory = %+v, %v", rows, err)
	}
	for i, want := range [][]string{
		{`"ssid":"Synthetic Mixed"`, `"hostname":"fixture-client"`, `"ip_addresses":["192.0.2.10","2001:db8::10"]`,
			`"signal_dbm":-59`, `"signal_avg_dbm":-61`, `"noise_dbm":-91`, `"inactive_ms":0`,
			`"connected_seconds":75`, `"bitrate_kbps":72200`, `"width_mhz":20`, `"mcs":7`, `"short_gi":true`,
			`"bitrate_kbps":6500`, `"mcs":0`, `"short_gi":false`, `"bytes":4294967300`, `"retries":0`},
		{`"ssid":"Synthetic Shared"`, `"bitrate_kbps":600500`, `"mode":"he"`, `"spatial_streams":2`, `"guard_interval_ns":800`},
	} {
		data, err := json.Marshal(rows[i])
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range want {
			if !strings.Contains(string(data), fragment) {
				t.Errorf("station %d missing %s in %s", i, fragment, data)
			}
		}
		if i == 1 {
			for _, absent := range []string{`"hostname"`, `"ip_addresses"`, `"rx"`, `"signal_dbm"`, `"noise_dbm"`} {
				if strings.Contains(string(data), absent) {
					t.Errorf("station %d has unknown field %s: %s", i, absent, data)
				}
			}
		}
	}
}

func TestClientsReadAPVLANStationsUnderTheirParentBSS(t *testing.T) {
	f := newReadFixture(t)
	f.outputs["ubus call system board"] = strings.NewReplacer("25.12.6", "25.12.7",
		"r33311-981c978eff", "r33553-be3d18fc70").Replace(boardFixture)
	f.outputs[snapshotCommand] = strings.Replace(snapshotFixture, `"ifname":"ap-b","ssid":"Synthetic Shared"`,
		`"ifname":"ap-b","ssid":"Synthetic Shared","vlans":[
			{"ifname":"ap-b-first","vid":1},{"ifname":"ap-b-second","vid":40},{"ifname":"ap-b-empty","vid":50}
		]`, 1)
	f.outputs["LC_ALL=C iw dev ap-a station dump"] = ""
	f.outputs["LC_ALL=C iw dev ap-aa station dump"] = ""
	f.outputs["LC_ALL=C iw dev ap-b station dump"] = `Station 02:00:5e:00:53:01 (on ap-b)
Station 02:00:5e:00:53:02 (on ap-b)`
	f.outputs["LC_ALL=C iw dev ap-b-first station dump"] = `Station 02:00:5e:00:53:01 (on ap-b-first)
	signal: -55 dBm
Station 02:00:5e:00:53:03 (on ap-b-first)`
	f.outputs["LC_ALL=C iw dev ap-b-second station dump"] = `Station 02:00:5e:00:53:04 (on ap-b-second)
Station 02:00:5e:00:53:03 (on ap-b-second)`
	f.outputs["LC_ALL=C iw dev ap-b-empty station dump"] = ""
	f.outputs[`ubus call iwinfo assoclist '{"device":"ap-b"}'`] = `{"results":[]}`
	f.outputs[`ubus call iwinfo assoclist '{"device":"ap-b-first"}'`] =
		`{"results":[{"mac":"02:00:5e:00:53:01","signal":-60,"connected_time":12}]}`
	f.outputs[`ubus call iwinfo assoclist '{"device":"ap-b-second"}'`] = `{"results":[]}`
	f.outputs["ubus call luci-rpc getHostHints"] = `{}`
	device, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer device.Close()
	caps, err := device.Capabilities(t.Context())
	if err != nil || !caps.Clients {
		t.Fatalf("attested firmware did not offer station reads: %+v, %v", caps, err)
	}
	rows, err := device.Clients(t.Context())
	if err != nil || len(rows) != 4 {
		t.Fatalf("expected four unique stations, got %+v, %v", rows, err)
	}
	want := map[string]string{
		"02:00:5e:00:53:01": `"vlan":1`,
		"02:00:5e:00:53:02": "",
		"02:00:5e:00:53:03": "",
		"02:00:5e:00:53:04": `"vlan":40`,
	}
	for _, row := range rows {
		if row.RadioID != "radio_b" || row.Interface != "ap-b" || row.SSID != "Synthetic Shared" {
			t.Errorf("station not attributed to its BSS: %+v", row)
		}
		field, found := want[row.MAC]
		delete(want, row.MAC)
		data, err := json.Marshal(row)
		if err != nil || !found || (field == "" && strings.Contains(string(data), `"vlan":`)) ||
			(field != "" && !strings.Contains(string(data), field)) {
			t.Errorf("unexpected station VLAN: %s, %v", data, err)
		}
		if row.MAC == "02:00:5e:00:53:01" && (row.SignalDBm == nil || *row.SignalDBm != -55 ||
			row.ConnectedSeconds == nil || *row.ConnectedSeconds != 12) {
			t.Errorf("missing AP/VLAN station telemetry: %+v", row)
		}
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
