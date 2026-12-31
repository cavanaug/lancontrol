package arubainstant

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const instantLLDPDetailFixture = `Interface: eth0, Number of neighbors: 1
------------------------------------------------------------
Chassis id: 02:00:00:02:03:04, Management address: 192.0.2.17
Interface description: 2.5GE1, ID: 2.5GE1, MTU: 9216
Last Update: 2026-12-30 09:53:31
Time to live: 120, Expires in: 105 secs
System capabilities : Bridge
Enabled capabilities: Bridge
System name: lab-switch
System description:
Switch fixture
Link aggregation id: 0
Auto negotiation: Supported, Enabled
Autoneg capability:
10Base-T, HD: yes, FD: yes
Media attached unit type: Not advertised
VLAN:         1, PVID: yes
802.3 Power via MDI not advertised
802.3az EEE not advertised`

func TestStandaloneWiredLLDPNeighbors(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{
		"show ap debug lldp neighbor interface eth0 detail": instantLLDPDetailFixture,
		"show ap debug lldp neighbor interface eth1 detail": "Interface: eth1, Number of neighbors: 0",
	}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	conn := ap.WiredConnection()
	if conn.LLDP == nil {
		t.Fatal("missing verified Standalone LLDP neighbor reader")
	}
	if conn.LLDPRead != nil || conn.LLDPLocal != nil {
		t.Fatal("operational neighbor details do not qualify global LLDP config or identity")
	}
	want := []switches.Neighbor{{LocalPort: "eth0", RemotePort: "2.5GE1", ChassisID: "02:00:00:02:03:04",
		SystemName: "lab-switch", SystemDescription: "Switch fixture", ManagementAddresses: []string{"192.0.2.17"},
		SupportedCapabilities: []string{"Bridge"}, EnabledCapabilities: []string{"Bridge"}}}
	got, err := conn.LLDP.LLDPNeighbors(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("neighbors=%+v error=%v", got, err)
	}
	f.extra["show ap debug lldp neighbor interface eth0 detail"] = "Interface: eth0, Number of neighbors: 0"
	got, err = conn.LLDP.LLDPNeighbors(t.Context())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty neighbor table=%+v error=%v", got, err)
	}
	for _, bad := range []string{
		strings.Replace(instantLLDPDetailFixture, "Interface: eth0", "Interface: eth1", 1),
		strings.Replace(instantLLDPDetailFixture, "neighbors: 1", "neighbors: 2", 1),
		strings.Split(instantLLDPDetailFixture, "System name:")[0],
		strings.Replace(instantLLDPDetailFixture, "Management address: 192.0.2.17", "Management address: invalid", 1),
		"% Parse error",
	} {
		f.extra["show ap debug lldp neighbor interface eth0 detail"] = bad
		if got, err := conn.LLDP.LLDPNeighbors(t.Context()); err == nil || got != nil {
			t.Fatalf("invalid neighbor table returned %+v, %v", got, err)
		}
	}
}
