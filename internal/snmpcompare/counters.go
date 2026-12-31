package main

import (
	"math"
	"math/bits"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type counterSpec struct {
	name   string
	hc     []string
	base   []string
	driver func(switches.PortCounters) (uint64, bool)
}

var counterSpecs = []counterSpec{
	{"ifHCInOctets", []string{ifXEntry + ".6"}, nil, func(p switches.PortCounters) (uint64, bool) {
		if p.Traffic != nil && p.Traffic.In.HCOctets != nil {
			return *p.Traffic.In.HCOctets, true
		}
		return 0, false
	}},
	{"ifHCOutOctets", []string{ifXEntry + ".10"}, nil, func(p switches.PortCounters) (uint64, bool) {
		if p.Traffic != nil && p.Traffic.Out.HCOctets != nil {
			return *p.Traffic.Out.HCOctets, true
		}
		return 0, false
	}},
	{"in_good_packets", []string{ifXEntry + ".7", ifXEntry + ".8", ifXEntry + ".9"},
		[]string{ifEntry + ".11", ifEntry + ".12"}, func(p switches.PortCounters) (uint64, bool) { return p.RXGood, true }},
	{"out_good_packets", []string{ifXEntry + ".11", ifXEntry + ".12", ifXEntry + ".13"},
		[]string{ifEntry + ".17", ifEntry + ".18"}, func(p switches.PortCounters) (uint64, bool) { return p.TXGood, true }},
	trafficCounter("ifInErrors", ifEntry+".14", func(t *switches.TrafficCounters) *uint32 { return t.In.Errors }),
	trafficCounter("ifOutErrors", ifEntry+".20", func(t *switches.TrafficCounters) *uint32 { return t.Out.Errors }),
	trafficCounter("ifInDiscards", ifEntry+".13", func(t *switches.TrafficCounters) *uint32 { return t.In.Discards }),
	trafficCounter("ifOutDiscards", ifEntry+".19", func(t *switches.TrafficCounters) *uint32 { return t.Out.Discards }),
	trafficCounter("ifInUcastPkts", ifEntry+".11", func(t *switches.TrafficCounters) *uint32 { return t.In.Unicast }),
	trafficCounter("ifOutUcastPkts", ifEntry+".17", func(t *switches.TrafficCounters) *uint32 { return t.Out.Unicast }),
	trafficCounter("ifInNUcastPkts", ifEntry+".12", func(t *switches.TrafficCounters) *uint32 { return t.In.NonUnicast }),
	trafficCounter("ifOutNUcastPkts", ifEntry+".18", func(t *switches.TrafficCounters) *uint32 { return t.Out.NonUnicast }),
	trafficCounter("ifInMulticastPkts", ifXEntry+".2", func(t *switches.TrafficCounters) *uint32 { return t.In.Multicast }),
	trafficCounter("ifOutMulticastPkts", ifXEntry+".4", func(t *switches.TrafficCounters) *uint32 { return t.Out.Multicast }),
	trafficCounter("ifInBroadcastPkts", ifXEntry+".3", func(t *switches.TrafficCounters) *uint32 { return t.In.Broadcast }),
	trafficCounter("ifOutBroadcastPkts", ifXEntry+".5", func(t *switches.TrafficCounters) *uint32 { return t.Out.Broadcast }),
}

func trafficCounter(name, oid string, field func(*switches.TrafficCounters) *uint32) counterSpec {
	return counterSpec{name: name, base: []string{oid}, driver: func(p switches.PortCounters) (uint64, bool) {
		if p.Traffic != nil {
			if value := field(p.Traffic); value != nil {
				return uint64(*value), true
			}
		}
		return 0, false
	}}
}

const discontinuity = ifXEntry + ".19"

func (m *comparison) counters(nmap, amap map[string]int) {
	before, after := map[string]switches.PortCounters{}, map[string]switches.PortCounters{}
	for _, p := range m.c.Driver.Counters {
		before[p.Port] = p
	}
	for _, p := range m.c.Driver.FinalCounters {
		after[p.Port] = p
	}
	nAfter, aAfter := newView(m.c.NativeAfter), newView(m.c.AdapterAfter)
	for _, p := range m.c.Driver.Ports {
		first, driverBefore := before[p.Port]
		last, driverAfter := after[p.Port]
		for _, spec := range counterSpecs {
			n, nOID, nOK := counterDelta(spec, m.n, nAfter, nmap[p.Port])
			a, aOID, aOK := counterDelta(spec, m.a, aAfter, amap[p.Port])
			r := m.diagnostic(spec.name, p.Port, nOID, aOID)
			r.Reason = "counter unavailable, sampled too far apart, or reset/wrap cannot be resolved"
			r.NativeASN1, r.AdapterASN1 = m.n.rows[nOID].Syntax, m.a.rows[aOID].Syntax
			if nOK {
				r.NativeDelta = &n
			}
			if aOK {
				r.AdapterDelta = &a
			}
			beforeValue, beforeOK := spec.driver(first)
			afterValue, afterOK := spec.driver(last)
			legacy := spec.name == "in_good_packets" || spec.name == "out_good_packets"
			legacyQualified := m.c.Device.Model == "TEG-3102WS" || m.c.Device.Model == "TEG-3284WS"
			if legacy && !legacyQualified || driverBefore && driverAfter && !beforeOK && !afterOK {
				r.Status, r.Reason = "unsupported", "driver does not establish identical counter semantics for this object"
				m.r = append(m.r, r)
				continue
			}
			if !nOK || !driverBefore || !driverAfter || !beforeOK || !afterOK ||
				afterValue < beforeValue || m.c.Driver.Finished.Sub(m.c.Driver.Started) > 2*m.c.MaxSkew {
				m.r = append(m.r, r)
				continue
			}
			driver := afterValue - beforeValue
			r.DriverDelta = &driver
			if n == 0 || driver == 0 {
				r.Reason = "no counter movement was observed; delta equivalence remains unverified"
				m.r = append(m.r, r)
				continue
			}
			if n > driver {
				r.NativeDriver = "different"
				r.Reason = "native delta exceeds the enclosing driver delta; investigate live timing and counter semantics"
			} else {
				r.NativeDriver = "within_driver_interval"
				r.Reason = "native delta fits inside the enclosing driver sample interval"
				if !aOK && m.a.polled(aOID) && r.AdapterASN1 == "" {
					r.Status, r.Reason = "unsupported", "native delta fits inside driver interval; adapter omits this counter"
				} else if aOK && a == n && n == driver && m.skew(nOID, aOID) &&
					nAfter.when(nOID).Sub(aAfter.when(aOID)).Abs() <= m.c.MaxSkew {
					r.Status, r.Reason = "match", "all three deltas agree with observed movement and comparable sampling windows"
					r.NativeDriver = "match"
					r.DriverAdapter, r.NativeAdapter = "match", "match"
				}
			}
			m.r = append(m.r, r)
		}
	}
}

func counterDelta(spec counterSpec, before, after view, index int) (uint64, string, bool) {
	if index <= 0 {
		return 0, "", false
	}
	if len(spec.hc) != 0 {
		oid := idx(spec.hc[0], index)
		if before.rows[oid].Syntax != "" || len(spec.base) == 0 {
			delta, ok := sumDelta(before, after, spec.hc, index, "Counter64", 64)
			return delta, oid, ok
		}
	}
	oid := idx(spec.base[0], index)
	delta, ok := sumDelta(before, after, spec.base, index, "Counter32", 32)
	return delta, oid, ok
}

func sumDelta(before, after view, columns []string, index int, syntax string, width int) (uint64, bool) {
	disc := idx(discontinuity, index)
	firstReset, firstOK := number(before.rows[disc], "Timeticks", 32)
	lastReset, lastOK := number(after.rows[disc], "Timeticks", 32)
	uptime, uptimeOK := number(before.rows[sysUptime], "Timeticks", 32)
	lastUptime, lastUptimeOK := number(after.rows[sysUptime], "Timeticks", 32)
	if !uptimeOK || !lastUptimeOK || lastUptime < uptime || firstOK != lastOK || firstOK && firstReset != lastReset {
		return 0, false
	}
	var sum uint64
	for _, column := range columns {
		oid := idx(column, index)
		t1, t2 := before.when(oid), after.when(oid)
		elapsed := t2.Sub(t1)
		start, startOK := number(before.rows[oid], syntax, width)
		stop, stopOK := number(after.rows[oid], syntax, width)
		if !startOK || !stopOK || elapsed <= 0 || elapsed > 45*time.Second {
			return 0, false
		}
		if width == 32 && specIsOctets(column) {
			// At 10G a 32-bit octet counter can wrap multiple times
			// within the capture. Never infer an octet delta from it.
			return 0, false
		}
		var delta uint64
		if stop < start {
			if width != 32 || !firstOK || !lastOK {
				return 0, false
			}
			delta = stop + math.MaxUint32 + 1 - start
		} else {
			delta = stop - start
		}
		var carry uint64
		sum, carry = bits.Add64(sum, delta, 0)
		if carry != 0 {
			return 0, false
		}
	}
	return sum, true
}

func specIsOctets(column string) bool {
	return column == ifEntry+".10" || column == ifEntry+".16"
}
