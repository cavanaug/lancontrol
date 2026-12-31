package trendnetedge

import (
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockManagementIPv4Preview(t *testing.T) {
	f, target := newFixture(t, 5)
	conn := openFixture(t, target)
	if conn.ManagementIPv4Plan == nil {
		t.Fatal("matched draft is missing the management preview")
	}
	ctx := t.Context()
	address := "192.0.2.10/24"
	request := switches.Mutation{Resource: "management_ipv4", Action: "update", ManagementIPv4: &switches.ManagementIPv4Intent{Address: &address}}
	planned, err := conn.Mutate(ctx, request, false)
	if err != nil || !planned.Changed {
		t.Fatalf("static preview = %+v, %v", planned, err)
	}
	after := planned.After.(switches.ManagementIPv4)
	if after.Interface != "Vlan1" || after.Effective != nil || after.Configured == nil ||
		after.Configured.Address != address || after.Configured.Gateway != "192.0.2.1" {
		t.Fatalf("static preview lost retained settings or invented effective settings: %+v", after)
	}
	mode := "dhcp"
	planned, err = conn.ManagementIPv4Plan.PlanManagementIPv4(ctx, switches.ManagementIPv4Intent{Mode: &mode})
	if err != nil || !planned.Changed {
		t.Fatalf("DHCP preview = %+v, %v", planned, err)
	}
	after = planned.After.(switches.ManagementIPv4)
	if after.Mode != "dhcp" || after.Configured != nil || after.Effective != nil {
		t.Fatalf("DHCP preview = %+v", after)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writes != 0 || f.ipv4 != "[0,'192.0.2.4','255.255.255.0','192.0.2.1',7]" {
		t.Fatal("preview changed the device")
	}
}

func TestStockManagementIPv4Write(t *testing.T) {
	f, target := newFixture(t, 8)
	conn := openFixture(t, target)
	for _, intent := range []*switches.ManagementIPv4Intent{
		{Address: new("192.0.2.4/25"), Gateway: new("192.0.2.2")},
		{Mode: new(switches.IPv4DHCP)},
	} {
		result, err := conn.Mutate(t.Context(), switches.Mutation{
			Resource: "management_ipv4", Action: "update", ManagementIPv4: intent,
		}, true)
		if err != nil || !result.Changed || result.Verification != "verified" {
			t.Fatalf("apply = %+v, %v", result, err)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writes != 2 || f.ipv4 != "[1,'192.0.2.4','255.255.255.128','192.0.2.2',7]" {
		t.Fatalf("writes = %d, IPv4 = %s", f.writes, f.ipv4)
	}
}

func TestStockManagementIPv4PreviewRejectsUnsupportedState(t *testing.T) {
	f, target := newFixture(t, 8)
	conn := openFixture(t, target)
	if conn.ManagementIPv4Plan == nil {
		t.Fatal("matched draft is missing the management preview")
	}
	ctx := t.Context()
	dns := []string{"192.0.2.53"}
	gateway, broadcast, reserved, mode := "192.0.3.1", "192.0.2.255/24", "192.0.0.10/24", "dhcp"
	none := ""
	stale := switches.ManagementIPv4{Mode: "dhcp"}
	for _, test := range []struct {
		name   string
		intent switches.ManagementIPv4Intent
		want   error
	}{
		{"DNS unsupported", switches.ManagementIPv4Intent{NameServers: &dns}, switches.ErrUnsupported},
		{"off-subnet gateway", switches.ManagementIPv4Intent{Gateway: &gateway}, switches.ErrInvalidRequest},
		{"broadcast address", switches.ManagementIPv4Intent{Address: &broadcast}, switches.ErrInvalidRequest},
		{"firmware reserved address", switches.ManagementIPv4Intent{Address: &reserved, Gateway: &none}, switches.ErrInvalidRequest},
		{"stale baseline", switches.ManagementIPv4Intent{Mode: &mode, Expected: &stale}, switches.ErrConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := conn.ManagementIPv4Plan.PlanManagementIPv4(ctx, test.intent); !errors.Is(err, test.want) {
				t.Fatalf("preview = %v; want %v", err, test.want)
			}
		})
	}
	f.mu.Lock()
	f.ipv4 = "[0,'192.0.2.4','255.255.255.0','192.0.2.1',4]"
	f.mu.Unlock()
	if _, err := conn.ManagementIPv4Plan.PlanManagementIPv4(ctx, switches.ManagementIPv4Intent{Mode: &mode}); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("preview with an out-of-range retained DHCP retry time = %v", err)
	}
}
