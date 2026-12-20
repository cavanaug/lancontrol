package trendnetrpc

import (
	"reflect"
	"testing"
)

func TestNativePortBitmap(t *testing.T) {
	got, err := decodePorts("80:80:00:10:00:00:00:00", 28, 8)
	if err != nil || !reflect.DeepEqual(got, []int{1, 9, 28}) {
		t.Fatalf("physical membership: %v, %v", got, err)
	}
	if encoded := encodePorts(got); encoded != "8080001000000000" {
		t.Fatalf("write bitmap: %s", encoded)
	}
	if _, err := decodePorts("00:00:00:08:00:00:00:00", 28, 8); err == nil {
		t.Fatal("logical port must not be mistaken for a physical port")
	}
}

func TestVLANReadbackOnlyAcceptsRequestedUntaggedSideEffects(t *testing.T) {
	oldVLAN := VLAN{ID: 1, Name: "default", Untagged: []int{7, 8}}
	newVLAN := VLAN{ID: 42, Name: "example", Untagged: []int{7}}
	baseline := func() State {
		return State{
			VLANs: map[int]VLAN{1: oldVLAN},
			Interfaces: map[int]Interface{
				7: {Port: 7, PVID: 1},
				8: {Port: 8, PVID: 1},
			},
		}
	}
	fresh := baseline()
	fresh.VLANs[1] = VLAN{ID: 1, Name: "default", Untagged: []int{8}}
	fresh.VLANs[42] = newVLAN
	fresh.Interfaces[7] = Interface{Port: 7, PVID: 42}
	if !matchesVLANWrite(baseline(), fresh, VLAN{}, newVLAN) {
		t.Fatal("the documented untagged/PVID side effect was rejected")
	}
	fresh.Interfaces[8] = Interface{Port: 8, PVID: 42}
	if matchesVLANWrite(baseline(), fresh, VLAN{}, newVLAN) {
		t.Fatal("readback accepted a PVID change on an unrelated port")
	}
	fresh.Interfaces[7] = Interface{Port: 7, PVID: 1}
	fresh.Interfaces[8] = Interface{Port: 8, PVID: 1}
	if matchesVLANWrite(baseline(), fresh, VLAN{}, newVLAN) {
		t.Fatal("readback accepted removal from the port's current PVID VLAN")
	}
}

func TestWriteGuardsAllowLivePortsAndRejectAggregatedOrProtectedPorts(t *testing.T) {
	state := State{
		Interfaces: map[int]Interface{
			1: {Port: 1, LinkKnown: true},
			2: {Port: 2, LinkKnown: true, LinkUp: true},
			3: {Port: 3, LinkKnown: true},
			4: {Port: 4, LinkKnown: true},
			5: {Port: 5},
		},
		LAGs: []LAG{{ID: 1, Members: []int{3}}},
	}
	for _, port := range []int{1, 3, 5} {
		if err := stock.checkPorts(state, []int{port}, nil); err == nil {
			t.Errorf("guard accepted port %d", port)
		}
	}
	if err := stock.checkPorts(state, []int{2, 4}, nil); err != nil {
		t.Fatalf("live and disconnected standalone ports: %v", err)
	}
}
