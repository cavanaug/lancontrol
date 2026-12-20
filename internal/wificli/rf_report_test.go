package wificli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/wireless"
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
		return nil, wireless.Unavailable("fixture survey failed")
	}
	return []wireless.Survey{
		{RadioID: "radio0", FrequencyMHz: 2437, NoiseDBm: new(-90), InUse: true},
		{RadioID: "radio1", FrequencyMHz: 5180, NoiseDBm: new(-96), ActiveMS: new(uint64(400)), BusyMS: new(uint64(100)),
			RxMS: new(uint64(40)), TxMS: new(uint64(20)), Utilization: new(25.0), InUse: true},
	}, nil
}

func (*reportAP) Clients(context.Context) ([]wireless.Client, error) {
	return []wireless.Client{
		{RadioID: "radio0", Interface: "ap0", MAC: "02:00:00:00:00:01", SignalDBm: new(-45)},
		{RadioID: "radio1", Interface: "ap1", MAC: "02:00:00:00:00:02", SignalDBm: new(-63)},
		{RadioID: "radio1", Interface: "ap1", MAC: "02:00:00:00:00:03"},
	}, nil
}

func (*reportAP) Neighbors(context.Context) (wireless.Scan, error) {
	return wireless.Scan{Cached: true, Neighbors: []wireless.Neighbor{
		{RadioID: "radio0", BSSID: "02:00:00:00:00:04", FrequencyMHz: new(2437), SSID: new("other-band")},
		{RadioID: "radio1", BSSID: "02:00:00:00:00:05", FrequencyMHz: new(5180), SSID: new("five-gig")},
	}}, nil
}
