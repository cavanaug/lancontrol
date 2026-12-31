package switches

import "context"

// VLANSummary is the human VLAN inventory. Status may be unknown. Optional
// Tagging describes port treatment and distinguishes policy from observation.
type VLANSummary struct {
	ID      int
	Name    string
	Status  string
	Ports   []string
	Tagging string
}

type VLANSummaryReader interface {
	VLANSummaries(context.Context) ([]VLANSummary, error)
}

// VLANDefinition is a running VLAN ID/name mapping. It makes no assertion
// about port membership, tagging, or active forwarding.
type VLANDefinition struct {
	ID   int    `json:"vlan_id"`
	Name string `json:"name"`
}

type VLANDefinitionReader interface {
	VLANDefinitions(context.Context) ([]VLANDefinition, error)
}

// RunningConfigSettings groups settings available from one configuration
// snapshot, without uptime, synchronization status or VLAN membership.
type RunningConfigSettings struct {
	System SystemInfo
	NTP    NTPConfig
	Syslog SyslogConfig
	VLANs  []VLANDefinition
}

type RunningConfigReader interface {
	RunningConfigSettings(context.Context) (RunningConfigSettings, error)
}

// VLANPolicy describes configured per-port profiles and their scope, not
// observed VLAN membership. It must not be used to populate VLANReader,
// a switchport PVID, or a forwarding overlay.
type VLANPolicy struct {
	Ports                     []PortVLANPolicy
	DefaultUplinkVLAN         int
	DefaultUplinkVLANIsSet    bool
	CurrentManagementVLAN     int  // Zero means management uses the native uplink.
	ProvisionedManagementVLAN *int // Nil means no override is provisioned.
}

type PortVLANPolicy struct {
	Port, Role, Profile, Mode, Native, Allowed, Source string
}

type VLANPolicyReader interface {
	VLANPolicy(context.Context) (VLANPolicy, error)
}
