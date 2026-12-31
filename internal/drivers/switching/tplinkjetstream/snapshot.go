// Package tplinkjetstream decodes and replays local standalone switch demo
// responses. It has no live transport or authentication.
package tplinkjetstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// Responses contains already collected JSON envelopes. PortConfig refers to
// swtPortCfg.json; portConfig.json contains UI display settings instead.
type Responses struct {
	SystemSummary  []byte // systemSummaryConfig.json
	Ports          []byte // port.json
	PortConfig     []byte // swtPortCfg.json, unit1
	PortVLANs      []byte // vlanPortCfg.json, unit1
	VLANs          []byte // vlanCfg.json
	LAGs           []byte // swtLagTableCfg.json
	IPv4Interfaces []byte // interface.json
}

type Snapshot struct {
	Identity  switches.Identity
	Inventory switches.Inventory
	VLANIPv4  []VLANIPv4
}

// VLANIPv4 is an observed VLAN interface. The demo interface table does not
// designate a management interface or establish its gateway or DNS state.
type VLANIPv4 struct {
	VLAN    int
	Mode    string
	Address netip.Prefix // Invalid when no address is configured or observed.
}

func DecodeSnapshot(responses Responses) (Snapshot, error) {
	state, err := decodeState(responses)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{
		Identity:  state.profile.identity(state.boot),
		Inventory: state.inventory(),
		VLANIPv4:  state.ipv4,
	}, nil
}

func (s snapshotState) inventory() switches.Inventory {
	result := switches.Inventory{
		VLANs:      s.sortedVLANs(),
		Interfaces: make([]switches.Interface, 0, len(s.ports)),
		LAGs:       []switches.Aggregate{},
	}
	for i := 1; i <= s.profile.ports(); i++ {
		label := portLabel(i)
		result.Interfaces = append(result.Interfaces, s.ports[label].iface(label))
	}
	return result
}

func (s snapshotState) sortedVLANs() []switches.VLAN {
	result := make([]switches.VLAN, 0, len(s.vlans))
	for _, vlan := range s.vlans {
		vlan.Tagged = slices.Clone(vlan.Tagged)
		vlan.Untagged = slices.Clone(vlan.Untagged)
		result = append(result, vlan)
	}
	slices.SortFunc(result, func(a, b switches.VLAN) int { return a.ID - b.ID })
	return result
}

type vlanRow struct {
	ID       int     `json:"vlanid"`
	Key      int     `json:"key"`
	Name     *string `json:"name"`
	Untagged *string `json:"member1"`
	Tagged   *string `json:"member2"`
}

type physicalRow struct {
	Port  string `json:"port"`
	Type  *int   `json:"type"`
	Media *int   `json:"mediaType"`
	State *int   `json:"state"`
	Link  *int   `json:"linkStatus"`
}

type portConfigRow struct {
	Port        string  `json:"port"`
	Key         string  `json:"key"`
	Type        *int    `json:"type"`
	Enabled     *int    `json:"status"`
	Description *string `json:"description"`
	LAG         string  `json:"lag"`
	Speed       *int    `json:"speed"`
	Duplex      *int    `json:"duplex"`
	Flow        *int    `json:"flowControl"`
}

type portVLANRow struct {
	Port      string `json:"port"`
	Key       string `json:"key"`
	PVID      int    `json:"pvid"`
	Ingress   *int   `json:"ingress_check"`
	FrameType *int   `json:"frame_type"`
	LAG       string `json:"lag"`
}

type vlanIPv4Row struct {
	Type    *int    `json:"type"`
	VLAN    int     `json:"vlan"`
	Mode    *int    `json:"mode"`
	Address *string `json:"ip"`
	Mask    *string `json:"mask"`
	Key     string  `json:"key"`
}

type portState struct {
	pvid, frameType, ingress, speed, duplex, flow int
	description                                   string
	enabled, linkUp                               bool
}

func (p portState) iface(port string) switches.Interface {
	return switches.InterfaceFromPort(p.portVLAN(port), p.status(port))
}

func (p portState) status(port string) switches.PortStatus {
	admin := "Disabled"
	if p.enabled {
		admin = "Enabled"
	}
	return switches.PortStatus{Port: port, Admin: admin, Enabled: &p.enabled, LinkUp: &p.linkUp, Description: &p.description}
}

func (p portState) portVLAN(port string) switches.PortVLAN {
	return switches.PortVLAN{Port: port, PVID: p.pvid, Admission: [...]string{"all", "tagged-only"}[p.frameType]}
}

type snapshotState struct {
	profile profile
	boot    string
	ports   map[string]portState
	vlans   map[int]switches.VLAN
	ipv4    []VLANIPv4
}

func decodeState(r Responses) (snapshotState, error) {
	var summary struct {
		Hardware string `json:"hw_version"`
		Firmware string `json:"fw_version"`
		Boot     string `json:"bl_version"`
	}
	if err := decodeEnvelope("systemSummaryConfig", r.SystemSummary, &summary); err != nil {
		return snapshotState{}, err
	}
	p, err := qualify(summary.Hardware, summary.Firmware)
	if err != nil {
		return snapshotState{}, err
	}
	var lags []json.RawMessage
	if err := decodeEnvelope("swtLagTableCfg", r.LAGs, &lags); err != nil {
		return snapshotState{}, err
	}
	if len(lags) != 0 {
		return snapshotState{}, fmt.Errorf("%w: populated TP-Link LAG table is unqualified", switches.ErrUnsupported)
	}
	var vlanRows []vlanRow
	if err := decodeEnvelope("vlanCfg", r.VLANs, &vlanRows); err != nil {
		return snapshotState{}, err
	}
	vlans, err := p.decodeVLANs(vlanRows)
	if err != nil {
		return snapshotState{}, err
	}
	ports, err := p.decodePorts(r, vlans)
	if err != nil {
		return snapshotState{}, err
	}
	var ipv4Rows []vlanIPv4Row
	if err := decodeEnvelope("interface", r.IPv4Interfaces, &ipv4Rows); err != nil {
		return snapshotState{}, err
	}
	ipv4, err := decodeIPv4(ipv4Rows, vlans)
	if err != nil {
		return snapshotState{}, err
	}
	return snapshotState{profile: p, boot: summary.Boot, ports: ports, vlans: vlans, ipv4: ipv4}, nil
}

func decodeEnvelope(table string, data []byte, result any) error {
	var env struct {
		Success *bool           `json:"success"`
		Timeout *bool           `json:"timeout"`
		Auth    *bool           `json:"auth"`
		Code    *int            `json:"errorcode"`
		Data    json.RawMessage `json:"data"`
	}
	err := json.Unmarshal(data, &env)
	if err != nil {
		return fmt.Errorf("decode TP-Link %s envelope: %w", table, err)
	}
	// Some successful demo tables use -1, and some omit the code. Neither
	// substitutes for an explicit success and non-timeout response.
	if env.Success == nil || !*env.Success || env.Timeout == nil || *env.Timeout ||
		(env.Auth != nil && !*env.Auth) || (env.Code != nil && *env.Code != 0 && *env.Code != -1) {
		return fmt.Errorf("TP-Link %s response failed", table)
	}
	if len(env.Data) == 0 || bytes.Equal(env.Data, []byte("null")) {
		return fmt.Errorf("TP-Link %s response has no data", table)
	}
	if err := json.Unmarshal(env.Data, result); err != nil {
		return fmt.Errorf("decode TP-Link %s data: %w", table, err)
	}
	return nil
}

func (p profile) decodeVLANs(rows []vlanRow) (map[int]switches.VLAN, error) {
	result := make(map[int]switches.VLAN, len(rows))
	for _, row := range rows {
		if !validVID(row.ID) || row.Key != row.ID || result[row.ID].ID != 0 ||
			row.Name == nil || row.Tagged == nil || row.Untagged == nil {
			return nil, fmt.Errorf("invalid or duplicate TP-Link VLAN row for ID %d", row.ID)
		}
		tagged, err := p.members(*row.Tagged)
		if err != nil {
			return nil, fmt.Errorf("VLAN %d tagged ports: %w", row.ID, err)
		}
		untagged, err := p.members(*row.Untagged)
		if err != nil {
			return nil, fmt.Errorf("VLAN %d untagged ports: %w", row.ID, err)
		}
		for _, port := range untagged {
			if slices.Contains(tagged, port) {
				return nil, fmt.Errorf("VLAN %d repeats a port in both membership lists", row.ID)
			}
		}
		result[row.ID] = switches.VLAN{ID: row.ID, Name: *row.Name, Tagged: tagged, Untagged: untagged}
	}
	if result[1].ID != 1 {
		return nil, fmt.Errorf("TP-Link VLAN table is missing System VLAN 1")
	}
	return result, nil
}

func validVID(id int) bool {
	return id >= 1 && id <= 4094
}

func (p profile) members(text string) ([]string, error) {
	result := make([]string, 0)
	if text == "" {
		return result, nil
	}
	seen := make(map[int]bool)
	for _, entry := range strings.Split(text, ",") {
		start, end, isRange := strings.Cut(entry, "-")
		first, ok := p.portNumber(start)
		if !ok {
			return nil, fmt.Errorf("unknown TP-Link port reference %q", start)
		}
		last := first
		if isRange {
			number, ok := p.portNumber("1/0/" + end)
			if !ok || number < first {
				return nil, fmt.Errorf("invalid TP-Link port range %q", entry)
			}
			last = number
		}
		for number := first; number <= last; number++ {
			if seen[number] {
				return nil, fmt.Errorf("duplicate TP-Link port %s", portLabel(number))
			}
			seen[number] = true
		}
	}
	for number := 1; number <= p.ports(); number++ {
		if seen[number] {
			result = append(result, portLabel(number))
		}
	}
	return result, nil
}

func (p profile) decodePorts(r Responses, vlans map[int]switches.VLAN) (map[string]portState, error) {
	var physical []physicalRow
	var config []portConfigRow
	var portVLAN []portVLANRow
	if err := decodeEnvelope("port", r.Ports, &physical); err != nil {
		return nil, err
	}
	if err := decodeEnvelope("swtPortCfg", r.PortConfig, &config); err != nil {
		return nil, err
	}
	if err := decodeEnvelope("vlanPortCfg", r.PortVLANs, &portVLAN); err != nil {
		return nil, err
	}
	if len(physical) != p.ports() || len(config) != p.ports() || len(portVLAN) != p.ports() {
		return nil, fmt.Errorf("TP-Link port tables do not match the qualified port count")
	}
	hardware := make(map[string]physicalRow, len(physical))
	for _, row := range physical {
		number, ok := p.portNumber(row.Port)
		media, portType := 0, 0
		if number > p.copper {
			media, portType = 1, 2
		}
		if !ok || hardware[row.Port].Port != "" || row.Media == nil || *row.Media != media ||
			row.Type == nil || *row.Type != portType || !bit(row.Link) || !bit(row.State) {
			return nil, fmt.Errorf("invalid TP-Link physical port row for %q", row.Port)
		}
		hardware[row.Port] = row
	}
	settings := make(map[string]portConfigRow, len(config))
	for _, row := range config {
		number, ok := p.portNumber(row.Port)
		portType := 0
		if number > p.copper {
			portType = 1
		}
		if !ok || row.Key != row.Port || settings[row.Port].Port != "" || row.Type == nil || *row.Type != portType ||
			!bit(row.Enabled) || row.Description == nil || row.LAG != "--" ||
			row.Speed == nil || row.Duplex == nil || row.Flow == nil || *row.Enabled != *hardware[row.Port].State {
			return nil, fmt.Errorf("invalid or unqualified TP-Link port config row for %q", row.Port)
		}
		settings[row.Port] = row
	}
	result := make(map[string]portState, len(portVLAN))
	for _, row := range portVLAN {
		cfg, ok := settings[row.Port]
		_, duplicate := result[row.Port]
		if !ok || duplicate || row.Key != row.Port || row.LAG != "---" ||
			!bit(row.FrameType) || !bit(row.Ingress) || !validVID(row.PVID) || vlans[row.PVID].ID != row.PVID {
			return nil, fmt.Errorf("invalid or unqualified TP-Link port VLAN row for %q", row.Port)
		}
		result[row.Port] = portState{
			pvid: row.PVID, frameType: *row.FrameType, ingress: *row.Ingress, enabled: *cfg.Enabled == 1,
			description: *cfg.Description, linkUp: *hardware[row.Port].Link == 1,
			speed: *cfg.Speed, duplex: *cfg.Duplex, flow: *cfg.Flow,
		}
	}
	return result, nil
}

func bit(value *int) bool {
	return value != nil && (*value == 0 || *value == 1)
}

func decodeIPv4(rows []vlanIPv4Row, vlans map[int]switches.VLAN) ([]VLANIPv4, error) {
	result := make([]VLANIPv4, 0, len(rows))
	seen := make(map[int]bool)
	modes := [...]string{"none", "static", "dhcp"}
	for _, row := range rows {
		if row.Type == nil || *row.Type != 0 || !validVID(row.VLAN) || vlans[row.VLAN].ID != row.VLAN ||
			row.Key != "0:"+strconv.Itoa(row.VLAN) || seen[row.VLAN] || row.Mode == nil ||
			*row.Mode < 0 || *row.Mode >= len(modes) || row.Address == nil || row.Mask == nil {
			return nil, fmt.Errorf("invalid or unqualified TP-Link VLAN IPv4 row")
		}
		vlan := VLANIPv4{VLAN: row.VLAN, Mode: modes[*row.Mode]}
		if *row.Address != "" && *row.Address != "0.0.0.0" {
			address, err := netip.ParseAddr(*row.Address)
			mask := net.ParseIP(*row.Mask).To4()
			size, bits := net.IPMask(mask).Size()
			if err != nil || !address.Is4() || !address.IsGlobalUnicast() || bits != 32 {
				return nil, fmt.Errorf("invalid TP-Link VLAN IPv4 address or mask")
			}
			vlan.Address = netip.PrefixFrom(address, size)
		} else if vlan.Mode == "static" {
			return nil, fmt.Errorf("static TP-Link VLAN interface lacks IPv4 address")
		}
		seen[row.VLAN] = true
		result = append(result, vlan)
	}
	slices.SortFunc(result, func(a, b VLANIPv4) int { return a.VLAN - b.VLAN })
	return result, nil
}
