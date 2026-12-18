package switches

import (
	"context"
	"strings"
)

type MulticastSnoopingGlobal struct {
	Enabled             bool   `json:"enabled"`
	ReportSuppression   *int   `json:"report_suppression,omitempty"`
	Mode                string `json:"mode,omitempty"`
	ValidateIPv4Headers *bool  `json:"validate_ipv4_headers,omitempty"`
}

type MulticastSnoopingVLAN struct {
	ID      int  `json:"id"`
	Enabled bool `json:"enabled"`
	Version int  `json:"version"`
}

type MulticastSnoopingConfig struct {
	Global           MulticastSnoopingGlobal `json:"global"`
	VLANs            []MulticastSnoopingVLAN `json:"vlans"`
	VLANsUnavailable bool                    `json:"vlans_unavailable,omitempty"`
}

// MulticastSnoopingIntent selects exactly one configuration scope. The IGMP
// and MLD readers and writers have independent capabilities and version limits.
type MulticastSnoopingIntent struct {
	Global *MulticastSnoopingGlobalIntent `json:"global,omitempty"`
	VLAN   *MulticastSnoopingVLANIntent   `json:"vlan,omitempty"`
}

type MulticastSnoopingGlobalIntent struct {
	Enabled           *bool                    `json:"enabled,omitempty"`
	ReportSuppression *int                     `json:"report_suppression,omitempty"`
	Expected          *MulticastSnoopingGlobal `json:"-"`
}

type MulticastSnoopingVLANIntent struct {
	ID       int                    `json:"id"`
	Enabled  *bool                  `json:"enabled,omitempty"`
	Version  *int                   `json:"version,omitempty"`
	Expected *MulticastSnoopingVLAN `json:"-"`
}

func (i MulticastSnoopingIntent) Validate() error {
	switch {
	case i.Global != nil && i.VLAN == nil:
		g := i.Global
		if (g.Enabled != nil || g.ReportSuppression != nil) && (g.ReportSuppression == nil || *g.ReportSuppression >= 0) {
			return nil
		}
	case i.Global == nil && i.VLAN != nil:
		v := i.VLAN
		if v.ID >= 1 && v.ID <= 4094 && (v.Enabled != nil || v.Version != nil) && (v.Version == nil || *v.Version > 0) {
			return nil
		}
	}
	return ErrInvalidRequest
}

type IGMPConfigReader interface {
	IGMPConfig(context.Context) (MulticastSnoopingConfig, error)
}

type IGMPConfigWriter interface {
	UpdateIGMP(context.Context, MulticastSnoopingIntent, bool) (Result, error)
}

type MLDConfigReader interface {
	MLDConfig(context.Context) (MulticastSnoopingConfig, error)
}

type MLDConfigWriter interface {
	UpdateMLD(context.Context, MulticastSnoopingIntent, bool) (Result, error)
}

type IGMPGroupsReader interface {
	IGMPGroups(context.Context) ([]MulticastGroup, error)
}

type MLDGroupsReader interface {
	MLDGroups(context.Context) ([]MulticastGroup, error)
}

// MulticastFastLeave is the configured policy of one physical interface.
// IGMP and MLD have independent policies.
type MulticastFastLeave struct {
	Port    string `json:"port"`
	Enabled bool   `json:"enabled"`
}

type MulticastFastLeaveIntent struct {
	Port     string              `json:"port"`
	Enabled  *bool               `json:"enabled"`
	Expected *MulticastFastLeave `json:"-"`
}

func (i MulticastFastLeaveIntent) Validate() error {
	if strings.TrimSpace(i.Port) == "" || i.Enabled == nil {
		return ErrInvalidRequest
	}
	return nil
}

type IGMPFastLeaveReader interface {
	IGMPFastLeave(context.Context) ([]MulticastFastLeave, error)
}

type IGMPFastLeaveWriter interface {
	UpdateIGMPFastLeave(context.Context, MulticastFastLeaveIntent, bool) (Result, error)
}

type MLDFastLeaveReader interface {
	MLDFastLeave(context.Context) ([]MulticastFastLeave, error)
}

type MLDFastLeaveWriter interface {
	UpdateMLDFastLeave(context.Context, MulticastFastLeaveIntent, bool) (Result, error)
}

type DHCPSnoopingGlobal struct {
	Enabled   bool `json:"enabled"`
	MACVerify bool `json:"mac_verify"`
}

type DHCPSnoopingVLAN struct {
	ID      int  `json:"id"`
	Enabled bool `json:"enabled"`
}

type DHCPSnoopingPort struct {
	Port    string `json:"port"`
	Trusted bool   `json:"trusted"`
}

// DHCPSnoopingConfig describes IPv4 snooping policy, independently of learned
// bindings. Port IDs may include logical interfaces when the driver reports them.
type DHCPSnoopingConfig struct {
	Global DHCPSnoopingGlobal `json:"global"`
	VLANs  []DHCPSnoopingVLAN `json:"vlans"`
	Ports  []DHCPSnoopingPort `json:"ports"`
}

type DHCPSnoopingBinding struct {
	VLAN int    `json:"vlan"`
	Port string `json:"port"`
	MAC  string `json:"mac"`
	IP   string `json:"ip"`
}

// DHCPSnoopingIntent selects one global, VLAN, or trust-port update.
type DHCPSnoopingIntent struct {
	Global *DHCPSnoopingGlobalIntent `json:"global,omitempty"`
	VLAN   *DHCPSnoopingVLANIntent   `json:"vlan,omitempty"`
	Port   *DHCPSnoopingPortIntent   `json:"port,omitempty"`
}

type DHCPSnoopingGlobalIntent struct {
	Enabled   *bool               `json:"enabled,omitempty"`
	MACVerify *bool               `json:"mac_verify,omitempty"`
	Expected  *DHCPSnoopingGlobal `json:"-"`
}

type DHCPSnoopingVLANIntent struct {
	ID       int               `json:"id"`
	Enabled  *bool             `json:"enabled,omitempty"`
	Expected *DHCPSnoopingVLAN `json:"-"`
}

type DHCPSnoopingPortIntent struct {
	Port     string            `json:"port"`
	Trusted  *bool             `json:"trusted"`
	Expected *DHCPSnoopingPort `json:"-"`
}

func (i DHCPSnoopingIntent) Validate() error {
	switch {
	case i.Global != nil && i.VLAN == nil && i.Port == nil:
		if i.Global.Enabled != nil || i.Global.MACVerify != nil {
			return nil
		}
	case i.Global == nil && i.VLAN != nil && i.Port == nil:
		if i.VLAN.ID >= 1 && i.VLAN.ID <= 4094 && i.VLAN.Enabled != nil {
			return nil
		}
	case i.Global == nil && i.VLAN == nil && i.Port != nil:
		if strings.TrimSpace(i.Port.Port) != "" && i.Port.Trusted != nil {
			return nil
		}
	}
	return ErrInvalidRequest
}

type DHCPSnoopingConfigReader interface {
	DHCPSnoopingConfig(context.Context) (DHCPSnoopingConfig, error)
}

type DHCPSnoopingConfigWriter interface {
	UpdateDHCPSnooping(context.Context, DHCPSnoopingIntent, bool) (Result, error)
}

type DHCPSnoopingBindingsReader interface {
	DHCPSnoopingBindings(context.Context) ([]DHCPSnoopingBinding, error)
}
