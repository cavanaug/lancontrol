package tplink

import (
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestTL108EManagementIPv4Apply(t *testing.T) {
	f := newWriteFixture(t)
	static := switches.Mutation{Resource: "management_ipv4", Action: "update",
		ManagementIPv4: &switches.ManagementIPv4Intent{
			Mode: new(switches.IPv4Static), Address: new("192.0.2.20/25"), Gateway: new("192.0.2.2"),
		}}
	preview, err := f.connection.Mutate(t.Context(), static, false)
	if err != nil || !preview.Changed || f.writeCount() != 0 {
		t.Fatalf("static preview = %+v, %v", preview, err)
	}
	result := f.mutate(t, static, true, 1)
	if result.Verification != "verified" || result.After.(switches.ManagementIPv4).Configured.Address != "192.0.2.20/25" {
		t.Fatalf("static change = %+v", result)
	}
	f.mutate(t, static, false, 1)
	dhcp := switches.Mutation{Resource: "management_ipv4", Action: "update",
		ManagementIPv4: &switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP)}}
	result = f.mutate(t, dhcp, true, 2)
	if result.Verification != "verified" || result.After.(switches.ManagementIPv4).Mode != switches.IPv4DHCP {
		t.Fatalf("DHCP change = %+v", result)
	}
}

func TestTL108EDHCPAcknowledgmentRequiresNoContradiction(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		name := "contradiction"
		if unavailable {
			name = "unreachable"
		}
		t.Run(name, func(t *testing.T) {
			f := newWriteFixture(t)
			f.mu.Lock()
			f.ignoreWrites, f.rejectManagementRead = !unavailable, unavailable
			f.mu.Unlock()
			dhcp := switches.Mutation{Resource: "management_ipv4", Action: "update",
				ManagementIPv4: &switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP)}}
			result, err := f.connection.Mutate(t.Context(), dhcp, true)
			if unavailable {
				if err != nil || !result.Changed || result.Verification != "acknowledged" || result.After != nil {
					t.Fatalf("unreachable after acknowledgment: %+v, %v", result, err)
				}
			} else if !errors.Is(err, switches.ErrApplyUncertain) {
				t.Fatalf("contradictory readback: %+v, %v", result, err)
			}
			if f.writeCount() != 1 {
				t.Fatalf("applied %d times", f.writeCount())
			}
		})
	}
}
