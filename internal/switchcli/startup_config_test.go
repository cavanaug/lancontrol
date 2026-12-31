package switchcli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type testStartupConfig switches.StartupConfiguration

func (saved testStartupConfig) StartupConfig(context.Context) (switches.StartupConfiguration, error) {
	return switches.StartupConfiguration(saved), nil
}

func TestShowStartupConfigDisplaysSavedState(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{},
		Services: switches.Services{
			StartupConfigRead: testStartupConfig{Slot: "config2", VLANs: []switches.VLAN{
				{ID: 42, Name: "Saved", Untagged: []string{"g7"}},
				{ID: 40, Untagged: []string{"g7"}},
			}},
			Inventory: &runningConfigFixture{inventory: switches.Inventory{
				VLANs: []switches.VLAN{{ID: 42, Name: "live-only"}},
			}},
		},
	}}
	if err := c.execute(t.Context(), strings.Fields("show startup-config")); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "! Partial startup configuration") || !strings.Contains(got, "! Next boot slot: config2\n") ||
		!strings.Contains(got, "vlan 40\n!\nvlan 42\n   name Saved\n") ||
		!strings.Contains(got, "Port g7 has multiple untagged VLANs (40, 42).") ||
		strings.Contains(got, "live-only") || strings.Contains(got, "see show vlan") {
		t.Fatalf("unexpected startup view:\n%s", got)
	}
}

func TestShowStartupConfigDoesNotUseLiveConfig(t *testing.T) {
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{},
		Services: switches.Services{Inventory: &runningConfigFixture{inventory: switches.Inventory{
			VLANs: []switches.VLAN{{ID: 42, Name: "live-only"}},
		}}},
	}}
	err := c.execute(t.Context(), strings.Fields("show startup-config"))
	if err == nil || !strings.Contains(err.Error(), "Unavailable: Lancontrol has not implemented show startup-config") || out.Len() != 0 {
		t.Fatalf("wanted unsupported startup read without live output; got %v, %q", err, &out)
	}
}
