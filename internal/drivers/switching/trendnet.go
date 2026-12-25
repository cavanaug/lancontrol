package switching

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/changeset"
	trendnet "github.com/cavanaug/switchctl/internal/drivers/switching/trendnetrpc"
	"github.com/cavanaug/switchctl/internal/switches"
)

type trendnetDevice struct {
	client                *trendnet.Client
	identity              switches.Identity
	ports                 int
	memberLAGDescriptions bool
}

func connectTRENDnet(ctx context.Context, target string, allowHTTP bool, credentials switches.Credentials) (*switches.Connection, error) {
	client, info, err := trendnet.Discover(ctx, target, allowHTTP, func() (string, string, error) {
		return credentials(true)
	})
	if err != nil {
		if errors.Is(err, trendnet.ErrNoLoginSurface) {
			return nil, switches.ErrNoMatch
		}
		return nil, trendnetError(err)
	}
	device := &trendnetDevice{
		client:                client,
		identity:              switches.Identity{Brand: "TRENDnet", Model: info.Model, Hardware: info.Hardware, Firmware: info.Firmware, Boot: info.Boot},
		ports:                 info.PortCount,
		memberLAGDescriptions: info.MemberLAGDescriptions,
	}
	services := switches.Services{VLAN: device, PortVLAN: device, LAG: device, Inventory: device, Status: device}
	if info.MemberLAGDescriptions {
		services.InterfaceDescRead = device
	}
	if info.Diagnostics {
		services.Counters, services.STP, services.LLDP = client, client, client
		services.IGMP, services.Loop = client, client
		services.IGMPConfigRead, services.LoopConfigRead = client, client
	}
	if info.TrafficCounters {
		services.TrafficCounters = client
		services.CounterDiscards = true
	}
	if info.MACTable {
		services.MAC = client
	}
	if info.LLDPConfig {
		services.LLDPRead, services.LLDPLocal = client, client
	}
	if info.LLDPWrite {
		services.LLDPWrite = device
	}
	if info.LoopPorts {
		services.LoopPortsRead = client
	}
	if info.LoopWrite {
		services.LoopConfigWrite = device
	}
	if info.MLDConfig {
		services.MLDConfigRead, services.MLDGroupsRead = client, client
	}
	if info.IGMPGroups {
		services.IGMPGroupsRead = client
	}
	if info.DHCPBindings {
		services.DHCPBindingsRead = client
	}
	if info.MSTP {
		services.MSTPRead = client
	}
	if info.MirroringRead {
		services.MirroringRead = device
	}
	if info.MirroringWrite {
		services.MirroringWrite = device
		services.MirroringRetainsConfig = true
	}
	if info.CableTest {
		services.CableTest = device
	}
	if info.SyslogRead {
		services.SyslogRead = device
	}
	if info.RSTPConfig {
		services.RSTPConfigRead = device
	}
	if info.RSTPConfigWrite {
		services.RSTPConfigWrite = device
	}
	if info.BPDUPassthroughRead {
		services.BPDUPassthroughRead = device
	}
	if info.BPDUPassthroughWrite {
		services.BPDUPassthroughWrite = device
	}
	if info.Backup {
		services.Backup = client
	}
	if info.DualBoot {
		services.ConfigBootRead, services.ConfigBootWrite = device, device
		services.FirmwareBootRead, services.FirmwareBootWrite = device, device
	}
	if client.StartupSaveAvailable() {
		services.StartupConfigRead, services.StartupSave = device, device
	}
	if info.Reboot {
		services.Reboot = device
	}
	if info.ManagementIPv4 {
		services.ManagementIPv4Read = device
	}
	if info.ManagementIPv4Plan {
		services.ManagementIPv4Plan = device
	}
	if info.ManagementIPv4Write {
		services.ManagementIPv4Write = device
	}
	if info.SystemInfo {
		services.SystemInfoRead = device
	}
	if info.NTPRead {
		services.NTPRead = device
	}
	if info.NTPWrite {
		services.NTPWrite = device
	}
	if info.SystemSettingsWrite {
		services.SystemSettingsWrite = device
	}
	if info.ManagementWebRead {
		services.ManagementWebRead = device
	}
	if info.ManagementWebWrite {
		services.ManagementWebWrite = device
	}
	var capabilityErr error
	switch {
	case info.WriteUIError == nil:
		services.VLANWrite = device
		services.InterfaceWrite = device
		services.PortProtectionForce = !info.Draft && info.Model == trendnet.Model
		if info.VLANChangeSet {
			services.ChangeSet = device
			services.ConfigCopyWrites = switches.CopyVLAN
		}
		if info.MemberLAGDescriptionWrite {
			services.LogicalDescEdit = device
		}
	case !errors.Is(info.WriteUIError, trendnet.ErrUnsupportedProfile):
		capabilityErr = info.WriteUIError
	}
	conn := &switches.Connection{
		Session: device, Family: "TRENDnet web RPC", Services: services, Draft: info.Draft,
		WriteCapabilityError: capabilityErr, NTPWriteProbeError: info.NTPWriteProbeError,
	}
	if info.RSTPConfig && info.Firmware == "1.00.003" && info.Boot == "2.00.001" {
		conn.FirmwareFeatures = switches.FirmwareMirroring | switches.FirmwareQoS | switches.FirmwarePortQoS |
			switches.FirmwareStormControl | switches.FirmwareSyslog | switches.FirmwareDHCPSnooping | switches.FirmwareDAI |
			switches.FirmwareLAGConfig | switches.FirmwareIGMPConfig | switches.FirmwareCableTest
		conn.FirmwareLimitations = switches.FirmwarePoE
	}
	hasStockWriter := info.Model == trendnet.Model && info.RSTPConfig
	if !info.LLDPWrite {
		conn.LLDPWriteError = switches.MissingWriter("LLDP")
		if hasStockWriter {
			conn.LLDPWriteError = switches.UnqualifiedWriter("LLDP")
		}
	}
	if !info.RSTPConfigWrite {
		conn.RSTPWriteError = switches.MissingWriter("RSTP")
		if hasStockWriter {
			conn.RSTPWriteError = switches.UnqualifiedWriter("RSTP")
		}
	}
	conn.BindStagedEdits()
	return conn, nil
}

func (d *trendnetDevice) Identity() switches.Identity { return d.identity }

func (d *trendnetDevice) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	sessions, err := d.client.PortMirroring(ctx)
	return sessions, trendnetError(err)
}

func (d *trendnetDevice) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	result, err := d.client.MutateMirroring(ctx, intent, apply)
	return result, trendnetError(err)
}

func (d *trendnetDevice) CableTest(ctx context.Context, port string) (switches.CableTestResult, error) {
	result, err := d.client.CableTest(ctx, port)
	return result, trendnetError(err)
}

func (d *trendnetDevice) Syslog(ctx context.Context) (switches.SyslogConfig, error) {
	config, err := d.client.Syslog(ctx)
	return config, trendnetError(err)
}

// The native client logs out before returning from each operation.
func (d *trendnetDevice) Close() {}

func (d *trendnetDevice) ConfigurationBoot(ctx context.Context) (switches.ConfigurationBoot, error) {
	state, err := d.client.ConfigurationBoot(ctx)
	return state, trendnetError(err)
}

func (d *trendnetDevice) FirmwareBoot(ctx context.Context) (switches.FirmwareBoot, error) {
	state, err := d.client.FirmwareBoot(ctx)
	return state, trendnetError(err)
}

func (d *trendnetDevice) RSTPConfig(ctx context.Context) (switches.RSTPConfig, error) {
	config, err := d.client.RSTPConfig(ctx)
	return config, trendnetError(err)
}

func (d *trendnetDevice) MutateRSTP(ctx context.Context, intent switches.RSTPIntent, apply bool) (switches.Result, error) {
	result, err := d.client.MutateRSTP(ctx, intent, apply)
	return result, trendnetError(err)
}

func (d *trendnetDevice) BPDUPassthrough(ctx context.Context) ([]switches.BPDUPassthroughPort, error) {
	ports, err := d.client.BPDUPassthrough(ctx)
	return ports, trendnetError(err)
}

func (d *trendnetDevice) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	result, err := d.client.MutateLoopDetection(ctx, intent, apply)
	return result, trendnetError(err)
}

func (d *trendnetDevice) MutateBPDUPassthrough(ctx context.Context, intent switches.BPDUPassthroughIntent, apply bool) (switches.Result, error) {
	result, err := d.client.MutateBPDUPassthrough(ctx, intent, apply)
	return result, trendnetError(err)
}

func (d *trendnetDevice) Reboot(ctx context.Context) (switches.RebootResult, error) {
	result, err := d.client.Reboot(ctx)
	return result, trendnetError(err)
}

func (d *trendnetDevice) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	info, err := d.client.ManagementIPv4(ctx)
	return info, trendnetError(err)
}

func (d *trendnetDevice) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	result, err := d.client.PlanManagementIPv4(ctx, intent)
	return result, trendnetError(err)
}

func (d *trendnetDevice) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	result, err := d.client.ApplyManagementIPv4(ctx, intent)
	return result, trendnetError(err)
}

func (d *trendnetDevice) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	info, err := d.client.SystemInfo(ctx)
	return info, trendnetError(err)
}

func (d *trendnetDevice) ManagementWeb(ctx context.Context) (switches.ManagementWeb, error) {
	cfg, err := d.client.ManagementWeb(ctx)
	return cfg, trendnetError(err)
}

func (d *trendnetDevice) MutateManagementWeb(ctx context.Context, intent switches.ManagementWebIntent, apply bool) (switches.Result, error) {
	res, err := d.client.MutateManagementWeb(ctx, intent, apply)
	return res, trendnetError(err)
}

func (d *trendnetDevice) NTP(ctx context.Context) (switches.NTPConfig, error) {
	state, err := d.client.NTP(ctx)
	return state, trendnetError(err)
}

func (d *trendnetDevice) MutateNTP(ctx context.Context, intent switches.NTPIntent, apply bool) (switches.Result, error) {
	result, err := d.client.MutateNTP(ctx, intent, apply)
	return result, trendnetError(err)
}

func (d *trendnetDevice) WritableSystemSettings() switches.SystemSetting {
	return d.client.WritableSystemSettings()
}

func (d *trendnetDevice) MutateSystemSettings(ctx context.Context, intent switches.SystemSettingsIntent, apply bool) (switches.Result, error) {
	result, err := d.client.MutateSystemSettings(ctx, intent, apply)
	return result, trendnetError(err)
}

func (d *trendnetDevice) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	state, err := d.client.Read(ctx)
	if err != nil {
		return nil, trendnetError(err)
	}
	return trendnetVLANs(state.VLANs), nil
}

func (d *trendnetDevice) StaticVLANs(ctx context.Context) ([]switches.VLAN, error) {
	vlans, err := d.client.StaticVLANs(ctx)
	if err != nil {
		return nil, trendnetError(err)
	}
	return trendnetVLANs(vlans), nil
}

func (d *trendnetDevice) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	interfaces, err := d.client.PortVLANs(ctx)
	if err != nil {
		return nil, trendnetError(err)
	}
	ports := make([]switches.PortVLAN, 0, len(interfaces))
	for _, id := range slices.Sorted(maps.Keys(interfaces)) {
		port := interfaces[id]
		ports = append(ports, switches.PortVLAN{Port: strconv.Itoa(port.Port), PVID: port.PVID, Admission: port.Admission})
	}
	return ports, nil
}

func (d *trendnetDevice) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	interfaces, err := d.client.PhysicalStatus(ctx)
	if err != nil {
		return nil, trendnetError(err)
	}
	return trendnetPortStatus(interfaces), nil
}

func (d *trendnetDevice) WithPortTopology(ctx context.Context, use func([]switches.PortStatus, switches.STPReader, switches.LLDPReader)) error {
	return trendnetError(d.client.WithPortTopology(ctx, func(ports map[int]trendnet.Interface, stp switches.STPReader, lldp switches.LLDPReader) {
		use(trendnetPortStatus(ports), stp, lldp)
	}))
}

func trendnetPortStatus(interfaces map[int]trendnet.Interface) []switches.PortStatus {
	ports := make([]switches.PortStatus, 0, len(interfaces))
	for _, id := range slices.Sorted(maps.Keys(interfaces)) {
		port := interfaces[id]
		iface := trendnetInterface(port)
		ports = append(ports, switches.PortStatus{
			Port: iface.Port, LinkUp: iface.LinkUp, Enabled: iface.Enabled, Description: iface.Description,
			Negotiated: port.Negotiated,
		})
	}
	return ports
}

func (d *trendnetDevice) InterfaceDescriptions(ctx context.Context) ([]switches.PortStatus, error) {
	state, err := d.client.Read(ctx)
	if err != nil {
		return nil, trendnetError(err)
	}
	ports := trendnetPortStatus(state.Interfaces)
	for _, lag := range state.LAGs {
		description, err := state.LAGDescription(lag.ID)
		if err != nil {
			return nil, trendnetError(err)
		}
		var value *string
		if description.Description != "" {
			value = &description.Description
		}
		ports = append(ports, switches.PortStatus{Port: description.Port, Description: value})
	}
	return ports, nil
}

func (d *trendnetDevice) LogicalPortDescription(ctx context.Context, port string) (switches.LogicalDescription, error) {
	id, ok := trendnetLogicalPort(port)
	if !ok {
		return switches.LogicalDescription{}, switches.ErrNotFound
	}
	state, err := d.client.Read(ctx)
	if err != nil {
		return switches.LogicalDescription{}, trendnetError(err)
	}
	description, err := state.LAGDescription(id)
	if err == nil && len(description.Members) == 0 {
		return description, fmt.Errorf("%w: %s has no configured members", switches.ErrConflict, port)
	}
	return description, trendnetError(err)
}

func trendnetLogicalPort(port string) (int, bool) {
	number, found := strings.CutPrefix(port, "po")
	id, err := strconv.Atoi(number)
	return id, found && err == nil && id > 0 && strconv.Itoa(id) == number
}

func (d *trendnetDevice) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	state, err := d.client.Read(ctx)
	if err != nil {
		return nil, trendnetError(err)
	}
	lags := make([]switches.LAG, 0, len(state.LAGs))
	for _, lag := range state.LAGs {
		group := trendnetLAG(lag)
		if d.memberLAGDescriptions {
			group.LogicalPort = "po" + group.ID
		}
		lags = append(lags, group)
	}
	return lags, nil
}

func (d *trendnetDevice) Inventory(ctx context.Context) (switches.Inventory, error) {
	state, err := d.client.Read(ctx)
	if err != nil {
		return switches.Inventory{}, trendnetError(err)
	}
	ports := make([]switches.Interface, 0, len(state.Interfaces))
	for _, id := range slices.Sorted(maps.Keys(state.Interfaces)) {
		ports = append(ports, trendnetInterface(state.Interfaces[id]))
	}
	lags := make([]switches.Aggregate, 0, len(state.LAGs))
	for _, lag := range state.LAGs {
		lags = append(lags, switches.AggregateFromLAG(trendnetLAG(lag)))
	}
	return switches.Inventory{VLANs: trendnetVLANs(state.VLANs), Interfaces: ports, LAGs: lags}, nil
}

func (d *trendnetDevice) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	switch request.Resource {
	case "lldp":
		if request.Action != "update" || request.LLDP == nil {
			return switches.Result{}, switches.ErrInvalidRequest
		}
		result, err := d.client.MutateLLDP(ctx, *request.LLDP, apply)
		return result, trendnetError(err)
	case "boot_configuration":
		result, err := d.client.SelectConfigurationBoot(ctx, request.BootConfig, request.Action, apply)
		return result, trendnetError(err)
	case "boot_firmware":
		result, err := d.client.SelectFirmwareBoot(ctx, request.BootFirmware, request.Action, apply)
		return result, trendnetError(err)
	}
	if v := request.VLAN; v != nil {
		intent, err := d.vlanIntent(v, request.Action)
		if err != nil {
			return switches.Result{}, err
		}
		change, err := d.client.ChangeVLAN(ctx, intent, request.Action, apply)
		if err != nil {
			return switches.Result{}, trendnetError(err)
		}
		return normalizeChange(change, trendnetVLAN), nil
	}
	in := request.Interface
	if in != nil && d.memberLAGDescriptions {
		if id, ok := trendnetLogicalPort(in.Port); ok {
			if switches.PortProtectionFromContext(ctx).Force {
				return switches.Result{}, switches.ErrUnsupported
			}
			if !in.DescriptionOnly() || in.Force {
				return switches.Result{}, switches.ErrInvalidRequest
			}
			result, err := d.client.ChangeLAGDescription(ctx, id, *in.Description, in.ExpectedLAGMembers, apply)
			return result, trendnetError(err)
		}
	}
	if in == nil || in.Isolated != nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	port, err := d.physicalPort(in.Port)
	if err != nil {
		return switches.Result{}, err
	}
	intent := trendnet.InterfaceIntent{
		Port: port, PVID: in.PVID, Description: in.Description, Enabled: in.Enabled, Admission: in.Admission,
	}
	if in.Expected != nil {
		intent.ExpectedPVID = &in.Expected.PVID
		intent.ExpectedAdmission = &in.Expected.Admission
	}
	change, err := d.client.ChangeInterface(ctx, intent, apply)
	if err != nil {
		return switches.Result{}, trendnetError(err)
	}
	return normalizeChange(change, trendnetInterface), nil
}

func (d *trendnetDevice) vlanIntent(v *switches.VLANIntent, action string) (trendnet.VLANIntent, error) {
	intent := trendnet.VLANIntent{ID: v.ID}
	if v.Expected != nil {
		tagged, err := d.physicalPorts(&v.Expected.Tagged)
		if err != nil {
			return intent, err
		}
		untagged, err := d.physicalPorts(&v.Expected.Untagged)
		if err != nil {
			return intent, err
		}
		intent.Expected = &trendnet.VLAN{ID: v.Expected.ID, Name: v.Expected.Name, Tagged: *tagged, Untagged: *untagged}
	}
	if action != "delete" {
		if v.Name != nil {
			intent.Name = *v.Name
		}
		var err error
		intent.Tagged, err = d.physicalPorts(v.Tagged)
		if err != nil {
			return intent, err
		}
		intent.Untagged, err = d.physicalPorts(v.Untagged)
		if err != nil {
			return intent, err
		}
	}
	return intent, nil
}

func (d *trendnetDevice) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	native, err := d.vlanChangeSetOperations(ops)
	if err != nil {
		return changeset.Preview{}, err
	}
	preview, err := d.client.PreviewVLANChangeSet(ctx, native)
	normalizeTRENDnetChangeSet(preview.Steps)
	return preview, trendnetError(err)
}

func (d *trendnetDevice) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
	native, err := d.vlanChangeSetOperations(ops)
	if err != nil {
		result := changeset.Result{Steps: make([]changeset.Step, len(ops))}
		for i, op := range ops {
			result.Steps[i] = changeset.Step{Step: op.Step, Status: "not_attempted"}
		}
		result.Steps[len(native)].Status = "failed_before_write"
		return result, err
	}
	result, err := d.client.CommitVLANChangeSet(ctx, native, preview)
	normalizeTRENDnetChangeSet(result.Steps)
	return result, trendnetError(err)
}

func (d *trendnetDevice) vlanChangeSetOperations(ops []changeset.Operation[switches.Mutation]) ([]changeset.Operation[trendnet.VLANChange], error) {
	native := make([]changeset.Operation[trendnet.VLANChange], 0, len(ops))
	for _, op := range ops {
		mutation := op.Mutation
		if mutation.Resource != "vlan" || mutation.VLAN == nil {
			return native, fmt.Errorf("step %d: %w: TRENDnet change sets support static VLAN edits", op.Step, switches.ErrUnsupported)
		}
		intent, err := d.vlanIntent(mutation.VLAN, mutation.Action)
		if err != nil {
			return native, fmt.Errorf("step %d: %w", op.Step, err)
		}
		native = append(native, changeset.Operation[trendnet.VLANChange]{
			Step: op.Step, Force: op.Force, Mutation: trendnet.VLANChange{Action: mutation.Action, Intent: intent},
		})
	}
	return native, nil
}

func normalizeTRENDnetChangeSet(steps []changeset.Step) {
	for i := range steps {
		if vlan, ok := steps[i].Before.(*trendnet.VLAN); ok {
			steps[i].Before = trendnetVLAN(*vlan)
		}
		if vlan, ok := steps[i].After.(*trendnet.VLAN); ok {
			steps[i].After = trendnetVLAN(*vlan)
		}
	}
}

func normalizeChange[T, U any](change trendnet.Transition[T], normalize func(T) U) switches.Result {
	result := switches.Result{Changed: change.Changed}
	if change.Before != nil {
		result.Before = normalize(*change.Before)
	}
	if change.After != nil {
		result.After = normalize(*change.After)
	}
	return result
}

func trendnetVLANs(rows map[int]trendnet.VLAN) []switches.VLAN {
	vlans := make([]switches.VLAN, 0, len(rows))
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		vlans = append(vlans, trendnetVLAN(rows[id]))
	}
	return vlans
}

func trendnetVLAN(vlan trendnet.VLAN) switches.VLAN {
	return switches.VLAN{ID: vlan.ID, Name: vlan.Name, Tagged: portIDs(vlan.Tagged), Untagged: portIDs(vlan.Untagged)}
}

func trendnetInterface(port trendnet.Interface) switches.Interface {
	row := switches.Interface{Port: strconv.Itoa(port.Port), PVID: &port.PVID, Admission: port.Admission}
	if !port.Combo {
		row.Description, row.Enabled = &port.Description, &port.Enabled
	}
	if port.LinkKnown {
		row.LinkUp = &port.LinkUp
	}
	return row
}

func trendnetLAG(lag trendnet.LAG) switches.LAG {
	result := switches.LAG{
		ID: strconv.Itoa(lag.ID), Members: portIDs(lag.Members), Mode: lag.Mode,
		ChannelGroup: lag.ID, LACPRole: lag.LACPRole,
	}
	if lag.ActiveMembers != nil {
		result.ActiveMembers = portIDs(lag.ActiveMembers)
	}
	return result
}

func portIDs(ports []int) []string {
	ids := make([]string, len(ports))
	for i, port := range ports {
		ids[i] = strconv.Itoa(port)
	}
	return ids
}

func (d *trendnetDevice) StartupConfig(ctx context.Context) (switches.StartupConfiguration, error) {
	config, err := d.client.StartupConfig(ctx)
	return config, trendnetError(err)
}

func (d *trendnetDevice) SaveStartup(ctx context.Context) (switches.StartupSaveResult, error) {
	result, err := d.client.SaveStartup(ctx)
	return result, trendnetError(err)
}

func (d *trendnetDevice) physicalPort(id string) (int, error) {
	port, err := strconv.Atoi(id)
	if err != nil || strconv.Itoa(port) != id || port < 1 || port > d.ports {
		return 0, switches.ErrNotFound
	}
	return port, nil
}

func (d *trendnetDevice) physicalPorts(ids *[]string) (*[]int, error) {
	if ids == nil {
		return nil, nil
	}
	ports := make([]int, 0, len(*ids))
	for _, id := range *ids {
		port, err := d.physicalPort(id)
		if err != nil {
			return nil, switches.ErrInvalidRequest
		}
		ports = append(ports, port)
	}
	return &ports, nil
}

func trendnetError(err error) error {
	var attempted *trendnet.AttemptedError
	switch {
	case errors.As(err, &attempted):
		return errors.Join(switches.ErrApplyUncertain, err)
	case errors.Is(err, trendnet.ErrUnsupportedProfile):
		return errors.Join(switches.ErrUnsupported, err)
	case errors.Is(err, trendnet.ErrInvalidIntent):
		return errors.Join(switches.ErrInvalidRequest, err)
	case errors.Is(err, trendnet.ErrNotFound):
		return errors.Join(switches.ErrNotFound, err)
	case errors.Is(err, trendnet.ErrConflict):
		return errors.Join(switches.ErrConflict, err)
	default:
		return err
	}
}
