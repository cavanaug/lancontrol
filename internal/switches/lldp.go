package switches

import (
	"context"
	"fmt"
)

type LLDPConfig struct {
	Enabled                      bool `json:"enabled"`
	AdvertisementIntervalSeconds int  `json:"advertisement_interval_seconds"`
	HoldMultiplier               int  `json:"hold_multiplier"`
	ReinitDelaySeconds           int  `json:"reinit_delay_seconds"`
	TransmitDelaySeconds         int  `json:"transmit_delay_seconds"`
}

type LLDPIntent struct {
	Enabled                      *bool       `json:"enabled,omitempty"`
	AdvertisementIntervalSeconds *int        `json:"advertisement_interval_seconds,omitempty"`
	HoldMultiplier               *int        `json:"hold_multiplier,omitempty"`
	Expected                     *LLDPConfig `json:"-"`
}

type LLDPConfigReader interface {
	LLDPConfig(context.Context) (LLDPConfig, error)
}

type LLDPLocal struct {
	ChassisID             string   `json:"chassis_id"`
	SystemName            string   `json:"system_name,omitempty"`
	SystemDescription     string   `json:"system_description,omitempty"`
	SupportedCapabilities []string `json:"supported_capabilities,omitempty"`
	EnabledCapabilities   []string `json:"enabled_capabilities,omitempty"`
}

type LLDPLocalReader interface {
	LLDPLocal(context.Context) (LLDPLocal, error)
}

func (i LLDPIntent) Validate() error {
	if i.Enabled == nil && i.AdvertisementIntervalSeconds == nil && i.HoldMultiplier == nil {
		return fmt.Errorf("%w: supply an LLDP setting", ErrInvalidRequest)
	}
	if seconds := i.AdvertisementIntervalSeconds; seconds != nil && *seconds < 1 {
		return fmt.Errorf("%w: LLDP interval must be positive", ErrInvalidRequest)
	}
	if multiplier := i.HoldMultiplier; multiplier != nil && *multiplier < 1 {
		return fmt.Errorf("%w: LLDP hold multiplier must be positive", ErrInvalidRequest)
	}
	return nil
}

func (i LLDPIntent) Overlay(before LLDPConfig) LLDPConfig {
	after := before
	if i.Enabled != nil {
		after.Enabled = *i.Enabled
	}
	if i.AdvertisementIntervalSeconds != nil {
		after.AdvertisementIntervalSeconds = *i.AdvertisementIntervalSeconds
	}
	if i.HoldMultiplier != nil {
		after.HoldMultiplier = *i.HoldMultiplier
	}
	return after
}
