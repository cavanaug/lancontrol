package arubainstant

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const armSummaryFixture = `Channel Summary
---------------
phy-type  channel  retry  phy-err  mac-err  noise  util(Qual)    cov-idx(Total)  intf_idx(Total)
--------  -------  -----  -------  -------  -----  ----------    --------------  ---------------
5GHz      36       0      0        0        93*    4/3/0/0/99    0/0(0)         9/2//0/0(11)
5GHz      40       0      0        0        95     0/0/0/0/100   0/0(0)         0/0//0/0(0)
2.4GHz    1        0      0        0        89     11/5/2/0/96   0/0(0)         38/24//0/0(62)

Columns:util(Qual): ch-util/rx/tx/ext-ch-util/quality
Noise followed by "*" indicates that the last scan on this channel was a split-scan.

HT/VHT Channel Summary
----------------------
`

func TestVerifiedSurveyReportsCachedARMUtilization(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{"show ap arm rf-summary": armSummaryFixture}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	caps, err := ap.Capabilities(t.Context())
	if err != nil || !caps.Survey || caps.Scan {
		t.Fatalf("unexpected capabilities: %+v, %v", caps, err)
	}
	rows, err := ap.Survey(t.Context())
	if err != nil || len(rows) != 3 {
		t.Fatalf("survey: %+v, %v", rows, err)
	}
	for i, want := range []struct {
		id   string
		mhz  int
		used bool
		util float64
	}{{"radio0", 5180, true, 4}, {"radio0", 5200, false, 0}, {"radio1", 2412, true, 11}} {
		row := rows[i]
		if row.RadioID != want.id || row.FrequencyMHz != want.mhz || row.InUse != want.used || row.Utilization == nil || *row.Utilization != want.util || row.NoiseDBm != nil || row.ActiveMS != nil || row.BusyMS != nil || row.RxMS != nil || row.TxMS != nil {
			t.Fatalf("unexpected survey row: %+v", row)
		}
	}
	if n := slices.Index(f.commands, "show ap arm rf-summary"); n < 1 || f.commands[n-1] != "show aps" || len(f.commands) <= n+2 || f.commands[n+1] != "show swarm mode" || f.commands[n+2] != "show aps" {
		t.Fatalf("survey did not bracket cached telemetry with local AP reads: %v", f.commands)
	}
}

func TestSurveyRejectsMalformedOrTruncatedARMSummary(t *testing.T) {
	member, err := parseLocalAP(exampleAPs)
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"duplicate channel": strings.Replace(armSummaryFixture, "5GHz      40", "5GHz      36", 1),
		"unknown band":      strings.Replace(armSummaryFixture, "5GHz      40", "6GHz      40", 1),
		"out of range":      strings.Replace(armSummaryFixture, "4/3/0/0/99", "104/3/0/0/99", 1),
		"short tuple":       strings.Replace(armSummaryFixture, "4/3/0/0/99", "4/3/0/99", 1),
		"missing legend":    strings.Split(armSummaryFixture, "Columns:")[0],
	} {
		t.Run(name, func(t *testing.T) {
			if rows, err := parseARMSurvey(body, member); err == nil || rows != nil {
				t.Fatalf("accepted malformed survey: %+v", rows)
			}
		})
	}
}

type surveyDriftFixture struct {
	*fixture
	afterRead func(*fixture)
}

func (f surveyDriftFixture) Command(ctx context.Context, description, cmd string) (string, error) {
	result, err := f.fixture.Command(ctx, description, cmd)
	if cmd == showARMSummary {
		f.afterRead(f.fixture)
	}
	return result, err
}

func TestSurveyRefusesOperatingScopeDrift(t *testing.T) {
	for name, drift := range map[string]func(*fixture){
		"mode":    func(f *fixture) { f.mode = "Cluster" },
		"channel": func(f *fixture) { f.aps = strings.Replace(f.aps, "36E", "40E", 1) },
		"address": func(f *fixture) { f.aps = strings.Replace(f.aps, "192.0.2.2*", "192.0.2.3*", 1) },
	} {
		t.Run(name, func(t *testing.T) {
			f := stock("Standalone")
			f.extra = map[string]string{showARMSummary: armSummaryFixture}
			ap, err := qualify(t.Context(), surveyDriftFixture{f, drift}, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ap.Close()
			if rows, err := ap.Survey(t.Context()); err == nil || rows != nil {
				t.Fatalf("survey returned samples after %s drift: %+v", name, rows)
			}
		})
	}
}

func TestSurveyUnavailableOutsideStandalone(t *testing.T) {
	for _, mode := range []string{"Cluster", "Single AP"} {
		t.Run(mode, func(t *testing.T) {
			f := stock(mode)
			ap, err := qualify(t.Context(), f, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ap.Close()
			caps, err := ap.Capabilities(t.Context())
			if err != nil || caps.Survey {
				t.Fatalf("advertised survey in %s: %+v, %v", mode, caps, err)
			}
			if rows, err := ap.Survey(t.Context()); err == nil || rows != nil || slices.Contains(f.commands, showARMSummary) {
				t.Fatalf("survey was not rejected before native telemetry in %s", mode)
			}
		})
	}
}
