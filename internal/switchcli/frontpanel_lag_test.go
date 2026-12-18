package switchcli

import (
	"bytes"
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestFrontPanelLAGOneShotTRENDnetRPC(t *testing.T) {
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		name, right, wantLegend string
	}{
		{"matching member descriptions", "right lag.desc-NAS bundle", "1: NAS bundle"},
		{"conflicting member descriptions", "right lag.desc-Other bundle", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newAPITRENDnet(t)
			fixture.lagDescriptions = map[int]string{
				1: "Unrelated physical port", 2: "left lag.desc-NAS bundle", 3: tc.right,
			}
			server := httptest.NewServer(fixture)
			defer server.Close()
			var out, stderr bytes.Buffer
			args := []string{"command", "--host", server.URL, "--username", "admin", "show", "visual", "lagg"}
			if err := run(t.Context(), args, nil, &out, &stderr); err != nil {
				t.Fatalf("show visual lagg: %v (%s)", err, stderr.String())
			}
			text := out.String()
			// Ports 2 and 3 are configured; only port 2 forwards. The
			// canonical group ID is 1, while its description row uses po1.
			if !strings.Contains(text, " LAGG ") || strings.Count(text, "▌  1 ▐") != 2 ||
				!strings.Contains(text, "▌    ▐ ▌  1 ▐") || strings.Contains(text, "po1") {
				t.Errorf("expected canonical ID in both member jacks and a blank ungrouped jack:\n%s", text)
			}
			if tc.wantLegend != "" && !strings.Contains(text, tc.wantLegend) {
				t.Errorf("missing %q:\n%s", tc.wantLegend, text)
			}
			if (tc.wantLegend == "" && strings.Contains(text, "bundle")) || strings.Contains(text, "Unrelated physical port") {
				t.Errorf("unexpected LAG description:\n%s", text)
			}
			if fixture.writeCount() != 0 {
				t.Fatal("visual read attempted a write")
			}
		})
	}
}

func TestFrontPanelLAGUsesDescriptionRatherThanGroupName(t *testing.T) {
	var out bytes.Buffer
	dev := testLAGDescriptions{}
	c := console{out: &out, device: &switches.Connection{
		Session: testPanelTelnet{}, Services: switches.Services{
			Status: testPortDescriptions{{Port: "g1"}, {Port: "g2"}},
			LAG:    dev, InterfaceDescRead: dev,
		},
	}}
	if err := c.execute(t.Context(), strings.Fields("show visual lagg")); err != nil {
		t.Fatal(err)
	}
	if text := out.String(); !strings.Contains(text, `l1: Lab "Backup"`) ||
		!strings.Contains(text, "▌ l1 ▐ ▌    ▐") || strings.Contains(text, "labgroup") {
		t.Fatalf("expected the native description and canonical ID:\n%s", text)
	}
}

type testPanelLAGs []switches.LAG

func (lags testPanelLAGs) LinkAggregation(context.Context) ([]switches.LAG, error) {
	return lags, nil
}

func TestFrontPanelLAGKeepsLongIDsWithoutDescriptions(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{
			Status: testPortDescriptions{{Port: "1"}, {Port: "2", LinkUp: new(true), Negotiated: "1G"}, {Port: "3"}},
			LAG: testPanelLAGs{
				{ID: "Trunk1", Members: []string{"1", "3"}, Name: "native name"},
				{ID: "Trunk2", Name: "empty slot", ActiveMembers: []string{"2"}},
			},
		},
	}}
	if err := c.execute(t.Context(), strings.Fields("show visual lagg")); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "▌Trunk1▐ ▌    ▐ ▌Trunk1▐") ||
		strings.Count(text, "Trunk1") != 3 || strings.Contains(text, "Trunk2") ||
		strings.Contains(text, "native name") {
		t.Fatalf("expected full IDs for configured members and an ID-only legend:\n%s", text)
	}
}
