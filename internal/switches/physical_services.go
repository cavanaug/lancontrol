package switches

import (
	"context"
	"strings"
)

type MirrorSession struct {
	ID                 int      `json:"session_id"`
	Enabled            bool     `json:"enabled"`
	DestinationPort    string   `json:"destination_port,omitempty"`
	DestinationIngress bool     `json:"destination_ingress"`
	RXSourcePorts      []string `json:"rx_source_ports"`
	TXSourcePorts      []string `json:"tx_source_ports"`
}

func (s MirrorSession) Equal(other MirrorSession) bool {
	return s.ID == other.ID && s.Enabled == other.Enabled && s.DestinationPort == other.DestinationPort &&
		s.DestinationIngress == other.DestinationIngress && sameMembers(s.RXSourcePorts, other.RXSourcePorts) &&
		sameMembers(s.TXSourcePorts, other.TXSourcePorts)
}

type MirrorIntent struct {
	ID                 int            `json:"session_id"`
	Enabled            *bool          `json:"enabled,omitempty"`
	DestinationPort    *string        `json:"destination_port,omitempty"`
	DestinationIngress *bool          `json:"destination_ingress,omitempty"`
	RXSourcePorts      *[]string      `json:"rx_source_ports,omitempty"`
	TXSourcePorts      *[]string      `json:"tx_source_ports,omitempty"`
	Expected           *MirrorSession `json:"-"`
}

func (i MirrorIntent) Validate() error {
	fields := i.DestinationPort != nil || i.DestinationIngress != nil || i.RXSourcePorts != nil || i.TXSourcePorts != nil
	if i.ID < 1 || (i.Enabled == nil && !fields) || (i.Enabled != nil && !*i.Enabled && fields) ||
		(i.DestinationPort != nil && strings.TrimSpace(*i.DestinationPort) == "") {
		return ErrInvalidRequest
	}
	return nil
}

type PortMirroringReader interface {
	PortMirroring(context.Context) ([]MirrorSession, error)
}

type PortMirroringWriter interface {
	SetPortMirroring(context.Context, MirrorIntent, bool) (Result, error)
}

type PoEConfig struct {
	Port            string `json:"port"`
	Enabled         bool   `json:"enabled"`
	PowerLimitMode  string `json:"power_limit_mode"`
	PowerLimitWatts int    `json:"power_limit_watts"`
	Priority        int    `json:"priority"`
	ScheduleProfile string `json:"schedule_profile,omitempty"`
}

type PoEPort struct {
	PoEConfig
	OperationalEnabled bool    `json:"operational_enabled"`
	Status             string  `json:"status"`
	PowerDrawWatts     float64 `json:"power_draw_watts"`
	// Standard is the qualified PSE standard supported by the physical port.
	// It is independent of negotiated power, configured limits, and live draw.
	Standard PoEStandard `json:"-"`
}

type PoEStandard string

const (
	PoE8023af      PoEStandard = "802.3af"
	PoE8023at      PoEStandard = "802.3at"
	PoE8023bt      PoEStandard = "802.3bt" // Type not independently qualified.
	PoE8023btType3 PoEStandard = "802.3bt type 3"
	PoE8023btType4 PoEStandard = "802.3bt type 4"
)

type PoEIntent struct {
	Port            string     `json:"port"`
	Enabled         *bool      `json:"enabled,omitempty"`
	Priority        *int       `json:"priority,omitempty"`
	PowerLimitWatts *int       `json:"power_limit_watts,omitempty"`
	Expected        *PoEConfig `json:"-"`
}

func (i PoEIntent) Validate() error {
	if strings.TrimSpace(i.Port) == "" || (i.Enabled == nil && i.Priority == nil && i.PowerLimitWatts == nil) ||
		(i.Priority != nil && (*i.Priority < 0 || *i.Priority > 3)) ||
		(i.PowerLimitWatts != nil && *i.PowerLimitWatts < 1) {
		return ErrInvalidRequest
	}
	return nil
}

func (i PoEIntent) Overlay(before PoEConfig) PoEConfig {
	if i.Enabled != nil {
		before.Enabled = *i.Enabled
	}
	if i.Priority != nil {
		before.Priority = *i.Priority
	}
	if i.PowerLimitWatts != nil {
		before.PowerLimitMode, before.PowerLimitWatts = "manual", *i.PowerLimitWatts
	}
	return before
}

type PoEReader interface {
	PoE(context.Context) ([]PoEPort, error)
}

type PoEWriter interface {
	SetPoE(context.Context, PoEIntent, bool) (Result, error)
}
