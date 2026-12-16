// Package switches defines the vendor-neutral boundary used by the console.
package switches

import (
	"context"
	"errors"
)

// ErrNoMatch means the unauthenticated probe did not identify this family.
// Authentication failures and unsupported authenticated profiles are terminal.
var ErrNoMatch = errors.New("switch did not match a known driver family")

// ErrSessionExpired is a protocol-confirmed loss of an authenticated session.
var ErrSessionExpired = errors.New("switch session expired")

type Identity struct {
	Brand, Model, Hardware, Firmware string
	Boot                             string
}

// Credentials prompts after a family has recognized its login surface.
type Credentials func(usernameRequired bool) (username, password string, err error)

type Session interface {
	Identity() Identity
	Close()
}

// SessionRenewal is implemented by drivers that can requalify the device and
// replace the authenticated transport in place. Call between operations.
type SessionRenewal interface {
	RenewSession(context.Context, Credentials) error
}

type Connection struct {
	Session
	Family string
	Services
	// Draft marks profiles that still need hardware qualification.
	Draft bool
	// LoginUsername records the selected account when the driver resolves it
	// independently of the credentials callback, including SSH defaults.
	LoginUsername string
	// WriteCapabilityError means discovery could not determine write support.
	// Inventory services may still be usable.
	WriteCapabilityError error
}

// Services are bound by the exact device profile. A nil interface is
// unavailable, even if the underlying family has code for that operation.
type Services struct {
	VLAN               VLANReader
	PortVLAN           PortVLANReader
	VLANEdit           VLANEditor
	PortEdit           PortEditor
	Status             StatusReader
	Counters           CounterReader
	MAC                MACReader
	STP                STPReader
	LAG                LAGReader
	IGMP               IGMPReader
	Loop               LoopReader
	Backup             BackupExporter
	LLDP               LLDPReader
	Inventory          InventoryReader
	VLANWrite          Mutator
	VLANModeWrite      Mutator
	InterfaceWrite     Mutator
	TelnetCLIWrite     Mutator
	SSHCLIWrite        Mutator
	ManagementIPv4Read ManagementIPv4Reader
	ManagementIPv4Plan ManagementIPv4Planner
	ManagementUplink   ManagementUplinkReader
}

type VLAN struct {
	ID       int      `json:"vlan_id"`
	Name     string   `json:"name"`
	Tagged   []string `json:"tagged_ports"`
	Untagged []string `json:"untagged_ports"`
}

type PortVLAN struct {
	Port      string
	PVID      int
	Admission string
}

type VLANReader interface {
	VLANs(context.Context) ([]VLAN, error)
}

type PortVLANReader interface {
	PortVLANs(context.Context) ([]PortVLAN, error)
}

type Plan interface {
	Change() Change
	Check(context.Context) error
	Apply(context.Context) (attempted bool, err error)
}

// Change is the staged delta for one resource. A nil VLAN on one
// side denotes creation or deletion; a zero Change denotes a no-op.
type Change struct {
	BeforeVLAN, AfterVLAN                     *VLAN
	BeforePort, AfterPort                     *PortVLAN
	BeforeManagementIPv4, AfterManagementIPv4 *ManagementIPv4
}

type VLANPlan interface {
	Plan
	SetName(string) error
	SetMembers(tagged bool, ports []string) error
}

type PortPlan interface {
	Plan
	SetPVID(int) error
	SetAdmission(string) error
}

type VLANEditor interface {
	StageVLAN(context.Context, int, bool) (VLANPlan, error)
}

type PortEditor interface {
	StagePort(context.Context, int) (PortPlan, error)
}

type PortLabelEditor interface {
	StagePortLabel(context.Context, string) (PortPlan, error)
}

type SFPModule uint8

const (
	SFPModuleUnknown SFPModule = iota
	SFPModuleFiber
	SFPModuleRJ45
	SFPModuleDAC
)

type PortStatus struct {
	Port, Admin, Speed, Negotiated, FlowControl, ActiveFlow string
	Enabled, LinkUp                                         *bool
	Description                                             *string
	SFPModule                                               SFPModule // Populate only from reported module media.
}

type StatusReader interface {
	PortStatus(context.Context) ([]PortStatus, error)
}

type ManagementUplinkReader interface {
	// ManagementUplink reports a physical port ID, or an empty string if unavailable.
	ManagementUplink(context.Context) (string, error)
}

type PortCounters struct {
	Port, Link                   string
	TXGood, TXBad, RXGood, RXBad uint64
}

type CounterReader interface {
	PortCounters(context.Context) ([]PortCounters, error)
}

type MACEntry struct {
	Address, Type, Port string
	VLAN                int
}

type MACReader interface {
	MACTable(context.Context) ([]MACEntry, error)
}

type STPPort struct {
	Port, State, Role, PathCost, Priority, P2P, Edge string
}

type STPStatus struct {
	Enabled                bool
	Version, Priority      string
	MaxAge, Hello, Forward string
	Ports                  []STPPort
}

type STPReader interface {
	SpanningTree(context.Context) (STPStatus, error)
}

type LAG struct {
	ID, Mode               string
	Members, ActiveMembers []string
}

type LAGReader interface {
	LinkAggregation(context.Context) ([]LAG, error)
}

type MulticastGroup struct {
	Address, Port string
	VLAN          int
}

type IGMPStatus struct {
	Enabled           bool
	Groups            []MulticastGroup
	GroupsUnavailable bool
}

type IGMPReader interface {
	IGMPSnooping(context.Context) (IGMPStatus, error)
}

type LoopStatus struct {
	Mode, Interval, Recovery string
}

type LoopReader interface {
	LoopProtection(context.Context) (LoopStatus, error)
}

type BackupExporter interface {
	NativeBackup(context.Context) ([]byte, error)
}

type Neighbor struct {
	LocalPort, RemotePort, ChassisID, SystemName string
}

type LLDPReader interface {
	LLDPNeighbors(context.Context) ([]Neighbor, error)
}
