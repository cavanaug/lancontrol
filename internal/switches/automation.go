package switches

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
)

var (
	ErrInvalidRequest = errors.New("invalid switch request")
	ErrNotFound       = errors.New("switch resource not found")
	ErrUnsupported    = errors.New("unsupported switch operation or profile")
	ErrConflict       = errors.New("switch state conflicts with the request")
	ErrApplyUncertain = errors.New("switch write attempted; reread running state before retrying")
)

// ConflictError carries a known guard or dependency without exposing native
// device messages through the API. Port and VLAN identify related state.
type ConflictError struct {
	Reason  string
	Message string
	Port    string
	VLAN    int
}

func (e *ConflictError) Error() string { return fmt.Sprintf("%s: %s", ErrConflict, e.Message) }
func (e *ConflictError) Unwrap() error { return ErrConflict }

// InvalidRequestError carries a known validation reason and safe message
// without exposing native device errors through the API.
type InvalidRequestError struct {
	Reason  string
	Message string
}

func (e *InvalidRequestError) Error() string {
	return fmt.Sprintf("%s: %s", ErrInvalidRequest, e.Message)
}
func (e *InvalidRequestError) Unwrap() error { return ErrInvalidRequest }

const (
	InvalidVLANMemberRequired = "vlan_member_required"
	InvalidSystemSettings     = "invalid_system_settings"
)

// WriteUnavailableError distinguishes an absent writer from a known writer
// that cannot be used on the connected profile.
type WriteUnavailableError struct {
	Reason, Message string
}

func (e *WriteUnavailableError) Error() string { return e.Message }
func (e *WriteUnavailableError) Unwrap() error { return ErrUnsupported }

func MissingWriter(protocol string) error {
	return &WriteUnavailableError{"writer_missing", "Lancontrol has not implemented a " + protocol + " writer for this profile."}
}

func UnqualifiedWriter(protocol string) error {
	return &WriteUnavailableError{"writer_unqualified", protocol + " writes are not qualified for this profile with the selected connection options."}
}

// MissingCapability identifies an unbound implementation, not a firmware limitation.
type MissingCapability string

func (e MissingCapability) Error() string {
	return "Unavailable: Lancontrol has not implemented " + string(e) + " for this profile."
}
func (e MissingCapability) Unwrap() error { return ErrUnsupported }

// VerificationRequired identifies an implemented operation withheld by --verified-only.
type VerificationRequired string

func (e VerificationRequired) Error() string {
	return string(e) + " is not qualified for this profile with --verified-only."
}
func (e VerificationRequired) Unwrap() error { return ErrUnsupported }

const (
	ConflictProtectedVLAN       = "protected_vlan"
	ConflictProtectedPort       = "protected_port"
	ConflictVLANInUseAsPVID     = "vlan_in_use_as_pvid"
	ConflictPVIDMembership      = "pvid_membership_required"
	ConflictStateChanged        = "state_changed"
	ConflictApplyInProgress     = "apply_in_progress"
	ConflictRSTPTopology        = "rstp_topology_prerequisite"
	ConflictRSTPBPDUPassthrough = "rstp_bpdu_passthrough_enabled"
	ConflictRSTPBPDUUnknown     = "rstp_bpdu_state_unknown"
)

type Interface struct {
	Port        string  `json:"port"`
	PVID        *int    `json:"pvid,omitempty"`
	Description *string `json:"description,omitempty"`
	Enabled     *bool   `json:"enabled,omitempty"`
	LinkUp      *bool   `json:"link_up,omitempty"`
	Admission   string  `json:"admission,omitempty"`
	Isolated    *bool   `json:"isolated,omitempty"`
}

func InterfaceFromPort(port PortVLAN, status PortStatus) Interface {
	return Interface{
		Port: port.Port, PVID: &port.PVID, Admission: NormalizeAdmission(port.Admission),
		Enabled: status.Enabled, LinkUp: status.LinkUp, Description: status.Description, Isolated: port.Isolated,
	}
}

func NormalizeAdmission(mode string) string {
	switch strings.ToLower(mode) {
	case "all":
		return "all"
	case "tag-only", "tagged only", "tagged-only", "vlan only":
		return "tagged-only"
	case "untag-only", "untagged only", "untagged-only":
		return "untagged-only"
	default:
		return ""
	}
}

type Aggregate struct {
	ID            string    `json:"lag_id"`
	Members       []string  `json:"members"`
	Mode          string    `json:"mode,omitempty"`
	ActiveMembers *[]string `json:"active_members,omitempty"`
}

func AggregateFromLAG(group LAG) Aggregate {
	members := group.Members
	if members == nil {
		members = []string{}
	}
	result := Aggregate{ID: group.ID, Members: members, Mode: strings.ToLower(group.Mode)}
	if group.ActiveMembers != nil {
		result.ActiveMembers = &group.ActiveMembers
	}
	return result
}

type Inventory struct {
	VLANs      []VLAN      `json:"vlans"`
	Interfaces []Interface `json:"interfaces"`
	LAGs       []Aggregate `json:"lags"`
}

type VLANIntent struct {
	ID       int       `json:"vlan_id"`
	Name     *string   `json:"name"`
	Tagged   *[]string `json:"tagged_ports"`
	Untagged *[]string `json:"untagged_ports"` // Internal change-set serialization; public API routes reject it.
	// Expected is the console's staged baseline. ID zero means absent.
	Expected *VLAN `json:"-"`
}

func (v VLANIntent) CheckBaseline(current VLAN) error {
	if v.Expected != nil && !equalVLAN(*v.Expected, current) {
		return fmt.Errorf("%w: staged VLAN %d changed; abort and restage", ErrConflict, v.ID)
	}
	return nil
}

func equalVLAN(a, b VLAN) bool {
	return a.ID == b.ID && a.Name == b.Name &&
		sameMembers(a.Tagged, b.Tagged) && sameMembers(a.Untagged, b.Untagged)
}

func sameMembers(a, b []string) bool {
	if slices.Equal(a, b) {
		return true
	}
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

type VLANModeIntent struct {
	Mode string `json:"mode"`
}

func (i *VLANModeIntent) Validate(action string) error {
	if i != nil && (action == "update" && (i.Mode == "802.1q" || i.Mode == "none") ||
		action == "enable" && i.Mode == "802.1q") {
		return nil
	}
	return ErrInvalidRequest
}

type VLANMode struct {
	Mode         string         `json:"mode"`
	VLAN1Members []string       `json:"vlan_1_members"`
	PVIDs        map[string]int `json:"pvids"`
}

type InterfaceIntent struct {
	Port                string                 `json:"port"`
	PVID                *int                   `json:"pvid"`
	Description         *string                `json:"description"`
	Enabled             *bool                  `json:"enabled"`
	Admission           *string                `json:"admission"`
	Isolated            *bool                  `json:"isolated,omitempty"`
	Force               bool                   `json:"force,omitempty"`
	Expected            *PortVLAN              `json:"-"`
	ExpectedDescription *string                `json:"-"`
	ExpectedLAGMembers  []LAGMemberDescription `json:"-"`
}

func (p InterfaceIntent) DescriptionOnly() bool {
	return p.Description != nil && p.PVID == nil && p.Enabled == nil && p.Admission == nil && p.Isolated == nil
}

func (p InterfaceIntent) CheckBaseline(current PortVLAN) error {
	if p.Expected != nil && (p.Expected.Port != current.Port || p.Expected.PVID != current.PVID ||
		NormalizeAdmission(p.Expected.Admission) != NormalizeAdmission(current.Admission) ||
		p.Isolated != nil && (p.Expected.Isolated == nil || current.Isolated == nil || *p.Expected.Isolated != *current.Isolated)) {
		return fmt.Errorf("%w: staged port %s changed; abort and restage", ErrConflict, p.Port)
	}
	return nil
}

type CLIAccessIntent struct {
	Enabled *bool `json:"enabled"`
}

type CLIAccess struct {
	Enabled bool `json:"enabled"`
}

// AccessVLAN identifies an interface's untagged VLAN and matching PVID.
// It does not change tagged memberships or the interface's native admission policy.
type AccessVLAN struct {
	Port string `json:"port"`
	VLAN int    `json:"vlan_id"`
}

type AccessVLANReader interface {
	AccessVLANs(context.Context) ([]AccessVLAN, error)
}

// TrunkVLAN is a qualified 802.1Q trunk with one untagged native VLAN.
// Allowed includes Native and every tagged VLAN, in ascending order.
type TrunkVLAN struct {
	Port    string `json:"port"`
	Native  int    `json:"native_vlan"`
	Allowed []int  `json:"allowed_vlans"`
}

func (t TrunkVLAN) Equal(other TrunkVLAN) bool {
	return t.Port == other.Port && t.Native == other.Native && slices.Equal(t.Allowed, other.Allowed)
}

type TrunkVLANReader interface {
	TrunkVLANs(context.Context) ([]TrunkVLAN, error)
}

type Mutation struct {
	Resource        string                    `json:"resource"`
	Action          string                    `json:"action"`
	VLAN            *VLANIntent               `json:"vlan"`
	VLANMode        *VLANModeIntent           `json:"vlan_mode,omitempty"`
	Interface       *InterfaceIntent          `json:"interface"`
	AccessVLAN      *AccessVLAN               `json:"access_vlan,omitempty"`
	TrunkVLAN       *TrunkVLAN                `json:"-"` // EOS CLI change-set intent.
	TelnetCLI       *CLIAccessIntent          `json:"telnet_cli,omitempty"`
	SSHCLI          *CLIAccessIntent          `json:"ssh_cli,omitempty"`
	ManagementIPv4  *ManagementIPv4Intent     `json:"management_ipv4,omitempty"`
	ManagementWeb   *ManagementWebIntent      `json:"management_web,omitempty"`
	SystemSettings  *SystemSettingsIntent     `json:"system_settings,omitempty"`
	Syslog          *SyslogIntent             `json:"syslog,omitempty"`
	NTP             *NTPIntent                `json:"ntp,omitempty"`
	BootFirmware    *BootSelection            `json:"boot_firmware,omitempty"`
	BootConfig      *BootSelection            `json:"boot_configuration,omitempty"`
	LLDP            *LLDPIntent               `json:"lldp,omitempty"`
	StormControl    *StormControlIntent       `json:"storm_control,omitempty"`
	PortQoS         *PortQoSIntent            `json:"qos_ports,omitempty"`
	RSTP            *RSTPIntent               `json:"rstp,omitempty"`
	BPDUPassthrough *BPDUPassthroughIntent    `json:"bpdu_passthrough,omitempty"`
	RSTPPort        *RSTPPortIntent           `json:"rstp_ports,omitempty"`
	LoopDetection   *LoopDetectionIntent      `json:"loop_detection,omitempty"`
	LAG             *LAGIntent                `json:"lag_config,omitempty"`
	LACP            *LACPIntent               `json:"lacp,omitempty"`
	LACPPort        *LACPPortIntent           `json:"lacp_ports,omitempty"`
	IGMPConfig      *MulticastSnoopingIntent  `json:"igmp_config,omitempty"`
	MLDConfig       *MulticastSnoopingIntent  `json:"mld_config,omitempty"`
	IGMPFastLeave   *MulticastFastLeaveIntent `json:"igmp_fast_leave,omitempty"`
	MLDFastLeave    *MulticastFastLeaveIntent `json:"mld_fast_leave,omitempty"`
	DHCPSnooping    *DHCPSnoopingIntent       `json:"dhcp_snooping,omitempty"`
	Mirror          *MirrorIntent             `json:"mirror_sessions,omitempty"`
	PoE             *PoEIntent                `json:"poe_ports,omitempty"`
	QoSGlobal       *QoSGlobalIntent          `json:"qos,omitempty"`
	MSTPRegion      *MSTPRegionIntent         `json:"mstp_region,omitempty"`
	MSTPInstance    *MSTPInstanceIntent       `json:"mstp_instances,omitempty"`
	DAI             *DAIIntent                `json:"arp_inspection,omitempty"`
}

type Result struct {
	Changed bool `json:"changed"`
	// Before and After hold resource values, or nil for nonexistence.
	Before       any      `json:"before"`
	After        any      `json:"after"`
	Verification string   `json:"verification,omitempty"`
	Warnings     []string `json:"-"`
}

type InventoryReader interface {
	Inventory(context.Context) (Inventory, error)
}

type Mutator interface {
	Mutate(context.Context, Mutation, bool) (Result, error)
}

// Mutate dispatches a validated intent to the connected profile.
func (c *Connection) Mutate(ctx context.Context, request Mutation, apply bool) (Result, error) {
	if c.WriteCapabilityError != nil {
		return Result{}, c.WriteCapabilityError
	}
	if PortProtectionFromContext(ctx).Force &&
		(!c.PortProtectionForce || request.Resource != "vlan" && request.Resource != "interface") {
		return Result{}, ErrUnsupported
	}
	var mutator Mutator
	switch request.Resource {
	case "access_vlan":
		return c.mutateAccessVLAN(ctx, request, apply)
	case "vlan":
		mutator = c.VLANWrite
	case "vlan_mode":
		mutator = c.VLANModeWrite
	case "interface":
		if request.Interface != nil && request.Interface.Force {
			if !request.Interface.DescriptionOnly() {
				return Result{}, fmt.Errorf("%w: force requires a description-only edit", ErrInvalidRequest)
			}
			if !c.PortDescriptionForce {
				return Result{}, ErrUnsupported
			}
		}
		if request.Interface != nil && request.Interface.Isolated != nil && !c.PortIsolationWrite {
			return Result{}, ErrUnsupported
		}
		mutator = c.InterfaceWrite
	case "telnet_cli":
		mutator = c.TelnetCLIWrite
	case "ssh_cli":
		mutator = c.SSHCLIWrite
	case "lldp":
		if c.LLDPWriteError != nil {
			return Result{}, c.LLDPWriteError
		}
		mutator = c.LLDPWrite
	case "storm_control":
		mutator = c.StormControlWrite
	case "qos_ports":
		mutator = c.PortQoSWrite
	case "system_settings":
		return mutateResource(ctx, c.SystemSettingsWrite, request.SystemSettings, apply, SystemSettingsWriter.MutateSystemSettings)
	case "management_web":
		return mutateResource(ctx, c.ManagementWebWrite, request.ManagementWeb, apply, ManagementWebWriter.MutateManagementWeb)
	case "syslog":
		if c.SyslogCapabilityError != nil {
			return Result{}, c.SyslogCapabilityError
		}
		if c.SyslogWriteError != nil {
			return Result{}, c.SyslogWriteError
		}
		mutator = c.SyslogWrite
	case "ntp":
		if c.NTPWriteProbeError != nil {
			return Result{}, c.NTPWriteProbeError
		}
		if c.NTPWrite == nil && c.NTPRead != nil {
			return Result{}, NTPUnqualified()
		}
		return mutateResource(ctx, c.NTPWrite, request.NTP, apply, NTPWriter.MutateNTP)
	case "boot_firmware":
		mutator = c.FirmwareBootWrite
	case "boot_configuration":
		mutator = c.ConfigBootWrite
	case "rstp":
		if c.RSTPWriteError != nil {
			return Result{}, c.RSTPWriteError
		}
		return mutateResource(ctx, c.RSTPConfigWrite, request.RSTP, apply, RSTPWriter.MutateRSTP)
	case "bpdu_passthrough":
		return mutateResource(ctx, c.BPDUPassthroughWrite, request.BPDUPassthrough, apply, BPDUPassthroughWriter.MutateBPDUPassthrough)
	case "rstp_ports":
		return mutateResource(ctx, c.RSTPPortWrite, request.RSTPPort, apply, RSTPPortWriter.MutateRSTPPort)
	case "loop_detection":
		if request.LoopDetection != nil && request.LoopDetection.Mode != nil && !c.LoopModeWrite {
			return Result{}, ErrUnsupported
		}
		return mutateResource(ctx, c.LoopConfigWrite, request.LoopDetection, apply, LoopDetectionWriter.MutateLoopDetection)
	case "lag_config":
		return mutateResource(ctx, c.LAGConfigWrite, request.LAG, apply, LAGWriter.MutateLAG)
	case "lacp":
		return mutateResource(ctx, c.LACPWrite, request.LACP, apply, LACPWriter.MutateLACP)
	case "lacp_ports":
		return mutateResource(ctx, c.LACPPortWrite, request.LACPPort, apply, LACPPortWriter.MutateLACPPort)
	case "igmp_config":
		return mutateResource(ctx, c.IGMPConfigWrite, request.IGMPConfig, apply, IGMPConfigWriter.UpdateIGMP)
	case "mld_config":
		return mutateResource(ctx, c.MLDConfigWrite, request.MLDConfig, apply, MLDConfigWriter.UpdateMLD)
	case "igmp_fast_leave":
		return mutateResource(ctx, c.IGMPFastLeaveWrite, request.IGMPFastLeave, apply, IGMPFastLeaveWriter.UpdateIGMPFastLeave)
	case "mld_fast_leave":
		return mutateResource(ctx, c.MLDFastLeaveWrite, request.MLDFastLeave, apply, MLDFastLeaveWriter.UpdateMLDFastLeave)
	case "dhcp_snooping":
		return mutateResource(ctx, c.DHCPConfigWrite, request.DHCPSnooping, apply, DHCPSnoopingConfigWriter.UpdateDHCPSnooping)
	case "mirror_sessions":
		return mutateResource(ctx, c.MirroringWrite, request.Mirror, apply, PortMirroringWriter.SetPortMirroring)
	case "poe_ports":
		return mutateResource(ctx, c.PoEWrite, request.PoE, apply, PoEWriter.SetPoE)
	case "qos":
		return mutateResource(ctx, c.QoSGlobalWrite, request.QoSGlobal, apply, QoSGlobalWriter.MutateQoSGlobal)
	case "mstp_region":
		return mutateResource(ctx, c.MSTPRegionWrite, request.MSTPRegion, apply, MSTPRegionWriter.MutateMSTPRegion)
	case "mstp_instances":
		if request.MSTPInstance == nil {
			return Result{}, ErrInvalidRequest
		}
		intent := *request.MSTPInstance
		intent.Action = request.Action
		return mutateResource(ctx, c.MSTPInstanceWrite, &intent, apply, MSTPInstanceWriter.MutateMSTPInstance)
	case "arp_inspection":
		return mutateResource(ctx, c.DAIWrite, request.DAI, apply, DAIWriter.MutateDAI)
	case "management_ipv4":
		if request.Action != "update" || request.ManagementIPv4 == nil {
			return Result{}, ErrInvalidRequest
		}
		if apply {
			if c.ManagementIPv4Write == nil {
				return Result{}, ErrUnsupported
			}
			return c.ManagementIPv4Write.ApplyManagementIPv4(ctx, *request.ManagementIPv4)
		}
		if c.ManagementIPv4Plan == nil {
			return Result{}, ErrUnsupported
		}
		return c.ManagementIPv4Plan.PlanManagementIPv4(ctx, *request.ManagementIPv4)
	}
	if mutator == nil {
		return Result{}, MissingWriter(request.Resource)
	}
	return mutator.Mutate(ctx, request, apply)
}

func (c *Connection) mutateAccessVLAN(ctx context.Context, request Mutation, apply bool) (Result, error) {
	service := c.AccessVLANChangeSet
	if service == nil {
		return Result{}, MissingCapability("access VLAN write")
	}
	if request.Action != "update" || request.AccessVLAN == nil {
		return Result{}, ErrInvalidRequest
	}
	ops := []changeset.Operation[Mutation]{{Step: 1, Mutation: request}}
	preview, err := service.PreviewChangeSet(ctx, ops)
	if err != nil {
		return Result{}, err
	}
	if preview.Baseline == nil || len(preview.Steps) != 1 || preview.Steps[0].Step != 1 {
		return Result{}, errors.New("driver did not preview the access VLAN")
	}
	planned := preview.Steps[0]
	before, beforeOK := planned.Before.(AccessVLAN)
	after, afterOK := planned.After.(AccessVLAN)
	if !beforeOK || !afterOK || after != *request.AccessVLAN || before.Port != after.Port || before.VLAN < 1 ||
		before == after && planned.Status != "unchanged" || before != after && planned.Status != "planned" {
		return Result{}, errors.New("driver returned an inconsistent access VLAN preview")
	}
	result := Result{Before: before, After: after, Changed: before != after, Warnings: planned.Warnings}
	if !apply {
		return result, nil
	}
	applied, err := service.CommitChangeSet(ctx, ops, &preview)
	if err != nil {
		return result, err
	}
	status := "unchanged"
	if result.Changed {
		status = "verified"
	}
	if len(applied.Steps) != 1 || applied.Steps[0].Step != 1 || applied.Steps[0].Status != status ||
		applied.Attempted != result.Changed || applied.Steps[0].After != after {
		return result, fmt.Errorf("%w: driver did not verify the access VLAN", ErrApplyUncertain)
	}
	return result, nil
}

func mutateResource[S, I any](ctx context.Context, service S, intent *I, apply bool, run func(S, context.Context, I, bool) (Result, error)) (Result, error) {
	if any(service) == nil {
		return Result{}, MissingCapability("this write operation")
	}
	if intent == nil {
		return Result{}, ErrInvalidRequest
	}
	return run(service, ctx, *intent, apply)
}
