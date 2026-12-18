package switches

import (
	"context"
	"strings"
)

type StormControl struct {
	Port                 string `json:"port"`
	BroadcastKbps        int    `json:"broadcast_kbps"`
	UnknownMulticastKbps int    `json:"unknown_multicast_kbps"`
	UnknownUnicastKbps   int    `json:"unknown_unicast_kbps"`
}

type StormControlIntent struct {
	Port                 string        `json:"port"`
	BroadcastKbps        *int          `json:"broadcast_kbps,omitempty"`
	UnknownMulticastKbps *int          `json:"unknown_multicast_kbps,omitempty"`
	UnknownUnicastKbps   *int          `json:"unknown_unicast_kbps,omitempty"`
	Expected             *StormControl `json:"-"`
}

func (i StormControlIntent) Validate() error {
	if strings.TrimSpace(i.Port) == "" || i.BroadcastKbps == nil && i.UnknownMulticastKbps == nil && i.UnknownUnicastKbps == nil {
		return ErrInvalidRequest
	}
	for _, rate := range []*int{i.BroadcastKbps, i.UnknownMulticastKbps, i.UnknownUnicastKbps} {
		if rate != nil && *rate < 0 {
			return ErrInvalidRequest
		}
	}
	return nil
}

func (i StormControlIntent) Overlay(before StormControl) StormControl {
	after := before
	if i.BroadcastKbps != nil {
		after.BroadcastKbps = *i.BroadcastKbps
	}
	if i.UnknownMulticastKbps != nil {
		after.UnknownMulticastKbps = *i.UnknownMulticastKbps
	}
	if i.UnknownUnicastKbps != nil {
		after.UnknownUnicastKbps = *i.UnknownUnicastKbps
	}
	return after
}

type StormControlReader interface {
	StormControl(context.Context) ([]StormControl, error)
}

type PortQoS struct {
	Port  string `json:"port"`
	COS   int    `json:"cos"`
	Trust bool   `json:"trust_enabled"`
}

type PortQoSIntent struct {
	Port     string   `json:"port"`
	COS      *int     `json:"cos,omitempty"`
	Trust    *bool    `json:"trust_enabled,omitempty"`
	Expected *PortQoS `json:"-"`
}

func (i PortQoSIntent) Validate() error {
	if strings.TrimSpace(i.Port) == "" || i.COS == nil && i.Trust == nil ||
		i.COS != nil && (*i.COS < 0 || *i.COS > 7) {
		return ErrInvalidRequest
	}
	return nil
}

func (i PortQoSIntent) Overlay(before PortQoS) PortQoS {
	after := before
	if i.COS != nil {
		after.COS = *i.COS
	}
	if i.Trust != nil {
		after.Trust = *i.Trust
	}
	return after
}

type PortQoSReader interface {
	PortQoS(context.Context) ([]PortQoS, error)
}
