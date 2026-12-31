package snmpadapter

import "github.com/cavanaug/lancontrol/internal/switches"

const (
	CounterGroup Group = 1 << 8
	ifEntry            = ".1.3.6.1.2.1.2.2.1."
	ifXEntry           = ".1.3.6.1.2.1.31.1.1.1."
)

type counterColumns struct {
	octets, hcOctets, unicast, nonUnicast, multicast, broadcast, discards, errors string
}

var (
	inCounters = counterColumns{
		octets: ifEntry + "10", hcOctets: ifXEntry + "6", unicast: ifEntry + "11",
		nonUnicast: ifEntry + "12", multicast: ifXEntry + "2", broadcast: ifXEntry + "3",
		discards: ifEntry + "13", errors: ifEntry + "14",
	}
	outCounters = counterColumns{
		octets: ifEntry + "16", hcOctets: ifXEntry + "10", unicast: ifEntry + "17",
		nonUnicast: ifEntry + "18", multicast: ifXEntry + "4", broadcast: ifXEntry + "5",
		discards: ifEntry + "19", errors: ifEntry + "20",
	}
)

func trafficCounterObjects() []mibObject {
	var objects []mibObject
	for _, columns := range []counterColumns{inCounters, outCounters} {
		for _, oid := range []string{columns.octets, columns.hcOctets, columns.unicast, columns.nonUnicast,
			columns.multicast, columns.broadcast, columns.discards, columns.errors} {
			objects = append(objects, object(oid, CounterGroup, false))
		}
	}
	return objects
}

func interfaceCounterMIB(rows []switches.PortCounters, indices map[string]int32) []mibInstance {
	counts := make(map[string]int, len(rows))
	for _, row := range rows {
		counts[row.Port]++
	}
	var values []mibInstance
	for _, row := range rows {
		index := indices[row.Port]
		if index == 0 || counts[row.Port] != 1 || row.Traffic == nil {
			continue
		}
		values = appendTrafficDirection(values, index, inCounters, row.Traffic.In)
		values = appendTrafficDirection(values, index, outCounters, row.Traffic.Out)
	}
	return sortedInstances(values)
}

func appendTrafficDirection(values []mibInstance, index int32, columns counterColumns, data switches.TrafficDirection) []mibInstance {
	if data.HCOctets != nil {
		values = append(values, instance(columns.hcOctets, index, Counter64, *data.HCOctets))
	}
	for _, counter := range []struct {
		oid   string
		value *uint32
	}{
		{columns.octets, data.Octets},
		{columns.unicast, data.Unicast},
		{columns.nonUnicast, data.NonUnicast},
		{columns.multicast, data.Multicast},
		{columns.broadcast, data.Broadcast},
		{columns.discards, data.Discards},
		{columns.errors, data.Errors},
	} {
		if counter.value != nil {
			values = append(values, instance(counter.oid, index, Counter32, *counter.value))
		}
	}
	return values
}
