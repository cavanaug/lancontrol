// Package switchclient provides the vendor-neutral inventory and change interface
// used by lanctl automation.
package switchclient

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/drivers/switching"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	model "github.com/cavanaug/lancontrol/internal/switches"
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
	Vendor, Model            string // Optional discovery hints.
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

type SystemInfo struct {
	Device Device `json:"device"`
	model.SystemInfo
}

type Client struct {
	connection *model.Connection
}

// Connect discovers a supported profile and authenticates without prompting.
func Connect(ctx context.Context, config Config) (*Client, error) {
	if config.Password == "" && switching.RequiresPassword(config.Host) {
		return nil, fmt.Errorf("%w: password is required", ErrInvalidRequest)
	}
	options := switching.Options{
		AllowHTTP: config.AllowHTTP, VerifiedOnly: config.VerifiedOnly,
		Vendor: config.Vendor, Model: config.Model,
	}
	connection, err := switching.Open(ctx, config.Host, options, func(usernameRequired bool) (string, string, error) {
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
	return BindConnection(connection), nil
}

// BindConnection uses the same typed resources on an already qualified device.
func BindConnection(connection *model.Connection) *Client { return &Client{connection: connection} }

func (c *Client) Close() { c.connection.Close() }

// FirmwareLacks reports only independently confirmed profile limitations.
func (c *Client) FirmwareLacks(feature model.FirmwareFeature) bool {
	return c.connection.FirmwareLimitations&feature != 0
}

func (c *Client) Device() Device {
	id := c.connection.Identity()
	hardware := id.Hardware
	if hardware == "not reported" {
		hardware = ""
	}
	return Device{Brand: id.Brand, Model: id.Model, Hardware: hardware, Firmware: id.Firmware, Boot: id.Boot, Draft: c.connection.Draft}
}

func (c *Client) SystemInfo(ctx context.Context) (SystemInfo, error) {
	info, err := readService(ctx, c.connection.SystemInfoRead, model.SystemInfoReader.SystemInfo)
	return SystemInfo{Device: c.Device(), SystemInfo: info}, err
}

// SNMPConfig reads the native agent's access metadata on supported profiles.
func (c *Client) SNMPConfig(ctx context.Context) (model.SNMPConfig, error) {
	return readService(ctx, c.connection.SNMPRead, model.SNMPReader.SNMPConfig)
}

func (c *Client) Syslog(ctx context.Context) (model.SyslogConfig, error) {
	if err := c.connection.SyslogCapabilityError; err != nil {
		return model.SyslogConfig{}, err
	}
	return readService(ctx, c.connection.SyslogRead, model.SyslogReader.Syslog)
}

func (c *Client) NTP(ctx context.Context) (model.NTPConfig, error) {
	config, err := readService(ctx, c.connection.NTPRead, model.NTPReader.NTP)
	config.Servers = nonNil(config.Servers)
	return config, err
}

func (c *Client) FirmwareBoot(ctx context.Context) (model.FirmwareBoot, error) {
	return readService(ctx, c.connection.FirmwareBootRead, model.FirmwareBootReader.FirmwareBoot)
}

func (c *Client) ConfigurationBoot(ctx context.Context) (model.ConfigurationBoot, error) {
	return readService(ctx, c.connection.ConfigBootRead, model.ConfigurationBootReader.ConfigurationBoot)
}

func (c *Client) ManagementIPv6(ctx context.Context) (model.ManagementIPv6, error) {
	data, err := readService(ctx, c.connection.ManagementIPv6Read, model.ManagementIPv6Reader.ManagementIPv6)
	data.Addresses = nonNil(data.Addresses)
	return data, err
}

func (c *Client) ManagementWeb(ctx context.Context) (model.ManagementWeb, error) {
	return readService(ctx, c.connection.ManagementWebRead, model.ManagementWebReader.ManagementWeb)
}

// Capabilities reports an error when discovery could not determine write support.
func (c *Client) Capabilities() (map[string]bool, error) {
	if err := c.connection.WriteCapabilityError; err != nil {
		return nil, err
	}
	s := c.connection.Services
	var systemFields model.SystemSetting
	if s.SystemSettingsWrite != nil {
		systemFields = s.SystemSettingsWrite.WritableSystemSettings()
	}
	capabilities := map[string]bool{
		"vlans":                 s.VLAN != nil,
		"interfaces":            s.PortVLAN != nil || s.InterfaceDescRead != nil,
		"lags":                  s.LAG != nil,
		"vlan_write":            s.VLANWrite != nil,
		"vlan_mode_write":       s.VLANModeWrite != nil,
		"interface_write":       s.InterfaceWrite != nil,
		"telnet_cli_write":      s.TelnetCLIWrite != nil,
		"ssh_cli_write":         s.SSHCLIWrite != nil,
		"management_ipv4":       s.ManagementIPv4Read != nil,
		"management_ipv4_plan":  s.ManagementIPv4Plan != nil,
		"management_ipv4_write": s.ManagementIPv4Write != nil,
	}
	// Optional capabilities are advertised only when present, so profiles
	// unaffected by the addition keep their existing snapshot shape.
	for key, available := range map[string]bool{
		"vlan_definitions":         s.VLANDefinitionRead != nil || s.VLAN != nil,
		"access_vlan_write":        s.AccessVLANChangeSet != nil,
		"boot_firmware":            s.FirmwareBootRead != nil,
		"boot_firmware_write":      s.FirmwareBootWrite != nil,
		"firmware_upgrade":         s.FirmwareUpgrade != nil,
		"boot_configuration":       s.ConfigBootRead != nil,
		"boot_configuration_write": s.ConfigBootWrite != nil,
		"startup_config_save":      s.StartupSave != nil,
		"reboot":                   s.Reboot != nil,
		"cable_test":               s.CableTest != nil,

		"port_protection_force":     s.PortProtectionForce,
		"system_info":               s.SystemInfoRead != nil,
		"system_settings_write":     s.SystemSettingsWrite != nil,
		"syslog":                    s.SyslogRead != nil,
		"ntp":                       s.NTPRead != nil,
		"ntp_write":                 s.NTPWrite != nil,
		"syslog_write":              s.SyslogWrite != nil,
		"system_name_write":         systemFields&model.SystemName != 0,
		"system_location_write":     systemFields&model.SystemLocation != 0,
		"system_contact_write":      systemFields&model.SystemContact != 0,
		"management_ipv6":           s.ManagementIPv6Read != nil,
		"management_web":            s.ManagementWebRead != nil,
		"management_web_write":      s.ManagementWebWrite != nil,
		"lldp_neighbors":            s.LLDP != nil,
		"lldp_local":                s.LLDPLocal != nil,
		"lldp":                      s.LLDPRead != nil,
		"lldp_write":                s.LLDPWrite != nil,
		"spanning_tree":             s.STP != nil,
		"rstp":                      s.RSTPConfigRead != nil,
		"rstp_write":                s.RSTPConfigWrite != nil,
		"rstp_bridge_write":         s.RSTPBridgeWrite,
		"rstp_protocol_write":       s.RSTPProtocolWrite,
		"bpdu_passthrough":          s.BPDUPassthroughRead != nil,
		"bpdu_passthrough_write":    s.BPDUPassthroughWrite != nil,
		"rstp_ports":                s.RSTPPortRead != nil,
		"rstp_ports_write":          s.RSTPPortWrite != nil,
		"lag_config":                s.LAGConfigRead != nil,
		"lag_config_write":          s.LAGConfigWrite != nil,
		"loop_detection":            s.LoopConfigRead != nil,
		"loop_ports":                s.LoopPortsRead != nil,
		"loop_detection_write":      s.LoopConfigWrite != nil,
		"loop_detection_mode_write": s.LoopModeWrite,
		"lacp_write":                s.LACPWrite != nil,
		"lacp_ports_write":          s.LACPPortWrite != nil,
		"igmp_config":               s.IGMPConfigRead != nil,
		"igmp_config_write":         s.IGMPConfigWrite != nil,
		"igmp_vlan_write":           s.IGMPVLANWrite,
		"igmp_groups":               s.IGMPGroupsRead != nil,
		"igmp_fast_leave":           s.IGMPFastLeaveRead != nil,
		"igmp_fast_leave_write":     s.IGMPFastLeaveWrite != nil,
		"mld_config":                s.MLDConfigRead != nil,
		"mld_config_write":          s.MLDConfigWrite != nil,
		"mld_groups":                s.MLDGroupsRead != nil,
		"mld_fast_leave":            s.MLDFastLeaveRead != nil,
		"mld_fast_leave_write":      s.MLDFastLeaveWrite != nil,
		"dhcp_snooping":             s.DHCPConfigRead != nil,
		"dhcp_snooping_write":       s.DHCPConfigWrite != nil,
		"dhcp_bindings":             s.DHCPBindingsRead != nil,
		"mirror_sessions":           s.MirroringRead != nil,
		"mirror_sessions_write":     s.MirroringWrite != nil,
		"mirror_sessions_toggle":    s.MirroringRetainsConfig,
		"poe_ports":                 s.PoERead != nil,
		"poe_ports_write":           s.PoEWrite != nil,
		"qos":                       s.QoSGlobalRead != nil,
		"qos_write":                 s.QoSGlobalWrite != nil,
		"mstp":                      s.MSTPRead != nil,
		"mstp_region_write":         s.MSTPRegionWrite != nil,
		"mstp_instances_write":      s.MSTPInstanceWrite != nil,
		"arp_inspection":            s.DAIRead != nil,
		"arp_inspection_write":      s.DAIWrite != nil,
		"igmp_snooping":             s.IGMP != nil,
		"loop_protection":           s.Loop != nil,
		"jumbo_frames":              s.JumboFrames != nil,
		"storm_control":             s.StormControlRead != nil,
		"storm_control_write":       s.StormControlWrite != nil,
		"qos_ports":                 s.PortQoSRead != nil,
		"qos_ports_write":           s.PortQoSWrite != nil,
		"mac_table":                 s.MAC != nil,
		"interface_status":          s.Status != nil,
		"interface_counters":        s.Counters != nil,
		"port_isolation_write":      s.PortIsolationWrite,
		"change_set_write":          s.ChangeSet != nil,
	} {
		if available {
			capabilities[key] = true
		}
	}
	return capabilities, nil
}

func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	ctx = readsnapshot.Ensure(ctx)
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
		return nil, model.MissingCapability("VLAN inventory")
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

func (c *Client) VLANDefinitions(ctx context.Context) ([]model.VLANDefinition, error) {
	if service := c.connection.VLANDefinitionRead; service != nil {
		rows, err := service.VLANDefinitions(ctx)
		return nonNil(rows), err
	}
	vlans, err := c.VLANs(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]model.VLANDefinition, 0, len(vlans))
	for _, row := range vlans {
		rows = append(rows, model.VLANDefinition{ID: row.ID, Name: row.Name})
	}
	return rows, nil
}

// InterfaceDetails includes description-capable interfaces outside the
// port VLAN inventory used by Interfaces and Snapshot.
func (c *Client) InterfaceDetails(ctx context.Context) ([]Interface, error) {
	ctx = readsnapshot.Ensure(ctx)
	s := c.connection.Services
	var interfaces []Interface
	if s.PortVLAN != nil {
		var err error
		interfaces, err = c.Interfaces(ctx)
		if err != nil {
			return nil, err
		}
	}
	descriptions, err := readService(ctx, s.InterfaceDescRead, model.InterfaceDescriptionReader.InterfaceDescriptions)
	if err != nil {
		if errors.Is(err, ErrUnsupported) && s.PortVLAN != nil {
			return nonNil(interfaces), nil
		}
		return nil, err
	}

	// Description-capable logical interfaces can exist without a port VLAN
	// row. Preserve the richer inventory rows and supplement missing evidence.
	interfaces = append([]Interface{}, interfaces...)
	index := make(map[string]int, len(interfaces))
	for i, port := range interfaces {
		index[port.Port] = i
	}
	for _, row := range descriptions {
		i, found := index[row.Port]
		if !found {
			index[row.Port] = len(interfaces)
			interfaces = append(interfaces, Interface{Port: row.Port})
			i = len(interfaces) - 1
		}
		port := &interfaces[i]
		if port.Description == nil {
			port.Description = row.Description
		}
		if port.Enabled == nil {
			port.Enabled = row.Enabled
		}
		if port.LinkUp == nil {
			port.LinkUp = row.LinkUp
		}
	}
	return interfaces, nil
}

func (c *Client) Interfaces(ctx context.Context) ([]Interface, error) {
	s := c.connection.Services
	if s.PortVLAN == nil {
		return nil, model.MissingCapability("interface VLAN inventory")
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
		return nil, model.MissingCapability("LAG inventory")
	}
	groups, err := reader.LinkAggregation(ctx)
	if err != nil {
		return nil, err
	}
	lags := make([]LAG, 0, len(groups))
	for _, group := range groups {
		lags = append(lags, model.AggregateFromLAG(group))
	}
	return lags, nil
}

func (c *Client) ManagementIPv4(ctx context.Context) (ManagementIPv4, error) {
	reader := c.connection.ManagementIPv4Read
	if reader == nil {
		// Some drivers intentionally leave this reader unbound on IPv6
		// sessions because they cannot identify the relevant IPv4 interface.
		return ManagementIPv4{}, ErrUnsupported
	}
	return reader.ManagementIPv4(ctx)
}

// ValidateMutation checks the vendor-independent request shape. The driver
// checks hardware-specific support, field constraints, and live state.
func ValidateMutation(request Mutation) error {
	for resource, supplied := range map[string]bool{
		"boot_firmware":      request.BootFirmware != nil,
		"boot_configuration": request.BootConfig != nil,

		"vlan": request.VLAN != nil, "vlan_mode": request.VLANMode != nil, "interface": request.Interface != nil,
		"access_vlan": request.AccessVLAN != nil,
		"telnet_cli":  request.TelnetCLI != nil, "ssh_cli": request.SSHCLI != nil, "management_ipv4": request.ManagementIPv4 != nil,
		"management_web":  request.ManagementWeb != nil,
		"system_settings": request.SystemSettings != nil,
		"syslog":          request.Syslog != nil,
		"ntp":             request.NTP != nil,
		"lldp":            request.LLDP != nil, "storm_control": request.StormControl != nil, "qos_ports": request.PortQoS != nil,
		"rstp": request.RSTP != nil, "rstp_ports": request.RSTPPort != nil, "loop_detection": request.LoopDetection != nil,
		"bpdu_passthrough": request.BPDUPassthrough != nil,
		"lag_config":       request.LAG != nil,
		"lacp":             request.LACP != nil, "lacp_ports": request.LACPPort != nil,
		"igmp_config": request.IGMPConfig != nil, "mld_config": request.MLDConfig != nil, "dhcp_snooping": request.DHCPSnooping != nil,
		"igmp_fast_leave": request.IGMPFastLeave != nil, "mld_fast_leave": request.MLDFastLeave != nil,
		"mirror_sessions": request.Mirror != nil, "poe_ports": request.PoE != nil, "qos": request.QoSGlobal != nil,
		"mstp_region": request.MSTPRegion != nil, "mstp_instances": request.MSTPInstance != nil, "arp_inspection": request.DAI != nil,
	} {
		if supplied && request.Resource != resource {
			return ErrInvalidRequest
		}
	}
	switch request.Resource {
	case "access_vlan":
		if access := request.AccessVLAN; request.Action != "update" || access == nil ||
			strings.TrimSpace(access.Port) == "" || access.VLAN < 1 || access.VLAN > 4094 {
			return ErrInvalidRequest
		}
		return nil
	case "rstp":
		return validateUpdate(request.Action, request.RSTP)
	case "bpdu_passthrough":
		return validateUpdate(request.Action, request.BPDUPassthrough)
	case "rstp_ports":
		return validateUpdate(request.Action, request.RSTPPort)
	case "loop_detection":
		return validateUpdate(request.Action, request.LoopDetection)
	case "lag_config":
		return validateUpdate(request.Action, request.LAG)
	case "lacp":
		return validateUpdate(request.Action, request.LACP)
	case "lacp_ports":
		return validateUpdate(request.Action, request.LACPPort)
	case "igmp_config":
		return validateUpdate(request.Action, request.IGMPConfig)
	case "mld_config":
		return validateUpdate(request.Action, request.MLDConfig)
	case "igmp_fast_leave":
		return validateUpdate(request.Action, request.IGMPFastLeave)
	case "mld_fast_leave":
		return validateUpdate(request.Action, request.MLDFastLeave)
	case "dhcp_snooping":
		return validateUpdate(request.Action, request.DHCPSnooping)
	case "mirror_sessions":
		return validateUpdate(request.Action, request.Mirror)
	case "poe_ports":
		return validateUpdate(request.Action, request.PoE)
	case "qos":
		return validateUpdate(request.Action, request.QoSGlobal)
	case "mstp_region":
		return validateUpdate(request.Action, request.MSTPRegion)
	case "mstp_instances":
		if request.MSTPInstance == nil {
			return ErrInvalidRequest
		}
		intent := *request.MSTPInstance
		intent.Action = request.Action
		return intent.Validate()
	case "arp_inspection":
		return validateUpdate(request.Action, request.DAI)
	case "storm_control":
		if request.Action != "update" || request.StormControl == nil {
			return ErrInvalidRequest
		}
		return request.StormControl.Validate()
	case "qos_ports":
		if request.Action != "update" || request.PortQoS == nil {
			return ErrInvalidRequest
		}
		return request.PortQoS.Validate()
	case "lldp":
		if request.Action != "update" || request.LLDP == nil {
			return ErrInvalidRequest
		}
		return request.LLDP.Validate()
	case "management_ipv4":
		if request.Action != "update" || request.ManagementIPv4 == nil {
			return ErrInvalidRequest
		}
		return request.ManagementIPv4.Validate()
	case "system_settings":
		return validateUpdate(request.Action, request.SystemSettings)
	case "management_web":
		return validateUpdate(request.Action, request.ManagementWeb)
	case "syslog":
		return request.Syslog.Validate(request.Action)
	case "ntp":
		if request.Action != "update" {
			return ErrInvalidRequest
		}
		return request.NTP.Validate()
	case "boot_firmware":
		return request.BootFirmware.Validate(request.Action, "image")
	case "boot_configuration":
		return request.BootConfig.Validate(request.Action, "config")
	case "vlan_mode":
		return request.VLANMode.Validate(request.Action)
	case "vlan":
		vlan := request.VLAN
		if vlan == nil || vlan.ID < 1 || vlan.ID > 4094 {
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
		if request.Action != "update" || port == nil || strings.TrimSpace(port.Port) == "" {
			return ErrInvalidRequest
		}
		if port.Force && !port.DescriptionOnly() {
			return ErrInvalidRequest
		}
		if port.PVID != nil && (*port.PVID < 1 || *port.PVID > 4094) {
			return ErrInvalidRequest
		}
	case "telnet_cli", "ssh_cli":
		setting := request.TelnetCLI
		if request.Resource == "ssh_cli" {
			setting = request.SSHCLI
		}
		if request.Action != "update" || setting == nil || setting.Enabled == nil {
			return ErrInvalidRequest
		}
	default:
		return ErrInvalidRequest
	}
	return nil
}

func validateUpdate[T interface{ Validate() error }](action string, intent *T) error {
	if action != "update" || intent == nil {
		return ErrInvalidRequest
	}
	return (*intent).Validate()
}

func (c *Client) Plan(ctx context.Context, request Mutation) (Result, error) {
	return c.mutate(ctx, request, false)
}

// LiveMutationPorts reports known live targets for mutation advisory output.
func (c *Client) LiveMutationPorts(ctx context.Context, request Mutation) []string {
	return c.connection.LiveMutationPorts(ctx, request)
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
