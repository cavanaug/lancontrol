package arubainstant

import (
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestRFReportSharesInventoryAndKeepsSurveyRecheck(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{
		showClients: clientFixture(), showARMSummary: armSummaryFixture,
		showAPMonitor: neighborFixture(neighborFixtureRow("02:00:00:00:00:04", "Fixture", "5GHz/36E/80MHz/HE")),
	}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	caps, _ := ap.Capabilities(t.Context())
	want := []string{showMode, showAPs, showBSS, instantRFAudit, showARMSummary, showMode, showAPs, showAPMonitor, showClients}
	for range 2 {
		f.commands = nil
		report, err := wireless.ReadRFReport(t.Context(), ap, caps)
		if err != nil || len(report.Radios) != 2 || report.Survey == nil || report.Clients == nil || report.Neighbors == nil || len(report.Unavailable) != 0 {
			t.Fatalf("incomplete RF report: %+v, %v", report, err)
		}
		if !slices.Equal(f.commands, want) {
			t.Fatalf("RF report native calls = %v; want %v", f.commands, want)
		}
	}
}

func TestReadVerifiedWirelessTelemetry(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{
		showClients:         clientFixture(),
		showAPMonitor:       neighborFixture(neighborFixtureRow("02:00:00:00:00:04", "Fixture", "5GHz/36E/80MHz/HE")),
		showAllowedChannels: allowedChannelsFixture,
	}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	caps, err := ap.Capabilities(t.Context())
	if err != nil || !caps.Clients || !caps.Neighbors || !caps.Regulatory || !caps.Survey || caps.Scan || caps.ClientDisconnect || caps.RegulatoryWrite {
		t.Fatalf("unexpected telemetry coverage: %+v, %v", caps, err)
	}
	clients, err := ap.Clients(t.Context())
	if err != nil || clients == nil || len(clients) != 0 {
		t.Fatalf("clients=%+v, %v", clients, err)
	}
	neighbors, err := ap.Neighbors(t.Context())
	if err != nil || !neighbors.Cached || neighbors.Complete || neighbors.Observer != ap.id.Hostname || len(neighbors.Neighbors) != 1 || neighbors.Finished.Before(neighbors.Started) {
		t.Fatalf("neighbors=%+v, %v", neighbors, err)
	}
	country, err := ap.Regulatory(t.Context())
	if err != nil || country.EffectiveCountry != "US" {
		t.Fatalf("regulatory=%+v, %v", country, err)
	}
}
