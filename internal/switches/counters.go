package switches

import "strconv"

// TrafficCounters retain individual measurements from a qualified native
// counter table. The legacy good/bad totals have profile-specific semantics.
type TrafficCounters struct {
	In  TrafficDirection `json:"in"`
	Out TrafficDirection `json:"out"`
}

// TrafficDirection uses nil for an unsupported or unreported measurement.
// HCOctets is a native high-capacity counter; Octets is the low 32-bit value.
type TrafficDirection struct {
	Octets     *uint32 `json:"octets,omitempty"`
	HCOctets   *uint64 `json:"hc_octets,omitempty"`
	Unicast    *uint32 `json:"unicast_packets,omitempty"`
	NonUnicast *uint32 `json:"non_unicast_packets,omitempty"`
	Multicast  *uint32 `json:"multicast_packets,omitempty"`
	Broadcast  *uint32 `json:"broadcast_packets,omitempty"`
	Discards   *uint32 `json:"discards,omitempty"`
	Errors     *uint32 `json:"errors,omitempty"`
}

// TrafficErrorTotals projects native, qualified packet-error totals into
// their modulo-2^32 representation.
func TrafficErrorTotals(receive, transmit uint64) *TrafficCounters {
	return &TrafficCounters{
		In:  TrafficDirection{Errors: new(uint32(receive))},
		Out: TrafficDirection{Errors: new(uint32(transmit))},
	}
}

func ParseCounter32(text string) *uint32 {
	value, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return nil
	}
	return new(uint32(value))
}
