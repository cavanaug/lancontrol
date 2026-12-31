package openwrt

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const fixtureUCI = `network.cfg01=bridge-vlan
network.cfg01.device='br-lan'
network.cfg01.vlan='10'
network.cfg01.ports='lan1:u' 'port2:t'
network.cfg01.alias='OFFICE' 'office-alt'
network.guest=bridge-vlan
network.guest.device='br-lan'
network.guest.vlan='0x14'
network.guest.ports='lan1:t port2:t*'
network.guest.alias='' 'Guest'\''s network'
network.local=bridge-vlan
network.local.device='br-lan'
network.local.vlan='30'`

const fixtureKernel = `[
  ["br-lan", [[10,0,null],[20,0,null],[30,0,null]]],
  ["lan1", [[10,6,null],[20,0,null]]],
  ["port2", [[10,0,null],[20,2,null]]],
  ["phy0-ap0", [[10,6,null]]]
]`

func TestWiredInventoryReadsKernelPVIDAndPreservesLocalVLAN(t *testing.T) {
	ports := map[string]dsaPort{"lan1": {bridge: "br-lan", carrier: "1"}, "port2": {bridge: "br-lan", carrier: "0"}}
	got, err := decodeInventory("br-lan", ports, fixtureUCI, fixtureKernel)
	if err != nil {
		t.Fatal(err)
	}
	want := []switches.VLAN{
		{ID: 10, Name: "OFFICE", Tagged: []string{"port2"}, Untagged: []string{"lan1"}},
		{ID: 20, Name: "Guest's network", Tagged: []string{"lan1", "port2"}, Untagged: []string{}},
		{ID: 30, Tagged: []string{}, Untagged: []string{}},
	}
	if !reflect.DeepEqual(got.VLANs, want) {
		t.Fatalf("VLANs = %+v, want %+v", got.VLANs, want)
	}
	for i, vid := range []int{10, 20} {
		port := got.Interfaces[i]
		if port.PVID == nil || *port.PVID != vid || port.LinkUp == nil || *port.LinkUp != (i == 0) {
			t.Fatalf("wrong interface inventory: %+v", port)
		}
	}
}

func TestRejectsConflictingOrIncompleteVLANState(t *testing.T) {
	for _, tc := range []struct {
		name, live, portBridge string
	}{
		{"wired VLAN missing", strings.Replace(fixtureKernel, ",[20,2,null]", "", 1), "br-lan"},
		{"configured port detached", fixtureKernel, "-"},
		{"missing port list", strings.Replace(fixtureKernel, `["port2", [[10,0,null],[20,2,null]]]`, `["port2",null]`, 1), "br-lan"},
		{"duplicate VLAN", strings.Replace(fixtureKernel, "[20,2,null]", "[10,2,null]", 1), "br-lan"},
		{"no verified PVID for explicit PVID", strings.Replace(fixtureKernel, "[20,2,null]", "[20,0,null]", 1), "br-lan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ports := map[string]dsaPort{"lan1": {bridge: "br-lan", carrier: "1"}, "port2": {bridge: tc.portBridge, carrier: "0"}}
			if _, err := decodeInventory("br-lan", ports, fixtureUCI, tc.live); err == nil {
				t.Fatal("accepted incomplete or inconsistent VLAN data")
			}
		})
	}
}

func TestUnassignedPVIDAndUnknownLinkAreOmitted(t *testing.T) {
	status := strings.Replace(fixtureKernel, `["lan1", [[10,6,null]`, `["lan1", [[10,4,null]`, 1)
	ports := map[string]dsaPort{"lan1": {bridge: "br-lan", carrier: "-"}, "port2": {bridge: "br-lan", carrier: "0"}}
	got, err := decodeInventory("br-lan", ports, fixtureUCI, status)
	if err != nil {
		t.Fatal(err)
	}
	if got.Interfaces[0].PVID != nil || got.Interfaces[0].LinkUp != nil {
		t.Fatalf("unexpected inventory for unreported port fields: %+v", got.Interfaces[0])
	}
}

func TestBridgeSelectionDoesNotMergeVLANSpaces(t *testing.T) {
	const topology = "lan1 br-lan 1 1000 full\nport2 br-guest 0 - -\n"
	if _, _, err := selectBridge(topology, ""); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("ambiguous target: %v", err)
	}
	name, ports, err := selectBridge(topology, "br-guest")
	if err != nil || name != "br-guest" || ports["port2"] != (dsaPort{bridge: "br-guest", carrier: "0"}) {
		t.Fatalf("selected %q, %+v: %v", name, ports, err)
	}
}

func TestDSAPortStatusUsesKernelSpeedOnlyWithCarrier(t *testing.T) {
	topology := "lan1 br-lan 1 1000 full\nlan2 br-lan 0 1000 full\nlan3 br-lan 1 100 unknown\nlan4 br-lan 1 -1 unknown\nlan5 br-lan - - -\n"
	_, ports, err := selectBridge(topology, "")
	if err != nil {
		t.Fatal(err)
	}
	var interfaces []switches.Interface
	for _, name := range []string{"lan1", "lan2", "lan3", "lan4", "lan5"} {
		interfaces = append(interfaces, switches.Interface{Port: name})
	}
	status := decodePortStatus(interfaces, ports)
	for i, want := range []string{"1000 Mbps full", "", "100 Mbps", "", ""} {
		if status[i].Negotiated != want {
			t.Errorf("port %s negotiated %q, want %q", status[i].Port, status[i].Negotiated, want)
		}
	}
}

func TestRejectsNonOriginSSHParameters(t *testing.T) {
	for _, address := range []string{
		"ssh://root:pass@ap", "ssh://ap/br-lan/extra", "ssh://ap/?query",
		"ssh://-oProxyCommand", "ssh://ap:0", "ssh://ap/..", "ssh://ap/br-%3B",
	} {
		if _, _, _, _, err := parseTarget(address, ""); !errors.Is(err, switches.ErrInvalidRequest) {
			t.Errorf("%q: %v", address, err)
		}
	}
}
