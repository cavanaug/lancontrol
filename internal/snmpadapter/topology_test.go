package snmpadapter

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestBridgePortsUseDenseNumbersAndAssignedIfIndices(t *testing.T) {
	indices := map[string]int32{"24": 5, "sfp1": 90000, "lan2": 12}
	numbering := bridgePortNumbers(indices)
	assertTopologyBindings(t, bridgePortsMIB(indices, numbering), []Binding{
		{".1.3.6.1.2.1.17.1.2.0", Integer, int32(3)},
		{".1.3.6.1.2.1.17.1.4.1.1.1", Integer, int32(1)},
		{".1.3.6.1.2.1.17.1.4.1.1.2", Integer, int32(2)},
		{".1.3.6.1.2.1.17.1.4.1.1.3", Integer, int32(3)},
		{".1.3.6.1.2.1.17.1.4.1.2.1", Integer, int32(5)},
		{".1.3.6.1.2.1.17.1.4.1.2.2", Integer, int32(12)},
		{".1.3.6.1.2.1.17.1.4.1.2.3", Integer, int32(90000)},
	})
	if values := bridgePortsMIB(indices, bridgePortNumbers(map[string]int32{"a": 2, "b": 2})); len(values) != 0 {
		t.Fatalf("issued bridge values for ambiguous ifIndex map: %v", values)
	}
}

func TestBridgeFDBUsesFixedLengthMACIndexAndMappedLearnedPorts(t *testing.T) {
	numbering := bridgePortNumbers(map[string]int32{"lan1": 50, "lan4": 85})
	entries := []switches.MACEntry{
		{Address: "02:10:00:ab:ff:00", Port: "lan4", Type: "Dynamic", VLAN: 20},
		{Address: "02-10-00-AB-FF-00", Port: "lan1", Type: "learned", VLAN: 10},
		{Address: "02:02:bd:00:00:07", Port: "lan4", Type: "dynamic"},
		{Address: "02:01:00:00:00:01", Port: "po1", Type: "dynamic"},
		{Address: "02:01:00:00:00:02", Port: "lan1", Type: "static"},
		{Address: "02:01:00:00:00:03", Port: "lan1", Type: "self"},
		{Address: "02:01:00:00:00:04", Port: "lan1"},
		{Address: "01:00:5e:00:00:01", Port: "lan1", Type: "dynamic"},
		{Address: "00:00:00:00:00:00", Port: "lan1", Type: "dynamic"},
		{Address: "02:00:00:00:00:00:00:01", Port: "lan1", Type: "dynamic"},
	}
	assertTopologyBindings(t, bridgeFDBMIB(entries, numbering), []Binding{
		{".1.3.6.1.2.1.17.4.3.1.1.2.2.189.0.0.7", OctetString, "\x02\x02\xbd\x00\x00\x07"},
		{".1.3.6.1.2.1.17.4.3.1.1.2.16.0.171.255.0", OctetString, "\x02\x10\x00\xab\xff\x00"},
		{".1.3.6.1.2.1.17.4.3.1.2.2.2.189.0.0.7", Integer, int32(2)},
		{".1.3.6.1.2.1.17.4.3.1.2.2.16.0.171.255.0", Integer, int32(1)},
		{".1.3.6.1.2.1.17.4.3.1.3.2.2.189.0.0.7", Integer, int32(3)},
		{".1.3.6.1.2.1.17.4.3.1.3.2.16.0.171.255.0", Integer, int32(3)},
	})
}

func TestVLANStaticPortListUsesBridgePortBitsAndVLANIndex(t *testing.T) {
	numbering := bridgePortNumbers(map[string]int32{
		"a": 12, "b": 15, "c": 18, "d": 20, "e": 21, "f": 22, "g": 23, "h": 24, "i": 30, "j": 40,
	})
	entries := []switchclient.VLAN{
		{ID: 100, Name: "Test VLAN", Tagged: []string{"h", "i", "a"}, Untagged: []string{"b", "j"}},
		{ID: 9, Untagged: []string{"a"}},
		{ID: 20},
		{ID: 21, Tagged: []string{"a", "po1"}},
		{ID: 22, Tagged: []string{"a"}, Untagged: []string{"a"}},
		{ID: 23, Tagged: []string{"b"}},
		{ID: 23, Untagged: []string{"b"}},
		{ID: 0, Tagged: []string{"a"}},
		{ID: 4095, Tagged: []string{"a"}},
	}
	assertTopologyBindings(t, staticVLANMIB(entries, numbering), []Binding{
		{".1.3.6.1.2.1.17.7.1.4.3.1.1.100", OctetString, "Test VLAN"},
		{".1.3.6.1.2.1.17.7.1.4.3.1.2.9", OctetString, "\x80\x00"},
		{".1.3.6.1.2.1.17.7.1.4.3.1.2.20", OctetString, "\x00\x00"},
		{".1.3.6.1.2.1.17.7.1.4.3.1.2.100", OctetString, "\xc1\xc0"},
		{".1.3.6.1.2.1.17.7.1.4.3.1.4.9", OctetString, "\x80\x00"},
		{".1.3.6.1.2.1.17.7.1.4.3.1.4.20", OctetString, "\x00\x00"},
		{".1.3.6.1.2.1.17.7.1.4.3.1.4.100", OctetString, "\x40\x40"},
	})
}

func TestLLDPLocalUsesReportedTextAndNamedCapabilityBits(t *testing.T) {
	local := switches.LLDPLocal{
		ChassisID: "02:00:00:00:00:04", SystemName: "closet-1", SystemDescription: "access switch",
		SupportedCapabilities: []string{"Bridge", "router", "wlan-access-point", "docsis-cable-device"},
		EnabledCapabilities:   []string{"bridge"},
	}
	assertTopologyBindings(t, lldpMIB(local), []Binding{
		{".1.0.8802.1.1.2.1.3.3.0", OctetString, "closet-1"},
		{".1.0.8802.1.1.2.1.3.4.0", OctetString, "access switch"},
		{".1.0.8802.1.1.2.1.3.5.0", OctetString, "\x3a"},
		{".1.0.8802.1.1.2.1.3.6.0", OctetString, "\x20"},
	})
	assertTopologyBindings(t, lldpMIB(switches.LLDPLocal{
		SystemName: strings.Repeat("n", 256), SystemDescription: "\xff", SupportedCapabilities: []string{"bridge", "unknown"},
	}), nil)
}

func TestTopologyObjectBoundsIncludeFullIndex(t *testing.T) {
	for _, tt := range []struct {
		maxOID string
		group  Group
	}{
		{".1.0.8802.1.1.2.1.3.3.0", LLDPGroup},
		{".1.3.6.1.2.1.17.1.4.1.2.65535", PortGroup},
		{".1.3.6.1.2.1.17.4.3.1.2.255.255.255.255.255.255", BridgeGroup},
		{".1.3.6.1.2.1.17.7.1.4.3.1.2.4094", VLANGroup},
	} {
		maxArcs := parseOID(tt.maxOID)
		if !slices.ContainsFunc(topologyObjects, func(o mibObject) bool {
			return o.group == tt.group && o.contains(maxArcs) && slices.Equal(o.last, maxArcs)
		}) {
			t.Errorf("missing topology object ending at %s in group %v", tt.maxOID, tt.group)
		}
	}
	if !slices.IsSortedFunc(topologyObjects, func(a, b mibObject) int {
		return slices.Compare(a.prefix, b.prefix)
	}) {
		t.Error("topology object declarations are not in numeric order")
	}
}

func assertTopologyBindings(t *testing.T, got []mibInstance, want []Binding) {
	t.Helper()
	var bindings []Binding
	for _, value := range got {
		if !slices.Equal(value.arcs, parseOID(value.OID)) {
			t.Errorf("incorrect numeric arcs for %q: %v", value.OID, value.arcs)
		}
		bindings = append(bindings, value.Binding)
	}
	if !reflect.DeepEqual(bindings, want) {
		t.Errorf("bindings = %#v, want %#v", bindings, want)
	}
}
