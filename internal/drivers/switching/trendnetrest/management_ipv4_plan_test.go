package trendnetrest

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestStockManagementIPv4Preview(t *testing.T) {
	models := append([]draftFixtureModel{{"TEG-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"}}, draftFixtureModels...)
	for _, model := range models {
		if model.protocol == "" {
			continue
		}
		t.Run(model.model, func(t *testing.T) {
			conn := connectStockReadFixture(t, model, model.overrides(t), nil)
			if conn.ManagementIPv4Plan == nil {
				t.Fatal("missing management IPv4 preview")
			}
			before, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			address := "192.0.2.21/24"
			noDNS := []string{}
			result, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), switches.ManagementIPv4Intent{
				Address: &address, NameServers: &noDNS, Expected: &before,
			})
			want := switches.ManagementIPv4{
				Interface: "Vlan1", Mode: switches.IPv4Static, NameServers: []string{},
				Configured: &switches.IPv4Network{Address: address, Gateway: "192.0.2.1"},
			}
			if err != nil || !result.Changed || !reflect.DeepEqual(result.Before, before) || !reflect.DeepEqual(result.After, want) {
				t.Fatalf("management preview = %#v, error %v", result, err)
			}
			current, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
			if err != nil || !reflect.DeepEqual(current, before) {
				t.Fatalf("running state after preview = %#v, error %v", current, err)
			}

			dhcp := switches.IPv4DHCP
			result, err = conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), switches.ManagementIPv4Intent{Mode: &dhcp})
			want = switches.ManagementIPv4{Interface: "Vlan1", Mode: dhcp, NameServers: []string{}}
			if err != nil || !result.Changed || !reflect.DeepEqual(result.After, want) {
				t.Fatalf("DHCP preview = %#v, error %v", result, err)
			}
		})
	}
}

func TestStockManagementIPv4PreviewRejectsInvalidOrStaleSettings(t *testing.T) {
	model := draftFixtureModels[0]
	conn := connectStockReadFixture(t, model, model.overrides(t), nil)
	if conn.ManagementIPv4Plan == nil {
		t.Fatal("missing management IPv4 preview")
	}
	static, dhcp := switches.IPv4Static, switches.IPv4DHCP
	otherSubnet, subnetID, broadcast := "198.51.100.20/24", "192.0.2.0/24", "192.0.2.255/24"
	selfGateway := "192.0.2.20"
	threeDNS := []string{"192.0.2.53", "192.0.2.54", "192.0.2.55"}
	dns := []string{"192.0.2.53"}
	for _, tc := range []struct {
		name   string
		intent switches.ManagementIPv4Intent
		err    error
	}{
		{"preserved gateway on different subnet", switches.ManagementIPv4Intent{Address: &otherSubnet}, switches.ErrInvalidRequest},
		{"network address", switches.ManagementIPv4Intent{Address: &subnetID}, switches.ErrInvalidRequest},
		{"broadcast address", switches.ManagementIPv4Intent{Address: &broadcast}, switches.ErrInvalidRequest},
		{"same address gateway", switches.ManagementIPv4Intent{Gateway: &selfGateway}, switches.ErrInvalidRequest},
		{"three name servers", switches.ManagementIPv4Intent{NameServers: &threeDNS}, switches.ErrInvalidRequest},
		{"manual DNS while DHCP", switches.ManagementIPv4Intent{Mode: &dhcp, NameServers: &dns}, switches.ErrInvalidRequest},
		{"stale baseline", switches.ManagementIPv4Intent{Mode: &static, Expected: &switches.ManagementIPv4{Mode: dhcp}}, switches.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), tc.intent); !errors.Is(err, tc.err) {
				t.Fatalf("preview error = %v, want %v", err, tc.err)
			}
		})
	}
}

func TestStockManagementIPv4PreviewFromDHCPDoesNotAssumeRetainedValues(t *testing.T) {
	model := draftFixtureModels[0]
	overrides := model.overrides(t)
	overrides[managementIPv4Path] = strings.Replace(managementReply, `"static"`, `"dhcp"`, 1)
	conn := connectStockReadFixture(t, model, overrides, nil)
	if conn.ManagementIPv4Plan == nil {
		t.Fatal("missing management IPv4 preview")
	}
	static, address, clearGateway := switches.IPv4Static, "192.0.2.20/24", ""
	clearDNS := []string{}
	intent := switches.ManagementIPv4Intent{Mode: &static, Address: &address}
	if _, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), intent); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("preview accepted an implicit gateway and DNS: %v", err)
	}
	intent.Gateway, intent.NameServers = &clearGateway, &clearDNS
	result, err := conn.ManagementIPv4Plan.PlanManagementIPv4(t.Context(), intent)
	want := switches.ManagementIPv4{
		Interface: "Vlan1", Mode: static, Configured: &switches.IPv4Network{Address: address}, NameServers: []string{},
	}
	if err != nil || !result.Changed || !reflect.DeepEqual(result.After, want) {
		t.Fatalf("static preview = %#v, error %v", result, err)
	}
}
