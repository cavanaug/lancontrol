// Package switches defines the vendor-neutral boundary used by the console.
package switches

import (
	"context"
	"errors"
	"fmt"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/firmware"
)

// ErrNoMatch means the unauthenticated probe did not identify this family.
// Authentication failures and unsupported authenticated profiles are terminal.
var ErrNoMatch = errors.New("switch did not match a known driver family")

// ErrSessionExpired is a protocol-confirmed loss of an authenticated session.
var ErrSessionExpired = errors.New("switch session expired")

// ErrLoginRejected is an explicit rejection by the device's login endpoint.
var ErrLoginRejected = errors.New("switch rejected the login")

type Identity struct {
	Brand, Model, Hardware, Firmware string
	Boot                             string
}

// CheckFirmware applies the current firmware policy before binding services.
// Drivers without cataloged hardware evidence still own their exact gates.
func (id Identity) CheckFirmware() error {
	err := firmware.Check(id.Brand, id.Model, id.Hardware, id.Firmware)
	if err == nil || errors.Is(err, firmware.ErrUnknownRevision) {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrUnsupported, err)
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

// FirmwareFeature identifies a feature with positive or negative native
// evidence for an exact profile, independently of the bound services.
type FirmwareFeature uint32

const (
	FirmwareNTP FirmwareFeature = 1 << iota
	FirmwareLLDP
	FirmwareMirroring
	FirmwareQoS
	FirmwarePortQoS
	FirmwareStormControl
	FirmwareJumboFrames
	FirmwareSyslog
	FirmwareDHCPSnooping
	FirmwareLLDPLocal
	FirmwareLLDPConfig
	FirmwareDAI
	FirmwareLAGConfig
	FirmwareIGMPConfig
	FirmwareLoopConfig
	FirmwareImageBoot
	FirmwarePoE
	FirmwareStartupSave
	FirmwareReboot
	FirmwareCableTest
	FirmwareWebIdleTimeout
)

type Connection struct {
	Session
	Family string
	Services
	FirmwareFeatures    FirmwareFeature // Independently observed in the stock management UI.
	FirmwareLimitations FirmwareFeature // Confirmed absent from the stock management interface.
	// Draft marks profiles that still need hardware qualification.
	Draft bool
	// LoginUsername records the selected account when the driver resolves it
	// independently of the credentials callback, including SSH defaults.
	LoginUsername string
	// WriteCapabilityError means discovery could not determine write support.
	// Inventory services may still be usable.
	WriteCapabilityError error
	// NTPWriteProbeError means discovery could not determine NTP write support.
	NTPWriteProbeError error
	LLDPWriteError     error
	RSTPWriteError     error
	// SyslogCapabilityError records a known restriction on both syslog surfaces.
	SyslogCapabilityError error
	// SyslogWriteError records a known restriction that leaves reads available.
	SyslogWriteError error
}

// Services are bound by the exact device profile. A nil interface is not
// bound for this connection; it does not establish a firmware limitation.
type Services struct {
	ChangeSet              changeset.Service[Mutation]
	ConfigCopyWrites       ConfigCopyWrites
	ConfigDisplayOnly      bool // The wired projection is not a qualified file backup domain.
	RunningConfigRead      RunningConfigReader
	SyslogChangeSet        bool
	ManagementWebChangeSet bool
	AccessVLANChangeSet    changeset.Service[Mutation]
	AccessVLANRead         AccessVLANReader
	TrunkVLANRead          TrunkVLANReader
	TrunkVLANChangeSet     bool // The native ChangeSet accepts TrunkVLAN intents.
	VLAN                   VLANReader
	VLANDefinitionRead     VLANDefinitionReader
	VLANSummaryRead        VLANSummaryReader
	VLANPolicyRead         VLANPolicyReader
	PortVLAN               PortVLANReader
	VLANEdit               VLANEditor
	PortEdit               PortEditor
	PortDescriptionForce   bool
	PortProtectionForce    bool
	Status                 StatusReader
	// StatusOperationalOnly excludes port status from running configuration.
	StatusOperationalOnly  bool
	InterfaceDescRead      InterfaceDescriptionReader
	LogicalDescEdit        LogicalPortDescriptionEditor
	Counters               CounterReader
	TrafficCounters        CounterReader // Supplies individually qualified traffic fields.
	CounterDiscards        bool          // The traffic reader can supply separate discards.
	MAC                    MACReader
	STP                    STPReader
	RSTPConfigRead         RSTPReader
	RSTPConfigWrite        RSTPWriter
	RSTPBridgeWrite        bool
	RSTPProtocolWrite      bool
	BPDUPassthroughRead    BPDUPassthroughReader
	BPDUPassthroughWrite   BPDUPassthroughWriter
	RSTPPortRead           RSTPPortReader
	RSTPPortWrite          RSTPPortWriter
	LAG                    LAGReader
	ConfiguredLAG          LAGMembershipReader
	LAGConfigRead          LinkAggregationConfigReader
	LAGConfigWrite         LAGWriter
	LACPWrite              LACPWriter
	LACPPortWrite          LACPPortWriter
	IGMP                   IGMPReader
	IGMPConfigRead         IGMPConfigReader
	IGMPConfigWrite        IGMPConfigWriter
	IGMPVLANWrite          bool
	IGMPGroupsRead         IGMPGroupsReader
	IGMPFastLeaveRead      IGMPFastLeaveReader
	IGMPFastLeaveWrite     IGMPFastLeaveWriter
	MLDConfigRead          MLDConfigReader
	MLDConfigWrite         MLDConfigWriter
	MLDGroupsRead          MLDGroupsReader
	MLDFastLeaveRead       MLDFastLeaveReader
	MLDFastLeaveWrite      MLDFastLeaveWriter
	DHCPConfigRead         DHCPSnoopingConfigReader
	DHCPConfigWrite        DHCPSnoopingConfigWriter
	DHCPBindingsRead       DHCPSnoopingBindingsReader
	Loop                   LoopReader
	LoopConfigRead         LoopDetectionReader
	LoopConfigWrite        LoopDetectionWriter
	LoopModeWrite          bool
	LoopPortsRead          LoopDetectionPortsReader
	JumboFrames            JumboFrameReader
	MirroringRead          PortMirroringReader
	MirroringWrite         PortMirroringWriter
	MirroringRetainsConfig bool // Disabling a session keeps its destination and sources.
	PoERead                PoEReader
	PoEWrite               PoEWriter
	Backup                 BackupExporter
	LLDP                   LLDPReader
	LLDPLocal              LLDPLocalReader
	LLDPRead               LLDPConfigReader
	LLDPWrite              Mutator
	LLDPChangeSet          bool
	StormControlRead       StormControlReader
	StormControlWrite      Mutator
	PortQoSRead            PortQoSReader
	PortQoSWrite           Mutator
	QoSGlobalRead          QoSGlobalReader
	QoSGlobalWrite         QoSGlobalWriter
	MSTPRead               MSTPReader
	MSTPRegionWrite        MSTPRegionWriter
	MSTPInstanceWrite      MSTPInstanceWriter
	DAIRead                DAIReader
	DAIWrite               DAIWriter
	Inventory              InventoryReader
	VLANWrite              Mutator
	VLANModeWrite          Mutator
	InterfaceWrite         Mutator
	PortIsolationWrite     bool
	TelnetCLIWrite         Mutator
	SSHCLIWrite            Mutator
	ManagementIPv4Read     ManagementIPv4Reader
	ManagementIPv4Plan     ManagementIPv4Planner
	ManagementIPv4Write    ManagementIPv4Writer
	ManagementIPv6Read     ManagementIPv6Reader
	ManagementWebRead      ManagementWebReader
	ManagementWebWrite     ManagementWebWriter
	ManagementUplink       ManagementUplinkReader
	SystemInfoRead         SystemInfoReader
	SNMPRead               SNMPReader
	NTPRead                NTPReader
	NTPWrite               NTPWriter
	SyslogRead             SyslogReader
	SyslogWrite            Mutator
	FirmwareBootRead       FirmwareBootReader
	FirmwareBootWrite      Mutator
	FirmwareImagesRead     FirmwareImagesReader
	FirmwareUpgrade        FirmwareUpgrader
	ConfigBootRead         ConfigurationBootReader
	ConfigBootWrite        Mutator
	StartupConfigRead      StartupConfigReader
	StartupSave            StartupSaver
	Reboot                 Rebooter
	CableTest              CableTester
	SNMPWrite              SNMPWriter
	SystemSettingsWrite    SystemSettingsWriter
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
	Isolated  *bool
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
	BeforeLLDP, AfterLLDP                     *LLDPConfig
	BeforeStormControl, AfterStormControl     *StormControl
	BeforePortQoS, AfterPortQoS               *PortQoS
	BeforeSettings, AfterSettings             *[]string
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
	SFPModuleEmpty // The device explicitly reports no module.
)

type PortStatus struct {
	Port, Admin, Speed, Negotiated, FlowControl, ActiveFlow string
	Enabled, LinkUp                                         *bool
	Description                                             *string
	SFPModule                                               SFPModule // Reported module media or confirmed absence.
}

type StatusReader interface {
	PortStatus(context.Context) ([]PortStatus, error)
}

type InterfaceDescriptionReader interface {
	// InterfaceDescriptions reports descriptions and status for physical and logical interfaces.
	InterfaceDescriptions(context.Context) ([]PortStatus, error)
}

// LogicalPortDescriptionEditor supplies the baseline for a description-only
// draft on a supported logical interface. Other interface labels return ErrNotFound.
type LogicalPortDescriptionEditor interface {
	LogicalPortDescription(context.Context, string) (LogicalDescription, error)
}

type ManagementUplinkReader interface {
	// ManagementUplink reports a physical port ID, or an empty string if unavailable.
	ManagementUplink(context.Context) (string, error)
}

type PortCounters struct {
	Port    string           `json:"port"`
	Link    string           `json:"link,omitempty"`
	TXGood  uint64           `json:"tx_good"`
	TXBad   uint64           `json:"tx_bad"`
	RXGood  uint64           `json:"rx_good"`
	RXBad   uint64           `json:"rx_bad"`
	Traffic *TrafficCounters `json:"traffic,omitempty"`
}

type CounterReader interface {
	PortCounters(context.Context) ([]PortCounters, error)
}

type MACEntry struct {
	Address string `json:"address"`
	Type    string `json:"type,omitempty"`
	Port    string `json:"port"`
	VLAN    int    `json:"vlan_id,omitempty"`
}

type MACReader interface {
	MACTable(context.Context) ([]MACEntry, error)
}

type STPPort struct {
	Port     string `json:"port"`
	State    string `json:"state,omitempty"`
	Role     string `json:"role,omitempty"`
	PathCost string `json:"path_cost,omitempty"`
	Priority string `json:"priority,omitempty"`
	P2P      string `json:"point_to_point,omitempty"`
	Edge     string `json:"edge,omitempty"`
	// Drivers populate these kinds without changing the reported text.
	RoleKind  STPPortRole  `json:"-"`
	StateKind STPPortState `json:"-"`
}

type STPStatus struct {
	Enabled      bool      `json:"enabled"`
	Version      string    `json:"protocol,omitempty"`
	Priority     string    `json:"priority,omitempty"`
	MaxAge       string    `json:"max_age,omitempty"`
	Hello        string    `json:"hello_time,omitempty"`
	Forward      string    `json:"forward_delay,omitempty"`
	BridgeID     string    `json:"bridge_id,omitempty"`
	RootBridgeID string    `json:"root_bridge_id,omitempty"`
	RootPort     string    `json:"root_port,omitempty"`
	RootPathCost *uint32   `json:"root_path_cost,omitempty"`
	Ports        []STPPort `json:"ports"`
}

type STPReader interface {
	SpanningTree(context.Context) (STPStatus, error)
}

type LAG struct {
	ID, Name, Mode         string
	Members, ActiveMembers []string
	LogicalPort            string // Interface identifier when different from ID.
	ChannelGroup           int    // Numeric EOS group when the profile maps a native ID.
	LACPRole               LACPRole
}

type LAGReader interface {
	LinkAggregation(context.Context) ([]LAG, error)
}

type LAGMembershipReader interface {
	ConfiguredLAGs(context.Context) ([]LAG, error)
}

type MulticastGroup struct {
	Address string `json:"address"`
	Port    string `json:"port"`
	VLAN    int    `json:"vlan_id,omitempty"`
}

type IGMPStatus struct {
	Enabled           bool             `json:"enabled"`
	Groups            []MulticastGroup `json:"groups"`
	GroupsUnavailable bool             `json:"groups_unavailable,omitempty"`
}

type IGMPReader interface {
	IGMPSnooping(context.Context) (IGMPStatus, error)
}

type LoopStatus struct {
	Mode     string           `json:"mode,omitempty"`
	Interval string           `json:"detection_interval,omitempty"`
	Recovery string           `json:"recovery_interval,omitempty"`
	Ports    []LoopPortStatus `json:"ports,omitempty"`
}

type LoopPortStatus struct {
	Port  string `json:"port"`
	State string `json:"state"`
}

type LoopReader interface {
	LoopProtection(context.Context) (LoopStatus, error)
}

type JumboFrameConfig struct {
	FrameSizeBytes int `json:"frame_size_bytes"`
}

type JumboFrameReader interface {
	JumboFrames(context.Context) (JumboFrameConfig, error)
}

type BackupExporter interface {
	NativeBackup(context.Context) ([]byte, error)
}

type Neighbor struct {
	LocalPort             string   `json:"local_port"`
	RemotePort            string   `json:"neighbor_port_id,omitempty"`
	ChassisID             string   `json:"neighbor_chassis_id,omitempty"`
	SystemName            string   `json:"neighbor_system_name,omitempty"`
	SystemDescription     string   `json:"neighbor_system_description,omitempty"`
	ManagementAddresses   []string `json:"management_addresses,omitempty"`
	SupportedCapabilities []string `json:"supported_capabilities,omitempty"`
	EnabledCapabilities   []string `json:"enabled_capabilities,omitempty"`
}

type LLDPReader interface {
	LLDPNeighbors(context.Context) ([]Neighbor, error)
}
