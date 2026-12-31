package wificli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestRFReportCombinesReadsWithoutTriggeringScan(t *testing.T) {
	ap := &reportAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	var stdout, stderr bytes.Buffer
	if status := cli.Run(t.Context(), []string{"api", "get", "/rf", "--host", "ap"}, nil, &stdout, &stderr); status != 0 {
		t.Fatalf("RF report: exit %d, stdout %s, stderr %s", status, &stdout, &stderr)
	}
	type reportData struct {
		Device      wireless.Device
		Radios      []wireless.Radio
		Survey      []wireless.Survey
		Clients     []wireless.Client
		Neighbors   *wireless.Scan
		Unavailable []string
	}
	var reply struct{ Data reportData }
	if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	report := reply.Data
	if report.Device.Model != "fixture" || len(report.Radios) != 2 || len(report.Survey) != 2 ||
		len(report.Clients) != 3 || report.Neighbors == nil || !report.Neighbors.Cached ||
		len(report.Neighbors.Neighbors) != 2 || ap.scans != 0 {
		t.Fatalf("incomplete report or unexpected scan: %s; scans %d", &stdout, ap.scans)
	}

	ap.surveyFails = true
	stdout.Reset()
	if status := cli.Run(t.Context(), []string{"api", "get", "/rf", "--host", "ap"}, nil, &stdout, &stderr); status != 0 {
		t.Fatalf("partial RF report: exit %d: %s", status, &stdout)
	}
	reply.Data = reportData{}
	if err := json.Unmarshal(stdout.Bytes(), &reply); err != nil || reply.Data.Survey != nil ||
		!slices.Equal(reply.Data.Unavailable, []string{"survey"}) || len(reply.Data.Clients) != 3 {
		t.Fatalf("failed source was not distinguished from an empty sample: %s, %v", &stdout, err)
	}
}

func TestRFReportConsoleFiltersRadioAndShowsDetail(t *testing.T) {
	ap := &reportAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	for _, detail := range [][]string{nil, {"detail"}} {
		var stdout bytes.Buffer
		args := append([]string{"command", "--host", "ap", "show", "rf", "radio1"}, detail...)
		if status := cli.Run(t.Context(), args, nil, &stdout, io.Discard); status != 0 {
			t.Fatalf("show rf: exit %d, %s", status, &stdout)
		}
		text := stdout.String()
		for _, want := range []string{"radio1", "5180", "-96", "25.0", "Client signal", "unknown: 1"} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %q: %s", want, text)
			}
		}
		if strings.Contains(text, "2437") || strings.Contains(text, "other-band") ||
			strings.Contains(text, "five-gig") != (len(detail) > 0) || ap.scans != 0 {
			t.Fatalf("wrong radio, detail, or scan mode: %s; scans %d", text, ap.scans)
		}
	}
}

func TestShowClientsDisplaysAssociatedStationDetails(t *testing.T) {
	ap := &reportAP{}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	var out bytes.Buffer
	if status := cli.Run(t.Context(), []string{"command", "--host", "ap", "show", "clients"}, nil, &out, io.Discard); status != 0 {
		t.Fatalf("show clients: exit %d, %s", status, &out)
	}
	text := out.String()
	for _, expected := range []string{"INTERFACE", "ap0/Z fixture", "ap1/Synthetic Wi-Fi", "CLIENT MAC",
		"SIGNAL/NOISE/SNR", "-63 / -91 / 28", "LINK\n", "fixture-peer", "72.2 / 65"} {
		if !strings.Contains(text, expected) {
			t.Errorf("compact table missing %q in %s", expected, text)
		}
	}
	if strings.Count(text, "CLIENT MAC") != 1 {
		t.Errorf("expected one table for all radios and SSIDs: %s", text)
	}
	if !strings.HasPrefix(text, "INTERFACE ") {
		t.Errorf("expected Interface in the first column: %s", text)
	}
	first := strings.Index(text, "02:00:00:00:00:01")
	second := strings.Index(text, "02:00:00:00:00:03")
	third := strings.Index(text, "02:00:00:00:00:02")
	if first < 0 || first >= second || second >= third {
		t.Errorf("expected stations sorted by radio, then SSID: %s", text)
	}
	for line := range strings.SplitSeq(text, "\n") {
		if len(line) > 90 || strings.Contains(line, "MCS") {
			t.Errorf("expected a compact row, got %q", line)
		}
	}
	lines := strings.Split(text, "\n")
	i := slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "02:00:00:00:00:02") })
	if i < 0 {
		t.Fatalf("missing station row: %s", text)
	}
	if !strings.HasPrefix(lines[i], "ap1/Synthetic Wi-Fi ") || !strings.Contains(lines[i], "-63 / -91 / 28") ||
		!strings.HasSuffix(lines[i], "72.2 / 65") || len(lines) != 5 {
		t.Errorf("expected one line per station, with RX/TX rates in the last column: %s", text)
	}
	out.Reset()
	if status := cli.Run(t.Context(), []string{"command", "--host", "ap", "show", "clients", "detail"}, nil, &out, io.Discard); status != 0 {
		t.Fatalf("show clients detail: exit %d, %s", status, &out)
	}
	for _, expected := range []string{
		"ap1/Synthetic Wi-Fi", "fixture-peer", "192.0.2.23", "-63 / -91 / 28",
		"72.2 Mb/s, 20 MHz, MCS 7, short GI", "65 Mb/s, 20 MHz, MCS 7",
	} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("missing %q in %s", expected, &out)
		}
	}
	out.Reset()
	if status := cli.Run(t.Context(), []string{"api", "get", "/clients", "--host", "ap"}, nil, &out, io.Discard); status != 0 ||
		!strings.Contains(out.String(), `"rx":{"bitrate_kbps":72200`) || !strings.Contains(out.String(), `"tx":{"bitrate_kbps":65000`) {
		t.Fatalf("GET /clients: exit %d, %s", status, &out)
	}
}

func TestClientSNRUsesSignalAndNoise(t *testing.T) {
	for _, tc := range []struct {
		signal, noise *int
		want          string
	}{
		{new(-65), new(-90), "-65 / -90 / 25"},
		{new(-66), new(-90), "-66 / -90 / 24"},
		{new(-75), new(-90), "-75 / -90 / 15"},
		{new(-76), new(-90), "-76 / -90 / 14"},
		{new(-90), new(-90), "-90 / -90 / 0"},
		{nil, new(-90), "- / -90 / -"},
		{new(-65), nil, "-65 / - / -"},
	} {
		var out bytes.Buffer
		if err := printClients(&out, []wireless.Client{{MAC: "02:00:00:00:00:01", SignalDBm: tc.signal, NoiseDBm: tc.noise}}, false); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], "SIGNAL/NOISE/SNR") || !strings.Contains(lines[1], tc.want) {
			t.Errorf("expected SNR %q: %s", tc.want, &out)
		}
	}
}

func TestClientSignalPartsColorThresholds(t *testing.T) {
	for _, tc := range []struct {
		signal, noise *int
		want          [3]shellio.CellRole
	}{
		{new(-67), new(-92), [3]shellio.CellRole{shellio.Success, shellio.Success, shellio.Success}},
		{new(-68), new(-90), [3]shellio.CellRole{shellio.Warning, shellio.Success, shellio.Warning}},
		{new(-74), new(-89), [3]shellio.CellRole{shellio.Warning, shellio.Warning, shellio.Warning}},
		{new(-75), new(-81), [3]shellio.CellRole{shellio.Warning, shellio.Warning, shellio.Fault}},
		{new(-76), new(-80), [3]shellio.CellRole{shellio.Fault, shellio.Fault, shellio.Fault}},
		{nil, new(-90), [3]shellio.CellRole{0, shellio.Success, 0}},
	} {
		readings := clientSignalParts(wireless.Client{SignalDBm: tc.signal, NoiseDBm: tc.noise})
		got := [3]shellio.CellRole{readings[0].Role, readings[2].Role, readings[4].Role}
		if got != tc.want {
			t.Errorf("readings %+v: color roles %v, want %v", readings, got, tc.want)
		}
	}
}

type reportAP struct {
	rfConsoleAP
	surveyFails bool
}

func (*reportAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{Radios: true, Survey: true, Clients: true, Neighbors: true, Scan: true}, nil
}

func (*reportAP) Radios(context.Context) ([]wireless.Radio, error) {
	return []wireless.Radio{
		{ID: "radio0", Band: wireless.Band2GHz, Channel: new(6), FrequencyMHz: new(2437), Up: new(true)},
		{ID: "radio1", Band: wireless.Band5GHz, Channel: new(36), FrequencyMHz: new(5180), WidthMHz: new(80), Up: new(true)},
	}, nil
}

func (ap *reportAP) Survey(context.Context) ([]wireless.Survey, error) {
	if ap.surveyFails {
		return nil, wireless.OperationFailed("fixture survey failed")
	}
	return []wireless.Survey{
		{RadioID: "radio0", FrequencyMHz: 2437, NoiseDBm: new(-90), InUse: true},
		{RadioID: "radio1", FrequencyMHz: 5180, NoiseDBm: new(-96), ActiveMS: new(uint64(400)), BusyMS: new(uint64(100)),
			RxMS: new(uint64(40)), TxMS: new(uint64(20)), Utilization: new(25.0), InUse: true},
	}, nil
}

func (*reportAP) Clients(context.Context) ([]wireless.Client, error) {
	return []wireless.Client{
		{RadioID: "radio1", Interface: "ap1", MAC: "02:00:00:00:00:02", SignalDBm: new(-63), NoiseDBm: new(-91),
			SSID: "Synthetic Wi-Fi", Hostname: "fixture-peer", IPAddresses: []string{"192.0.2.23"},
			RX: &wireless.ClientLink{BitrateKbps: 72200, WidthMHz: 20, MCS: new(uint64(7)), ShortGI: new(true)},
			TX: &wireless.ClientLink{BitrateKbps: 65000, WidthMHz: 20, MCS: new(uint64(7)), ShortGI: new(false)}},
		{RadioID: "radio0", Interface: "ap0", MAC: "02:00:00:00:00:01", SSID: "Z fixture", SignalDBm: new(-45)},
		{RadioID: "radio1", Interface: "ap1", MAC: "02:00:00:00:00:03", SSID: "A fixture"},
	}, nil
}

func (*reportAP) Neighbors(context.Context) (wireless.Scan, error) {
	return wireless.Scan{Cached: true, Neighbors: []wireless.Neighbor{
		{RadioID: "radio0", BSSID: "02:00:00:00:00:04", FrequencyMHz: new(2437), SSID: new("other-band")},
		{RadioID: "radio1", BSSID: "02:00:00:00:00:05", FrequencyMHz: new(5180), SSID: new("five-gig")},
	}}, nil
}
