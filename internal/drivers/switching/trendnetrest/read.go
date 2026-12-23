package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cavanaug/switchctl/internal/switches"
)

type nativeVLAN struct {
	ID        int     `json:"vlanID"`
	Name      *string `json:"vlanName"`
	Tagged    *string `json:"tagged_ports"`
	Untagged  *string `json:"untagged_ports"`
	Forbidden *string `json:"forbidden_ports"`
	Advertise *bool   `json:"advertise_state"`
}

func (d *device) nativeVLANs(ctx context.Context) ([]nativeVLAN, error) {
	var reply struct {
		VLANs []nativeVLAN `json:"vlanConfs"`
	}
	if err := d.get(ctx, "/api/customize_vlan", &reply); err != nil {
		return nil, err
	}
	return reply.VLANs, nil
}

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	rows, err := d.nativeVLANs(ctx)
	if err != nil {
		return nil, err
	}
	return d.profile.decodeVLANs(rows)
}

func (p portLayout) decodeVLANs(rows []nativeVLAN) ([]switches.VLAN, error) {
	if len(rows) == 0 {
		return nil, errors.New("TRENDnet returned no VLAN rows")
	}
	vlans := make([]switches.VLAN, 0, len(rows))
	seenVLAN := make(map[int]bool, len(rows))
	for _, row := range rows {
		if !validVLAN(row.ID) || seenVLAN[row.ID] || row.Name == nil ||
			row.Tagged == nil || row.Untagged == nil || row.Forbidden == nil {
			return nil, errors.New("TRENDnet returned an invalid or duplicate VLAN row")
		}
		seenVLAN[row.ID] = true
		seenMember := p.portSet()
		tagged, errTagged := p.vlanMembers(*row.Tagged, seenMember)
		untagged, errUntagged := p.vlanMembers(*row.Untagged, seenMember)
		_, errForbidden := p.vlanMembers(*row.Forbidden, seenMember)
		if errTagged != nil || errUntagged != nil || errForbidden != nil {
			return nil, fmt.Errorf("TRENDnet returned invalid membership for VLAN %d", row.ID)
		}
		vlans = append(vlans, switches.VLAN{ID: row.ID, Name: *row.Name, Tagged: tagged, Untagged: untagged})
	}
	if !seenVLAN[1] {
		return nil, errors.New("TRENDnet VLAN table is missing default VLAN 1")
	}
	slices.SortFunc(vlans, func(a, b switches.VLAN) int { return a.ID - b.ID })
	return vlans, nil
}

func validVLAN(id int) bool { return id >= 1 && id <= 4094 }

// portNumber gives logical trunks their own range after the physical ports.
func (p portLayout) portNumber(id string) int {
	digits, trunk := strings.CutPrefix(id, "t")
	number, err := strconv.Atoi(digits)
	if err != nil || number < 1 || strconv.Itoa(number) != digits {
		return 0
	}
	if trunk && number <= p.trunkPorts {
		return p.physicalPorts + number
	}
	if !trunk && number <= p.physicalPorts {
		return number
	}
	return 0
}

func (p portLayout) portSet() []bool {
	return make([]bool, p.physicalPorts+p.trunkPorts+1)
}

func (p portLayout) vlanMembers(text string, seen []bool) ([]string, error) {
	members := make([]string, 0)
	if text == "" {
		return members, nil
	}
	for _, entry := range strings.Split(text, ",") {
		first, last, isRange := strings.Cut(entry, "-")
		start := p.portNumber(first)
		end := start
		if isRange {
			end = p.portNumber(last)
		}
		if start == 0 || end == 0 || (start > p.physicalPorts) != (end > p.physicalPorts) {
			return nil, errors.New("invalid VLAN port or range")
		}
		if end < start {
			start, end = end, start
		}
		for number := start; number <= end; number++ {
			if seen[number] {
				return nil, errors.New("duplicate VLAN port")
			}
			seen[number] = true
			id := strconv.Itoa(number)
			if number > p.physicalPorts {
				id = "t" + strconv.Itoa(number-p.physicalPorts)
			}
			members = append(members, id)
		}
	}
	return members, nil
}

type port struct {
	vlan   switches.PortVLAN
	status switches.PortStatus
}

var admissionModes = map[string]string{
	"acceptAll": "All", "taggedOnly": "Tagged Only", "untaggedOnly": "Untagged Only",
}

var speedModes = map[string]string{
	"Auto": "Auto", "ExtSpeed": "Extended",
	"10G": "10Gbps Full", "5G": "5Gbps Full", "2_5G": "2.5Gbps Full", "1G": "1Gbps Full",
	"100M_H": "100Mbps Half", "100M_F": "100Mbps Full", "10M_H": "10Mbps Half", "10M_F": "10Mbps Full",
}

type nativePort struct {
	ID          string  `json:"portID"`
	PVID        int     `json:"pvid"`
	Admission   string  `json:"acceptFrameType"`
	Enabled     *bool   `json:"enable"`
	Description *string `json:"description"`
	ConfigSpeed string  `json:"linkSpeedConf"`
	LinkSpeed   string  `json:"linkSpeed"`
	FlowControl *bool   `json:"flowControl"`
	Ingress     *bool   `json:"ingressFilter"`
	Isolation   *bool   `json:"isolation"`
	Priority    *int    `json:"802_1p"`
	MTU         *int    `json:"mtu"`
	SecurityMax *int    `json:"portSecMaxCount,omitempty"`
	BPDU        *bool   `json:"bpduForward,omitempty"`
	EAP         *bool   `json:"eapPassthrough,omitempty"`
	Tagged      *string `json:"tagged_vlans"`
	Untagged    *string `json:"untagged_vlans"`
}

func (d *device) nativePorts(ctx context.Context) ([]nativePort, error) {
	var reply struct {
		Ports []nativePort `json:"portConfs"`
	}
	if err := d.get(ctx, "/api/ports", &reply); err != nil {
		return nil, err
	}
	return reply.Ports, nil
}

func (d *device) ports(ctx context.Context) ([]port, error) {
	rows, err := d.nativePorts(ctx)
	if err != nil {
		return nil, err
	}
	return d.profile.decodePorts(rows)
}

func (p portLayout) decodePorts(rows []nativePort) ([]port, error) {
	ports := make([]port, p.physicalPorts)
	seen := p.portSet()
	for _, row := range rows {
		number := p.portNumber(row.ID)
		if number == 0 || seen[number] {
			return nil, errors.New("TRENDnet returned an invalid or duplicate port ID")
		}
		seen[number] = true
		if number > p.physicalPorts {
			continue
		}
		admission := admissionModes[row.Admission]
		speed := speedModes[row.ConfigSpeed]
		if !validVLAN(row.PVID) || admission == "" || speed == "" ||
			row.Enabled == nil || row.Description == nil || row.FlowControl == nil {
			return nil, fmt.Errorf("TRENDnet returned incomplete or invalid settings for port %d", number)
		}
		negotiated := speedModes[row.LinkSpeed]
		linkUp := row.LinkSpeed != "Disabled" && row.LinkSpeed != "Disconnected"
		if linkUp && (negotiated == "" || row.LinkSpeed == "Auto" || row.LinkSpeed == "ExtSpeed") {
			return nil, fmt.Errorf("TRENDnet returned an unrecognized link state for port %d", number)
		}
		admin, flow := "Disabled", "Off"
		if *row.Enabled {
			admin = "Enabled"
		}
		if *row.FlowControl {
			flow = "On"
		}
		ports[number-1] = port{
			vlan: switches.PortVLAN{Port: row.ID, PVID: row.PVID, Admission: admission, Isolated: row.Isolation},
			status: switches.PortStatus{
				Port: row.ID, Admin: admin, Speed: speed, Negotiated: negotiated, FlowControl: flow,
				Enabled: row.Enabled, LinkUp: &linkUp, Description: row.Description,
			},
		}
	}
	for number := 1; number <= p.physicalPorts; number++ {
		if !seen[number] {
			return nil, fmt.Errorf("TRENDnet port table is missing physical port %d", number)
		}
	}
	return ports, nil
}

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	ports, err := d.ports(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]switches.PortVLAN, 0, len(ports))
	for _, port := range ports {
		rows = append(rows, port.vlan)
	}
	return rows, nil
}

func (d *device) InterfaceDescriptions(ctx context.Context) ([]switches.PortStatus, error) {
	p := d.profile
	if !d.writeUI || !p.logicalDescriptions {
		return nil, switches.ErrUnsupported
	}
	native, err := d.nativePorts(ctx)
	if err != nil {
		return nil, err
	}
	physical, err := p.decodePorts(native)
	if err != nil {
		return nil, err
	}
	if len(native) != p.physicalPorts+p.trunkPorts {
		return nil, errors.New("TRENDnet description table is missing logical ports")
	}
	rows := make([]switches.PortStatus, len(native))
	for i, port := range physical {
		rows[i] = port.status
	}
	for _, row := range native {
		number := p.portNumber(row.ID)
		if number <= p.physicalPorts {
			continue
		}
		if row.Description == nil {
			return nil, fmt.Errorf("TRENDnet logical port %s is missing its description", row.ID)
		}
		status := switches.PortStatus{Port: row.ID, Description: row.Description, Enabled: row.Enabled}
		if row.Enabled != nil {
			status.Admin = "Disabled"
			if *row.Enabled {
				status.Admin = "Enabled"
			}
		}
		switch row.LinkSpeed {
		case "Disabled", "Disconnected":
			status.LinkUp = new(false)
		default:
			if speedModes[row.LinkSpeed] != "" && row.LinkSpeed != "Auto" && row.LinkSpeed != "ExtSpeed" {
				status.LinkUp = new(true)
			}
		}
		rows[number-1] = status
	}
	return rows, nil
}

func (d *device) LogicalPortDescription(ctx context.Context, id string) (switches.LogicalDescription, error) {
	p := d.profile
	number := p.portNumber(id)
	if number <= p.physicalPorts {
		return switches.LogicalDescription{}, switches.ErrNotFound
	}
	if !d.canEditLogicalDescriptions() {
		return switches.LogicalDescription{}, switches.ErrUnsupported
	}
	rows, err := d.InterfaceDescriptions(ctx)
	if err != nil {
		return switches.LogicalDescription{}, err
	}
	return switches.LogicalDescription{Port: id, Description: *rows[number-1].Description}, nil
}

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	ports, err := d.ports(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]switches.PortStatus, 0, len(ports))
	for _, p := range ports {
		rows = append(rows, p.status)
	}
	if d.profile.sfpInfo {
		// Optional reads share a deadline so an unavailable diagnostics page
		// does not delay the panel by a full HTTP timeout per cage.
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		var reads sync.WaitGroup
		parallel := d.profile.model == "TEG-3102WS" && d.profile.isPhysicalServicesStock()
		for i := d.profile.physicalPorts - d.profile.fiberPorts; i < len(rows) && ctx.Err() == nil; i++ {
			if parallel {
				reads.Go(func() {
					rows[i].SFPModule = d.sfpModule(ctx, rows[i].Port)
				})
			} else {
				rows[i].SFPModule = d.sfpModule(ctx, rows[i].Port)
			}
		}
		reads.Wait()
	}
	return rows, nil
}

func (d *device) sfpModule(ctx context.Context, port string) switches.SFPModule {
	var reply struct {
		SFPInformation struct {
			SFP struct {
				Present       *bool
				ConnectorType string
			}
		}
	}
	if err := d.get(ctx, "/api/ports/sfpinfomation/"+port, &reply); err != nil {
		return switches.SFPModuleUnknown
	}
	sfp := reply.SFPInformation.SFP
	if sfp.Present == nil {
		return switches.SFPModuleUnknown
	}
	if !*sfp.Present {
		return switches.SFPModuleEmpty
	}
	// The native UI reports connector names followed by SFF-8024 codes, e.g.
	// "LC  [ 0x07 ]". A nonseparable connector alone does not identify media.
	_, code, found := strings.Cut(sfp.ConnectorType, "[")
	code, closed := strings.CutSuffix(strings.TrimSpace(code), "]")
	if !found || !closed {
		return switches.SFPModuleUnknown
	}
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "0x01", "0x06", "0x07", "0x08", "0x09", "0x0a", "0x0b", "0x0c", "0x0d", "0x24", "0x25", "0x26", "0x27", "0x28":
		return switches.SFPModuleFiber
	case "0x21":
		return switches.SFPModuleDAC
	case "0x22":
		return switches.SFPModuleRJ45
	default:
		return switches.SFPModuleUnknown
	}
}

func (d *device) Inventory(ctx context.Context) (switches.Inventory, error) {
	vlans, err := d.VLANs(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	ports, err := d.ports(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	knownVLANs := make(map[int]bool, len(vlans))
	for _, vlan := range vlans {
		knownVLANs[vlan.ID] = true
	}
	interfaces := make([]switches.Interface, 0, len(ports))
	for _, port := range ports {
		if !knownVLANs[port.vlan.PVID] {
			return switches.Inventory{}, fmt.Errorf("TRENDnet inventory is inconsistent: port %s has PVID %d, absent from the VLAN table", port.vlan.Port, port.vlan.PVID)
		}
		interfaces = append(interfaces, switches.InterfaceFromPort(port.vlan, port.status))
	}
	inventory := switches.Inventory{VLANs: vlans, Interfaces: interfaces, LAGs: []switches.Aggregate{}}
	if d.hasStockLayer2Reads() {
		groups, err := d.LinkAggregation(ctx)
		if err != nil {
			return switches.Inventory{}, err
		}
		for _, group := range groups {
			inventory.LAGs = append(inventory.LAGs, switches.AggregateFromLAG(group))
		}
	}
	return inventory, nil
}
