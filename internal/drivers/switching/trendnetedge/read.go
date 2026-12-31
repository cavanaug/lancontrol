package trendnetedge

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type nativePort struct {
	link, admin, mode, speed, flow int
}

var portModes = [...]string{"Auto", "10/Half", "10/Full", "100/Half", "100/Full", "1000/Full"}

func (p nativePort) status(index int) switches.PortStatus {
	enabled, link := p.admin == 1, p.link == 2
	status := switches.PortStatus{
		Port: strconv.Itoa(index + 1), Admin: "Disabled", Speed: portModes[p.mode],
		FlowControl: "Off", Enabled: &enabled, LinkUp: &link,
	}
	if enabled {
		status.Admin = "Enabled"
	}
	if link {
		status.Negotiated = portModes[p.speed]
	}
	if p.flow == 1 {
		status.FlowControl = "On"
	}
	return status
}

func (d *device) readPorts(ctx context.Context) ([]nativePort, dataScript, error) {
	data, err := d.script(ctx, portScript)
	if err != nil {
		return nil, nil, err
	}
	ports, err := d.decodePorts(data)
	return ports, data, err
}

func (d *device) decodePorts(data dataScript) ([]nativePort, error) {
	var table [][]*int
	if data.decode("ds_PortSetting", &table) != nil || len(table) != d.ports {
		return nil, invalidData("physical port table")
	}
	ports := make([]nativePort, len(table))
	limits := [...]int{2, 1, len(portModes) - 1, len(portModes) - 1, 1}
	for index, row := range table {
		if len(row) != len(limits) {
			return nil, invalidData("physical port row")
		}
		for i, value := range row {
			if value == nil || *value < 0 || *value > limits[i] {
				return nil, invalidData("physical port field")
			}
		}
		port := nativePort{link: *row[0], admin: *row[1], mode: *row[2], speed: *row[3], flow: *row[4]}
		if port.link == 2 && (port.speed == 0 || port.admin == 0) {
			return nil, invalidData("active physical port")
		}
		ports[index] = port
	}
	return ports, nil
}

type portView struct {
	ports    []nativePort
	portsErr error
	trunks   nativeTrunks
	trunkErr error
	inline   bool
}

var portViewKey = readsnapshot.NewKey[portView]("edge-port-script", "switch-state")
var trunkViewKey = readsnapshot.NewKey[nativeTrunks]("edge-trunk-script", "switch-state")

func (d *device) readPortView(ctx context.Context) (portView, error) {
	return readsnapshot.Get(ctx, &d.reads, portViewKey, 0, func(ctx context.Context) (portView, error) {
		data, err := d.script(ctx, portScript)
		if err != nil {
			return portView{}, err
		}
		// The two tables share a script but are validated independently.
		// Failure in one must not disable the other reader.
		var view portView
		view.ports, view.portsErr = d.decodePorts(data)
		view.inline = hasTrunks(data)
		if view.inline {
			view.trunks, view.trunkErr = d.decodeTrunks(data)
		}
		return view, nil
	})
}

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	view, err := d.readPortView(ctx)
	if err != nil {
		return nil, err
	}
	if view.portsErr != nil {
		return nil, view.portsErr
	}
	result := make([]switches.PortStatus, len(view.ports))
	for i, port := range view.ports {
		result[i] = port.status(i)
	}
	return result, nil
}

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	return d.lagMembership(ctx, false)
}

func (d *device) ConfiguredLAGs(ctx context.Context) ([]switches.LAG, error) {
	return d.lagMembership(ctx, true)
}

func (d *device) lagMembership(ctx context.Context, configured bool) ([]switches.LAG, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	view, err := d.readPortView(ctx)
	if err != nil {
		return nil, err
	}
	trunks, err := view.trunks, view.trunkErr
	if !view.inline {
		trunks, err = readsnapshot.Get(ctx, &d.reads, trunkViewKey, 0, func(ctx context.Context) (nativeTrunks, error) {
			return d.readTrunks(ctx, nil)
		})
	}
	if err != nil {
		return nil, err
	}
	masks := trunks.enabledMasks()
	mode := switches.LAGModeStatic
	if configured && !trunks.enabled {
		masks, mode = trunks.masks, switches.LAGModeDisabled
	}
	groups := make([]switches.LAG, 0, len(masks))
	for index, mask := range masks {
		var members []string
		for port, bit := range mask {
			if bit == '1' {
				members = append(members, strconv.Itoa(port+1))
			}
		}
		if len(members) != 0 {
			// Both stock profiles support only static trunks. The trunk page
			// reports configured members, without operational membership.
			groups = append(groups, switches.LAG{ID: trunkID(index), Members: members, Mode: string(mode)})
		}
	}
	return groups, nil
}

type nativeTrunks struct {
	enabled bool
	masks   []string
}

// The stock FDB labels logical ports poN, where N is the one-based trunk slot.
func trunkID(slot int) string { return "po" + strconv.Itoa(slot+1) }

func (t nativeTrunks) enabledMasks() []string {
	if !t.enabled {
		return nil
	}
	return t.masks
}

func hasTrunks(data dataScript) bool {
	return data["ds_TrunkStat"] != nil && data["ds_TrunkList"] != nil
}

func (d *device) readTrunks(ctx context.Context, data dataScript) (nativeTrunks, error) {
	if !hasTrunks(data) {
		var err error
		data, err = d.script(ctx, "/DS/Trunking.js")
		if err != nil {
			return nativeTrunks{}, err
		}
	}
	return d.decodeTrunks(data)
}

func (d *device) decodeTrunks(data dataScript) (nativeTrunks, error) {
	on, err := data.number("ds_TrunkStat", 0, 1)
	if err != nil {
		return nativeTrunks{}, err
	}
	var trunks []string
	if data.decode("ds_TrunkList", &trunks) != nil || len(trunks) != d.trunks {
		return nativeTrunks{}, invalidData("trunk membership table")
	}
	for _, mask := range trunks {
		if !validBitmap(mask, d.ports, "01") {
			return nativeTrunks{}, invalidData("trunk membership")
		}
	}
	return nativeTrunks{enabled: on == 1, masks: trunks}, nil
}

type nativeVLAN struct {
	id         int
	name       string
	members    string
	management bool
}

func (v nativeVLAN) resource() switches.VLAN {
	result := switches.VLAN{ID: v.id, Name: v.name, Tagged: []string{}, Untagged: []string{}}
	for i, mode := range v.members {
		switch mode {
		case 'T':
			result.Tagged = append(result.Tagged, strconv.Itoa(i+1))
		case 'U':
			result.Untagged = append(result.Untagged, strconv.Itoa(i+1))
		}
	}
	return result
}

type nativeVLANState struct {
	vlans      map[int]nativeVLAN
	pvids      []int
	management int
}

func (d *device) readVLANs(ctx context.Context) (nativeVLANState, dataScript, error) {
	data, err := d.script(ctx, vlanScript)
	if err != nil {
		return nativeVLANState{}, nil, err
	}
	enabled, err := data.number("ds_QVEnable", 0, 1)
	if err != nil {
		return nativeVLANState{}, nil, err
	}
	if enabled != 1 {
		return nativeVLANState{}, nil, fmt.Errorf("%w: EdgeSmart 802.1Q VLAN mode is disabled", switches.ErrUnsupported)
	}
	var rows []dataRow
	var pvids []*int
	if data.decode("ds_QVLANList", &rows) != nil || len(rows) == 0 || len(rows) > d.maxVLANs ||
		data.decode("ds_PVID", &pvids) != nil || len(pvids) != d.ports {
		return nativeVLANState{}, nil, invalidData("VLAN or PVID table")
	}
	state := nativeVLANState{vlans: make(map[int]nativeVLAN, len(rows)), pvids: make([]int, len(pvids))}
	for _, row := range rows {
		var vlan nativeVLAN
		var management int
		if !row.decode(&vlan.id, &vlan.name, &vlan.members, &management) ||
			!validVID(vlan.id) || !validBitmap(vlan.members, d.ports, "TU0") ||
			management < 0 || management > 1 || state.vlans[vlan.id].id != 0 {
			return nativeVLANState{}, nil, invalidData("VLAN row")
		}
		vlan.management = management == 1
		if vlan.management {
			if state.management != 0 {
				return nativeVLANState{}, nil, invalidData("management VLAN flags")
			}
			state.management = vlan.id
		}
		state.vlans[vlan.id] = vlan
	}
	if state.vlans[1].id == 0 {
		return nativeVLANState{}, nil, invalidData("default VLAN")
	}
	for index, pvid := range pvids {
		if pvid == nil || !validVID(*pvid) {
			return nativeVLANState{}, nil, invalidData("port PVID")
		}
		state.pvids[index] = *pvid
		if !state.validPVID(index, *pvid) {
			return nativeVLANState{}, nil, invalidData("VLAN membership for port PVID")
		}
	}
	return state, data, nil
}

func (s nativeVLANState) validPVID(index, pvid int) bool {
	if vlan, present := s.vlans[pvid]; present && vlan.members[index] != '0' {
		return true
	}
	// The switch permits its default PVID for a port with no VLAN membership.
	if pvid != 1 {
		return false
	}
	for _, vlan := range s.vlans {
		if vlan.members[index] != '0' {
			return false
		}
	}
	return true
}

var vlanViewKey = readsnapshot.NewKey[nativeVLANState]("edge-qvlan-script", "switch-state")

func (d *device) readVLANView(ctx context.Context) (nativeVLANState, error) {
	return readsnapshot.Get(ctx, &d.reads, vlanViewKey, 0, func(ctx context.Context) (nativeVLANState, error) {
		state, _, err := d.readVLANs(ctx)
		return state, err
	})
}

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state, err := d.readVLANView(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]switches.VLAN, 0, len(state.vlans))
	for _, vlan := range state.vlans {
		result = append(result, vlan.resource())
	}
	slices.SortFunc(result, func(a, b switches.VLAN) int { return a.ID - b.ID })
	return result, nil
}

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	state, err := d.readVLANView(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]switches.PortVLAN, len(state.pvids))
	for index, pvid := range state.pvids {
		result[index] = switches.PortVLAN{Port: strconv.Itoa(index + 1), PVID: pvid}
	}
	return result, nil
}

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	config, _, err := d.managementIPv4(ctx)
	return config, err
}

type nativeManagementIPv4 struct {
	mode, retry            int
	address, mask, gateway string
}

func (d *device) readManagementIPv4(ctx context.Context) (switches.ManagementIPv4, nativeManagementIPv4, error) {
	return d.managementIPv4(readsnapshot.Bypass(ctx))
}

func (d *device) managementIPv4(ctx context.Context) (switches.ManagementIPv4, nativeManagementIPv4, error) {
	var native nativeManagementIPv4
	data, err := d.script(ctx, systemScript)
	if err != nil {
		return switches.ManagementIPv4{}, native, err
	}
	var row dataRow
	if data.decode("ds_IPInfo", &row) != nil || !row.decode(&native.mode, &native.address, &native.mask, &native.gateway, &native.retry) ||
		(native.mode != 0 && native.mode != 1) {
		return switches.ManagementIPv4{}, native, invalidData("IPv4 settings")
	}
	ip, ipErr := netip.ParseAddr(native.address)
	subnet, maskErr := netip.ParseAddr(native.mask)
	if ipErr != nil || maskErr != nil || !ip.Is4() || !subnet.Is4() {
		return switches.ManagementIPv4{}, native, invalidData("IPv4 address or netmask")
	}
	maskBytes := subnet.As4()
	prefix, bits := net.IPMask(maskBytes[:]).Size()
	if bits != 32 || (native.gateway != "0.0.0.0" && !switches.IPv4Host(native.gateway)) {
		return switches.ManagementIPv4{}, native, invalidData("IPv4 netmask or gateway")
	}
	state, err := d.readVLANView(ctx)
	if err != nil {
		return switches.ManagementIPv4{}, native, err
	}
	result := switches.ManagementIPv4{Mode: switches.IPv4DHCP, NameServers: []string{}}
	if state.management != 0 {
		result.Interface = fmt.Sprintf("Vlan%d", state.management)
	}
	if ip.IsGlobalUnicast() {
		network := switches.IPv4Network{Address: netip.PrefixFrom(ip, prefix).String()}
		if native.gateway != "0.0.0.0" {
			network.Gateway = native.gateway
		}
		result.Effective = &network
	}
	if native.mode == 0 {
		if result.Effective == nil || prefix == 0 {
			return switches.ManagementIPv4{}, native, invalidData("static IPv4 address")
		}
		configured := *result.Effective
		result.Mode = switches.IPv4Static
		result.Configured = &configured
	}
	return result, native, nil
}

type dataRow []json.RawMessage

func (row dataRow) decode(columns ...any) bool {
	if len(row) != len(columns) {
		return false
	}
	for i, dest := range columns {
		if string(row[i]) == "null" || json.Unmarshal(row[i], dest) != nil {
			return false
		}
	}
	return true
}

func validVID(vid int) bool { return vid >= 1 && vid <= 4094 }

func validBitmap(bits string, ports int, alphabet string) bool {
	return len(bits) == ports && !strings.ContainsFunc(bits, func(bit rune) bool {
		return !strings.ContainsRune(alphabet, bit)
	})
}
