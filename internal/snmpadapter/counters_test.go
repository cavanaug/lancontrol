package snmpadapter

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestInterfaceCounterMIBProjectsAllQualifiedFieldsAndPreservesZeroes(t *testing.T) {
	rows := []switches.PortCounters{
		{
			Port: "9",
			Traffic: &switches.TrafficCounters{
				In: switches.TrafficDirection{
					Octets:     new(uint32(7)),
					HCOctets:   new(uint64(4294967303)),
					Unicast:    new(uint32(11)),
					NonUnicast: new(uint32(0)),
					Multicast:  new(uint32(2)),
					Broadcast:  new(uint32(3)),
					Discards:   new(uint32(0)),
					Errors:     new(uint32(1)),
				},
				Out: switches.TrafficDirection{
					Octets:     new(uint32(0)),
					HCOctets:   new(uint64(0)),
					Unicast:    new(uint32(17)),
					NonUnicast: new(uint32(5)),
					Multicast:  new(uint32(4)),
					Broadcast:  new(uint32(1)),
					Discards:   new(uint32(6)),
					Errors:     new(uint32(0)),
				},
			},
		},
		// Packet-only qualified fields omit octets without fabricating them.
		{
			Port: "2",
			Traffic: &switches.TrafficCounters{
				In:  switches.TrafficDirection{Unicast: new(uint32(42)), Errors: new(uint32(0))},
				Out: switches.TrafficDirection{Unicast: new(uint32(99))},
			},
		},
		// Legacy good/bad totals without Traffic must not project any IF-MIB counter.
		{Port: "3", TXGood: 1000, TXBad: 4, RXGood: 2000, RXBad: 5},
		// Duplicate and unmapped ports are excluded.
		{Port: "4", Traffic: switches.TrafficErrorTotals(1, 2)},
		{Port: "4", Traffic: switches.TrafficErrorTotals(3, 4)},
		{Port: "missing", Traffic: switches.TrafficErrorTotals(5, 6)},
	}
	indices := map[string]int32{"2": 2, "3": 3, "4": 4, "9": 9}
	got := interfaceCounterMIB(rows, indices)

	want := []Binding{
		{ifEntry + "10.9", Counter32, uint32(7)},
		{ifEntry + "11.2", Counter32, uint32(42)},
		{ifEntry + "11.9", Counter32, uint32(11)},
		{ifEntry + "12.9", Counter32, uint32(0)},
		{ifEntry + "13.9", Counter32, uint32(0)},
		{ifEntry + "14.2", Counter32, uint32(0)},
		{ifEntry + "14.9", Counter32, uint32(1)},
		{ifEntry + "16.9", Counter32, uint32(0)},
		{ifEntry + "17.2", Counter32, uint32(99)},
		{ifEntry + "17.9", Counter32, uint32(17)},
		{ifEntry + "18.9", Counter32, uint32(5)},
		{ifEntry + "19.9", Counter32, uint32(6)},
		{ifEntry + "20.9", Counter32, uint32(0)},
		{ifXEntry + "2.9", Counter32, uint32(2)},
		{ifXEntry + "3.9", Counter32, uint32(3)},
		{ifXEntry + "4.9", Counter32, uint32(4)},
		{ifXEntry + "5.9", Counter32, uint32(1)},
		{ifXEntry + "6.9", Counter64, uint64(4294967303)},
		{ifXEntry + "10.9", Counter64, uint64(0)},
	}
	var bindings []Binding
	for _, value := range got {
		if !slices.Equal(value.arcs, parseOID(value.OID)) {
			t.Errorf("incorrect numeric arcs for %q: %v", value.OID, value.arcs)
		}
		bindings = append(bindings, value.Binding)
	}
	if !reflect.DeepEqual(bindings, want) {
		t.Fatalf("bindings =\n%#v\nwant\n%#v", bindings, want)
	}
}

func TestCounterSubtreesDemandCounterGroupOnGetAndNext(t *testing.T) {
	ports := interfaceMIB([]switchclient.InterfaceStatus{
		{Port: "1", LinkUp: new(true), Negotiated: "1G Full"},
		{Port: "2", LinkUp: new(false)},
	}, map[string]int32{"1": 1, "2": 2})

	cold := View{ports: ports, portsFresh: true}
	for _, oid := range []string{
		ifEntry + "10.1",
		ifEntry + "11.1",
		ifXEntry + "6.1",
	} {
		if got := cold.Get(oid); got.Status != Unavailable || got.Demand != CounterGroup {
			t.Errorf("cold GET %s = %+v, want Unavailable with CounterGroup demand", oid, got)
		}
	}
	for _, root := range []string{
		ifEntry + "10",
		ifEntry + "11",
		ifXEntry + "6",
	} {
		if got := cold.Next(root); got.Status != Unavailable || got.Demand != CounterGroup {
			t.Errorf("cold NEXT %s = %+v, want Unavailable with CounterGroup demand", root, got)
		}
	}
	if got := cold.Next(ifEntry + "8.2"); got.Status != Unavailable || got.Demand != PortGroup|CounterGroup {
		t.Errorf("cold NEXT after ifOperStatus.2 = %+v, want Unavailable demanding PortGroup|CounterGroup", got)
	}

	// Packet-only counters populate ifInUcastPkts without fabricating octets.
	packetOnly := View{
		ports:         ports,
		portsFresh:    true,
		countersFresh: true,
		counters: interfaceCounterMIB([]switches.PortCounters{
			{Port: "1", Traffic: &switches.TrafficCounters{
				In: switches.TrafficDirection{Unicast: new(uint32(55))},
			}},
		}, map[string]int32{"1": 1, "2": 2}),
	}
	if got := packetOnly.Next(ifEntry + "10"); got.Status != Found ||
		got.Binding != (Binding{ifEntry + "11.1", Counter32, uint32(55)}) || got.Demand != CounterGroup {
		t.Errorf("NEXT ifInOctets on packet-only switch = %+v, want ifInUcastPkts.1", got)
	}
	if got := packetOnly.Next(ifEntry + "11"); got.Status != Found ||
		got.Binding != (Binding{ifEntry + "11.1", Counter32, uint32(55)}) || got.Demand != CounterGroup {
		t.Errorf("NEXT ifInUcastPkts on packet-only switch = %+v, want ifInUcastPkts.1", got)
	}
	if got := packetOnly.Next(ifXEntry + "6"); got.Status != Found || got.Binding.OID != ifHighSpeed+".1" {
		t.Errorf("NEXT ifHCInOctets on packet-only switch = %+v, want ifHighSpeed.1", got)
	}
}

func TestTargetColdCounterWalkFetchesPortIndicesAndHandlesUnsupported(t *testing.T) {
	t.Run("capable target warms ports and counters from cold Next demand", func(t *testing.T) {
		var portReads, counterReads atomic.Int32
		target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
			return counterFixtureSession{
				fixtureSession: fixtureSession{
					ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
						portReads.Add(1)
						return []switchclient.InterfaceStatus{{Port: "1"}, {Port: "2"}}, nil
					},
				},
				counters: func() []switches.PortCounters {
					counterReads.Add(1)
					return []switches.PortCounters{
						{Port: "1", Traffic: &switches.TrafficCounters{
							In: switches.TrafficDirection{
								Octets: new(uint32(100)), HCOctets: new(uint64(100)), Unicast: new(uint32(10)),
							},
						}},
						{Port: "2", Traffic: &switches.TrafficCounters{
							In: switches.TrafficDirection{
								Octets: new(uint32(200)), HCOctets: new(uint64(200)), Unicast: new(uint32(20)),
							},
						}},
					}
				},
			}, nil
		})
		lookup := target.View().Next(ifEntry + "10")
		if lookup.Status != Unavailable || lookup.Demand != CounterGroup {
			t.Fatalf("cold NEXT ifInOctets = %+v, want Unavailable with CounterGroup demand", lookup)
		}
		target.Demand(lookup.Demand)
		waitFor(t, func() bool { return target.View().Next(ifEntry+"10").Status == Found })

		view := target.View()
		for _, tc := range []struct {
			root string
			want []Binding
		}{
			{ifEntry + "10", []Binding{
				{ifEntry + "10.1", Counter32, uint32(100)},
				{ifEntry + "10.2", Counter32, uint32(200)},
			}},
			{ifEntry + "11", []Binding{
				{ifEntry + "11.1", Counter32, uint32(10)},
				{ifEntry + "11.2", Counter32, uint32(20)},
			}},
			{ifXEntry + "6", []Binding{
				{ifXEntry + "6.1", Counter64, uint64(100)},
				{ifXEntry + "6.2", Counter64, uint64(200)},
			}},
		} {
			var got []Binding
			cursor := tc.root
			for {
				step := view.Next(cursor)
				if step.Status != Found || !strings.HasPrefix(step.Binding.OID, tc.root+".") {
					break
				}
				got = append(got, step.Binding)
				cursor = step.Binding.OID
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("walk %s = %#v, want %#v", tc.root, got, tc.want)
			}
		}
		if portReads.Load() != 1 || counterReads.Load() != 1 {
			t.Fatalf("cold counter walk made %d port reads and %d counter reads, want 1 each",
				portReads.Load(), counterReads.Load())
		}
	})

	t.Run("unsupported traffic counters publish fresh empty sample", func(t *testing.T) {
		// fixtureSession omits InterfaceTrafficCounters (same as HRUI/TP-Link).
		target := startTarget(t, DefaultRefreshOptions(), func(context.Context) (switchSession, error) {
			return fixtureSession{
				ports: func(context.Context) ([]switchclient.InterfaceStatus, error) {
					return []switchclient.InterfaceStatus{
						{Port: "1", LinkUp: new(true), Negotiated: "1G Full"},
					}, nil
				},
			}, nil
		})
		lookup := target.View().Next(ifEntry + "10")
		if lookup.Status != Unavailable || lookup.Demand != CounterGroup {
			t.Fatalf("cold NEXT ifInOctets = %+v, want Unavailable with CounterGroup demand", lookup)
		}
		target.Demand(lookup.Demand)
		waitFor(t, func() bool { return !target.Health().Counters.LastSuccess.IsZero() })

		if err := target.Health().Counters.LastError; err != nil {
			t.Fatalf("unsupported traffic counters recorded error: %v", err)
		}
		view := target.View()
		for _, oid := range []string{ifEntry + "10.1", ifEntry + "11.1", ifXEntry + "6.1"} {
			if got := view.Get(oid); got.Status != NoSuchInstance {
				t.Errorf("GET %s = %+v, want NoSuchInstance", oid, got)
			}
		}
		if got := view.Next(ifEntry + "10"); got.Status != Found || got.Binding.OID != dot3Duplex+".1" {
			t.Errorf("NEXT ifInOctets = %+v, want %s.1", got, dot3Duplex)
		}
		if got := view.Next(ifXEntry + "6"); got.Status != Found || got.Binding.OID != ifHighSpeed+".1" {
			t.Errorf("NEXT ifHCInOctets = %+v, want %s.1", got, ifHighSpeed)
		}
	})
}
