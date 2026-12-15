package switches

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var (
	ErrInvalidRequest = errors.New("invalid switch request")
	ErrNotFound       = errors.New("switch resource not found")
	ErrUnsupported    = errors.New("unsupported switch operation or profile")
	ErrConflict       = errors.New("switch state conflicts with the request")
	ErrApplyUncertain = errors.New("switch write attempted; reread running state before retrying")
)

type Interface struct {
	Port        string  `json:"port"`
	PVID        *int    `json:"pvid,omitempty"`
	Description *string `json:"description,omitempty"`
	Enabled     *bool   `json:"enabled,omitempty"`
	LinkUp      *bool   `json:"link_up,omitempty"`
	Admission   string  `json:"admission,omitempty"`
}

func InterfaceFromPort(port PortVLAN, status PortStatus) Interface {
	return Interface{
		Port: port.Port, PVID: &port.PVID, Admission: NormalizeAdmission(port.Admission),
		Enabled: status.Enabled, LinkUp: status.LinkUp, Description: status.Description,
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
	ID      string   `json:"lag_id"`
	Members []string `json:"members"`
	Mode    string   `json:"mode,omitempty"`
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
	Untagged *[]string `json:"untagged_ports"`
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

type VLANMode struct {
	Mode         string         `json:"mode"`
	VLAN1Members []string       `json:"vlan_1_members"`
	PVIDs        map[string]int `json:"pvids"`
}

type InterfaceIntent struct {
	Port        string    `json:"port"`
	PVID        *int      `json:"pvid"`
	Description *string   `json:"description"`
	Enabled     *bool     `json:"enabled"`
	Admission   *string   `json:"admission"`
	Expected    *PortVLAN `json:"-"`
}

func (p InterfaceIntent) CheckBaseline(current PortVLAN) error {
	if p.Expected != nil && (p.Expected.Port != current.Port || p.Expected.PVID != current.PVID ||
		NormalizeAdmission(p.Expected.Admission) != NormalizeAdmission(current.Admission)) {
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

type Mutation struct {
	Resource       string                `json:"resource"`
	Action         string                `json:"action"`
	VLAN           *VLANIntent           `json:"vlan"`
	VLANMode       *VLANModeIntent       `json:"vlan_mode,omitempty"`
	Interface      *InterfaceIntent      `json:"interface"`
	TelnetCLI      *CLIAccessIntent      `json:"telnet_cli,omitempty"`
	SSHCLI         *CLIAccessIntent      `json:"ssh_cli,omitempty"`
	ManagementIPv4 *ManagementIPv4Intent `json:"management_ipv4,omitempty"`
}

type Result struct {
	Changed bool `json:"changed"`
	// Before and After hold resource values, or nil for nonexistence.
	Before any `json:"before"`
	After  any `json:"after"`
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
	var mutator Mutator
	switch request.Resource {
	case "vlan":
		mutator = c.VLANWrite
	case "vlan_mode":
		mutator = c.VLANModeWrite
	case "interface":
		mutator = c.InterfaceWrite
	case "telnet_cli":
		mutator = c.TelnetCLIWrite
	case "ssh_cli":
		mutator = c.SSHCLIWrite
	case "management_ipv4":
		if apply || c.ManagementIPv4Plan == nil {
			return Result{}, ErrUnsupported
		}
		if request.Action != "update" || request.ManagementIPv4 == nil {
			return Result{}, ErrInvalidRequest
		}
		return c.ManagementIPv4Plan.PlanManagementIPv4(ctx, *request.ManagementIPv4)
	}
	if mutator == nil {
		return Result{}, ErrUnsupported
	}
	return mutator.Mutate(ctx, request, apply)
}
