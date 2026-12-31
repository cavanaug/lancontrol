package switchcli

import (
	"errors"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestManagementIPv4ApplyContract(t *testing.T) {
	route, _, err := findAPIRoute("PATCH", "/management/ipv4")
	if err != nil || route.PreviewOnly {
		t.Fatalf("PATCH /management/ipv4 cannot dispatch apply: %v", err)
	}
	args := []string{"--host", "192.0.2.10", "--apply", "--verify-address", "192.0.2.30", "--data", `{"mode":"dhcp"}`}
	if _, err := parseAPIFlags(route, args); err != nil {
		t.Fatalf("DHCP verification address rejected: %v", err)
	}
	args[2] = "--dry-run"
	if _, err := parseAPIFlags(route, args); err == nil {
		t.Fatal("preview accepts a verification address")
	}
	if _, err := parseSessionMutation("patch", "/management/ipv4", []byte(`{"mode":"dhcp"}`), false); !errors.Is(err, switchclient.ErrUnsupported) {
		t.Fatalf("address change can be staged in a JSON Lines session: %v", err)
	}
}

func TestManagementIPv4ReconnectWarning(t *testing.T) {
	before := switches.ManagementIPv4{Mode: switches.IPv4Static,
		Configured: &switches.IPv4Network{Address: "192.0.2.10/24", Gateway: "192.0.2.1"}}
	for _, tc := range []struct {
		name   string
		intent switches.ManagementIPv4Intent
		want   string
	}{
		{"new address", switches.ManagementIPv4Intent{Address: new("192.0.2.20/24")}, "192.0.2.20"},
		{"DHCP", switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP)}, "DHCP"},
		{"prefix only", switches.ManagementIPv4Intent{Address: new("192.0.2.10/25")}, ""},
		{"gateway only", switches.ManagementIPv4Intent{Gateway: new("192.0.2.2")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warning := managementIPv4ReconnectWarning(&before, tc.intent)
			if tc.want == "" {
				if warning.Code != "" {
					t.Fatalf("unexpected reconnect warning: %+v", warning)
				}
			} else if warning.Code != "management_ipv4_reconnect" || !strings.Contains(warning.Message, tc.want) ||
				!strings.Contains(strings.ToLower(warning.Message), "reconnect") || len(warning.Ports) != 0 {
				t.Fatalf("reconnect warning: %+v", warning)
			}
		})
	}
}
