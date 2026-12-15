// Package switches provides the vendor-neutral inventory and change interface
// used by switchctl automation.
package switches

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/switchctl/internal/drivers"
	model "github.com/cavanaug/switchctl/internal/switches"
)

var (
	ErrInvalidRequest = model.ErrInvalidRequest
	ErrNotFound       = model.ErrNotFound
	ErrUnsupported    = model.ErrUnsupported
	ErrConflict       = model.ErrConflict
	ErrApplyUncertain = model.ErrApplyUncertain
)

type (
	VLAN                 = model.VLAN
	Interface            = model.Interface
	LAG                  = model.Aggregate
	Inventory            = model.Inventory
	Mutation             = model.Mutation
	VLANIntent           = model.VLANIntent
	VLANModeIntent       = model.VLANModeIntent
	VLANMode             = model.VLANMode
	InterfaceIntent      = model.InterfaceIntent
	CLIAccessIntent      = model.CLIAccessIntent
	CLIAccess            = model.CLIAccess
	IPv4Network          = model.IPv4Network
	ManagementIPv4       = model.ManagementIPv4
	ManagementIPv4Intent = model.ManagementIPv4Intent
	Result               = model.Result
)

type Config struct {
	Host, Username, Password string
	AllowHTTP                bool
	VerifiedOnly             bool
}

type Device struct {
	Brand    string `json:"brand"`
	Model    string `json:"model"`
	Hardware string `json:"hardware,omitempty"`
	Firmware string `json:"firmware"`
	Boot     string `json:"boot,omitempty"`
	Draft    bool   `json:"draft,omitempty"`
}

type Snapshot struct {
	Device       Device          `json:"device"`
	Capabilities map[string]bool `json:"capabilities"`
	Inventory
}

type Client struct {
	connection *model.Connection
}

// Connect discovers a supported profile and authenticates without prompting.
func Connect(ctx context.Context, config Config) (*Client, error) {
	if config.Password == "" && drivers.RequiresPassword(config.Host) {
		return nil, fmt.Errorf("%w: password is required", ErrInvalidRequest)
	}
	options := drivers.Options{AllowHTTP: config.AllowHTTP, VerifiedOnly: config.VerifiedOnly}
	connection, err := drivers.Open(ctx, config.Host, options, func(usernameRequired bool) (string, string, error) {
		if usernameRequired && strings.TrimSpace(config.Username) == "" {
			return "", "", fmt.Errorf("%w: username is required for this profile", ErrInvalidRequest)
		}
		return config.Username, config.Password, nil
	})
	if errors.Is(err, model.ErrNoMatch) {
		return nil, ErrUnsupported
	}
	if err != nil {
		return nil, err
	}
	return &Client{connection: connection}, nil
}

func (c *Client) Close() { c.connection.Close() }

func (c *Client) Device() Device {
	id := c.connection.Identity()
	hardware := id.Hardware
	if hardware == "not reported" {
		hardware = ""
	}
	return Device{Brand: id.Brand, Model: id.Model, Hardware: hardware, Firmware: id.Firmware, Boot: id.Boot, Draft: c.connection.Draft}
}

// Capabilities reports an error when discovery could not determine write support.
func (c *Client) Capabilities() (map[string]bool, error) {
	if err := c.connection.WriteCapabilityError; err != nil {
		return nil, err
	}
	s := c.connection.Services
	return map[string]bool{
		"vlans":                 s.VLAN != nil,
		"interfaces":            s.PortVLAN != nil,
		"lags":                  s.LAG != nil,
		"vlan_write":            s.VLANWrite != nil,
		"vlan_mode_write":       s.VLANModeWrite != nil,
		"interface_write":       s.InterfaceWrite != nil,
		"telnet_cli_write":      s.TelnetCLIWrite != nil,
		"ssh_cli_write":         s.SSHCLIWrite != nil,
		"management_ipv4":       s.ManagementIPv4Read != nil,
		"management_ipv4_plan":  s.ManagementIPv4Plan != nil,
		"management_ipv4_write": false,
	}, nil
}

func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	capabilities, err := c.Capabilities()
	if err != nil {
		return Snapshot{}, err
	}
	s := c.connection.Services
	snapshot := Snapshot{
		Device: c.Device(), Capabilities: capabilities,
		Inventory: Inventory{VLANs: []VLAN{}, Interfaces: []Interface{}, LAGs: []LAG{}},
	}
	if s.Inventory != nil {
		inventory, err := s.Inventory.Inventory(ctx)
		snapshot.Inventory = inventory
		return snapshot, err
	}
	if s.VLAN != nil {
		snapshot.VLANs, err = c.VLANs(ctx)
		if err != nil {
			return Snapshot{}, err
		}
	}
	if s.PortVLAN != nil {
		snapshot.Interfaces, err = c.Interfaces(ctx)
		if err != nil {
			return Snapshot{}, err
		}
	}
	if s.LAG != nil {
		snapshot.LAGs, err = c.LAGs(ctx)
	}
	return snapshot, err
}

func (c *Client) VLANs(ctx context.Context) ([]VLAN, error) {
	s := c.connection.Services
	if s.VLAN == nil {
		return nil, ErrUnsupported
	}
	vlans, err := s.VLAN.VLANs(ctx)
	if err != nil {
		return nil, err
	}
	for i := range vlans {
		vlans[i].Tagged = nonNil(vlans[i].Tagged)
		vlans[i].Untagged = nonNil(vlans[i].Untagged)
	}
	return nonNil(vlans), nil
}

func (c *Client) Interfaces(ctx context.Context) ([]Interface, error) {
	s := c.connection.Services
	if s.PortVLAN == nil {
		return nil, ErrUnsupported
	}
	if s.Inventory != nil {
		inventory, err := s.Inventory.Inventory(ctx)
		return inventory.Interfaces, err
	}
	ports, err := s.PortVLAN.PortVLANs(ctx)
	if err != nil {
		return nil, err
	}
	status := make(map[string]model.PortStatus)
	if s.Status != nil {
		rows, err := s.Status.PortStatus(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			status[row.Port] = row
		}
	}
	interfaces := make([]Interface, 0, len(ports))
	for _, port := range ports {
		interfaces = append(interfaces, model.InterfaceFromPort(port, status[port.Port]))
	}
	return interfaces, nil
}

func (c *Client) LAGs(ctx context.Context) ([]LAG, error) {
	reader := c.connection.LAG
	if reader == nil {
		return nil, ErrUnsupported
	}
	groups, err := reader.LinkAggregation(ctx)
	if err != nil {
		return nil, err
	}
	lags := make([]LAG, 0, len(groups))
	for _, group := range groups {
		lags = append(lags, LAG{ID: group.ID, Members: nonNil(group.Members), Mode: strings.ToLower(group.Mode)})
	}
	return lags, nil
}

func (c *Client) ManagementIPv4(ctx context.Context) (ManagementIPv4, error) {
	reader := c.connection.ManagementIPv4Read
	if reader == nil {
		return ManagementIPv4{}, ErrUnsupported
	}
	return reader.ManagementIPv4(ctx)
}

// ValidateMutation checks the vendor-independent request shape. The driver
// checks hardware-specific support, field constraints, and live state.
func ValidateMutation(request Mutation) error {
	if request.VLANMode != nil && request.Resource != "vlan_mode" {
		return ErrInvalidRequest
	}
	if request.ManagementIPv4 != nil && request.Resource != "management_ipv4" {
		return ErrInvalidRequest
	}
	switch request.Resource {
	case "management_ipv4":
		if request.Action != "update" || request.ManagementIPv4 == nil || request.VLAN != nil ||
			request.Interface != nil || request.TelnetCLI != nil || request.SSHCLI != nil {
			return ErrInvalidRequest
		}
		return request.ManagementIPv4.Validate()
	case "vlan_mode":
		if request.Action != "enable" || request.VLANMode == nil || request.VLANMode.Mode != "802.1q" ||
			request.VLAN != nil || request.Interface != nil || request.TelnetCLI != nil || request.SSHCLI != nil {
			return ErrInvalidRequest
		}
	case "vlan":
		vlan := request.VLAN
		if vlan == nil || request.Interface != nil || request.TelnetCLI != nil || request.SSHCLI != nil ||
			vlan.ID < 1 || vlan.ID > 4094 {
			return ErrInvalidRequest
		}
		if request.Action != "create" && request.Action != "update" && request.Action != "delete" {
			return ErrInvalidRequest
		}
		if request.Action == "create" && vlan.Name == nil || request.Action != "delete" && vlan.Name != nil && *vlan.Name == "" {
			return ErrInvalidRequest
		}
		for _, members := range []*[]string{vlan.Tagged, vlan.Untagged} {
			if members == nil {
				continue
			}
			for _, id := range *members {
				if strings.TrimSpace(id) == "" {
					return ErrInvalidRequest
				}
			}
		}
	case "interface":
		port := request.Interface
		if request.Action != "update" || port == nil || request.VLAN != nil ||
			request.TelnetCLI != nil || request.SSHCLI != nil || strings.TrimSpace(port.Port) == "" {
			return ErrInvalidRequest
		}
		if port.PVID != nil && (*port.PVID < 1 || *port.PVID > 4094) {
			return ErrInvalidRequest
		}
	case "telnet_cli", "ssh_cli":
		setting, other := request.TelnetCLI, request.SSHCLI
		if request.Resource == "ssh_cli" {
			setting, other = other, setting
		}
		if request.Action != "update" || request.VLAN != nil || request.Interface != nil ||
			setting == nil || setting.Enabled == nil || other != nil {
			return ErrInvalidRequest
		}
	default:
		return ErrInvalidRequest
	}
	return nil
}

func (c *Client) Plan(ctx context.Context, request Mutation) (Result, error) {
	return c.mutate(ctx, request, false)
}

func (c *Client) Apply(ctx context.Context, request Mutation) (Result, error) {
	return c.mutate(ctx, request, true)
}

func (c *Client) mutate(ctx context.Context, request Mutation, apply bool) (Result, error) {
	if err := ValidateMutation(request); err != nil {
		return Result{}, err
	}
	return c.connection.Mutate(ctx, request, apply)
}

func nonNil[T any](rows []T) []T {
	if rows == nil {
		return []T{}
	}
	return rows
}
