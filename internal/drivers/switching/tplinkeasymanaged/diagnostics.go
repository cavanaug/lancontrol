package tplinkeasymanaged

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	loopPage   = "cfg_LoopPreventionRpm.html"
	igmpPage   = "cfg_IgmpSnoopingRpm.html"
	groupsPage = "l2mcentry.xml"
	mirrorPage = "cfg_PortMirrorRpm.html"
	maxGroups  = 128
)

var loopStates = [...]string{"clear", "blocked", "loop-detected"}

func (d *device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	page, err := d.read(ctx, loopPage)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	enabled, err := loopEnabled(page)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	var states []int
	if err := parseData(page, "portState", &states); err != nil {
		return switches.LoopStatus{}, err
	}
	if !enumRow(states, d.profile.ports, 0, len(loopStates)-1) {
		return switches.LoopStatus{}, fmt.Errorf("invalid TP-Link loop detection port table")
	}
	mode := "disabled"
	if enabled {
		mode = "enabled"
	}
	status := switches.LoopStatus{Mode: mode, Ports: make([]switches.LoopPortStatus, len(states))}
	for i, value := range states {
		status.Ports[i] = switches.LoopPortStatus{Port: strconv.Itoa(i + 1), State: loopStates[value]}
	}
	return status, nil
}

func (d *device) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	page, err := d.read(ctx, loopPage)
	if err != nil {
		return switches.LoopDetectionConfig{}, err
	}
	enabled, err := loopEnabled(page)
	return switches.LoopDetectionConfig{Enabled: enabled}, err
}

func loopEnabled(page []byte) (bool, error) {
	var enabled []int
	if err := parseData(page, "lpEn", &enabled); err != nil {
		return false, err
	}
	if !enumRow(enabled, 1, 0, 1) {
		return false, fmt.Errorf("invalid TP-Link global loop detection state")
	}
	return enabled[0] == 1, nil
}

func (d *device) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	status, err := d.LoopProtection(ctx)
	if err != nil {
		return nil, err
	}
	ports := make([]switches.LoopDetectionPortStatus, len(status.Ports))
	for i, row := range status.Ports {
		ports[i] = switches.LoopDetectionPortStatus{Port: row.Port, Status: row.State}
	}
	return ports, nil
}

func (s *snapshot) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ports := make([]switches.LoopDetectionPortStatus, len(s.state.ports))
	for i, row := range s.state.ports {
		ports[i] = switches.LoopDetectionPortStatus{Port: strconv.Itoa(i + 1), Status: loopStates[row.loopState]}
	}
	return ports, nil
}

type igmpSettings struct {
	Enabled      *int `json:"state"`
	Suppression  *int `json:"suppressionState"`
	FastLeave    *int `json:"fastleaveState"`
	StaticRouter *int `json:"rstic"`
	VLANState    *int `json:"vlanState"`
	Count        *int `json:"count"`
}

func (d *device) readIGMPPage(ctx context.Context) ([]byte, igmpSettings, error) {
	page, err := d.read(ctx, igmpPage)
	if err != nil {
		return nil, igmpSettings{}, err
	}
	var settings igmpSettings
	if err := parseData(page, "igmp_ds", &settings); err != nil {
		return nil, igmpSettings{}, err
	}
	if settings.Enabled == nil || (*settings.Enabled != 0 && *settings.Enabled != 1) ||
		settings.Suppression == nil || (*settings.Suppression != 0 && *settings.Suppression != 1) {
		return nil, igmpSettings{}, fmt.Errorf("invalid TP-Link IGMP snooping configuration")
	}
	return page, settings, nil
}

func (d *device) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	d.igmpRead.Lock()
	defer d.igmpRead.Unlock()
	_, data, err := d.readIGMPPage(ctx)
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	return switches.MulticastSnoopingConfig{
		Global: switches.MulticastSnoopingGlobal{Enabled: *data.Enabled == 1, ReportSuppression: data.Suppression},
		VLANs:  []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true,
	}, nil
}

func (d *device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	// The native group cursor advances on each identical GET. Reopen its
	// enclosing page for each read and keep the requests together.
	d.igmpRead.Lock()
	defer d.igmpRead.Unlock()
	portState, err := d.profile.readPorts(ctx, d.read)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	_, data, err := d.readIGMPPage(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	if data.Count == nil || *data.Count < 0 || *data.Count > maxGroups {
		return switches.IGMPStatus{}, fmt.Errorf("invalid TP-Link IGMP group count")
	}
	lagMasks := make([]uint64, d.profile.lags+1)
	for i, port := range portState {
		lagMasks[port.lag] |= 1 << (i + 1)
	}
	groups := make([]switches.MulticastGroup, 0, *data.Count)
	seen := make(map[switches.MulticastGroup]bool)
	for offset := 0; offset < *data.Count; {
		payload, err := d.read(ctx, groupsPage)
		if err != nil {
			return switches.IGMPStatus{}, err
		}
		rows, next, err := parseIGMPPage(string(payload), offset, *data.Count)
		if err != nil {
			return switches.IGMPStatus{}, err
		}
		for _, row := range rows {
			fields := strings.Split(row, ",")
			if len(fields) != 3 {
				return switches.IGMPStatus{}, fmt.Errorf("invalid TP-Link IGMP group row")
			}
			raw, addressErr := strconv.ParseUint(fields[0], 0, 32)
			vlan, vlanErr := strconv.Atoi(fields[1])
			members, membersErr := strconv.ParseUint(fields[2], 0, 32)
			var octets [4]byte
			binary.BigEndian.PutUint32(octets[:], uint32(raw))
			address := netip.AddrFrom4(octets)
			if addressErr != nil || !address.IsMulticast() || vlanErr != nil || !validVLAN(vlan) ||
				membersErr != nil || members&1 != 0 || members>>(d.profile.ports+1) != 0 {
				return switches.IGMPStatus{}, fmt.Errorf("invalid TP-Link IGMP group address, VLAN, or membership")
			}
			// The stock renderer starts at bit 1, then emits each logical
			// trunk once if the row includes any of its physical members.
			ports := make([]string, 0, d.profile.ports)
			for i := 1; i <= d.profile.ports; i++ {
				if members&lagMasks[0]&(1<<i) != 0 {
					ports = append(ports, strconv.Itoa(i))
				}
			}
			for slot := 1; slot < len(lagMasks); slot++ {
				if members&lagMasks[slot] != 0 {
					ports = append(ports, "LAG"+strconv.Itoa(slot))
				}
			}
			for _, port := range ports {
				group := switches.MulticastGroup{Address: address.String(), VLAN: vlan, Port: port}
				if seen[group] {
					return switches.IGMPStatus{}, fmt.Errorf("duplicate TP-Link IGMP group membership")
				}
				seen[group] = true
				groups = append(groups, group)
			}
		}
		offset = next
	}
	return switches.IGMPStatus{Enabled: *data.Enabled == 1, Groups: groups}, nil
}

func parseIGMPPage(payload string, offset, limit int) ([]string, int, error) {
	fields := strings.Split(strings.TrimSpace(payload), ";")
	if len(fields) != 5 {
		return nil, 0, fmt.Errorf("invalid TP-Link IGMP group page")
	}
	first, firstErr := strconv.Atoi(fields[0])
	scanned, scanErr := strconv.Atoi(fields[1])
	count, countErr := strconv.Atoi(fields[3])
	var rows []string
	if fields[2] != "" {
		data, ok := strings.CutSuffix(fields[2], "&")
		if !ok {
			return nil, 0, fmt.Errorf("incomplete TP-Link IGMP group page")
		}
		rows = strings.Split(data, "&")
	}
	// The HTML count is the scan range, not the number of learned groups.
	// Blocks can contain no groups even when more slots remain to be scanned.
	if firstErr != nil || first != offset || scanErr != nil || scanned < 0 || scanned > maxGroups ||
		countErr != nil || count != len(rows) || count > scanned || count > limit-offset ||
		(fields[4] != "0" && fields[4] != "1") || (scanned == 0 && fields[4] != "1") {
		return nil, 0, fmt.Errorf("incomplete TP-Link IGMP group page")
	}
	if fields[4] == "1" {
		return rows, limit, nil
	}
	return rows, offset + scanned, nil
}

func (d *device) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	status, err := d.IGMPSnooping(ctx)
	return status.Groups, err
}

func (d *device) IGMPFastLeave(ctx context.Context) ([]switches.MulticastFastLeave, error) {
	if !d.profile.omadaV2 {
		return nil, switches.ErrUnsupported
	}
	d.igmpRead.Lock()
	defer d.igmpRead.Unlock()
	page, err := d.read(ctx, igmpPage)
	if err != nil {
		return nil, err
	}
	var data []int
	if err := parseData(page, "fast_leave", &data); err != nil {
		return nil, err
	}
	if !enumRow(data, d.profile.ports, 0, 1) {
		return nil, fmt.Errorf("invalid TP-Link per-port IGMP fast-leave table")
	}
	ports := make([]switches.MulticastFastLeave, len(data))
	for i, enabled := range data {
		ports[i] = switches.MulticastFastLeave{Port: strconv.Itoa(i + 1), Enabled: enabled == 1}
	}
	return ports, nil
}

func (d *device) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	ports, err := d.profile.readPorts(ctx, d.read)
	if err != nil {
		return nil, err
	}
	return d.readMirroring(ctx, ports)
}

func (d *device) readMirroring(ctx context.Context, ports []port) ([]switches.MirrorSession, error) {
	page, err := d.read(ctx, mirrorPage)
	if err != nil {
		return nil, err
	}
	var count, layout int
	var data struct {
		Enabled     []int `json:"mirrEn"`
		Destination []int `json:"mirrPort"`
		RX          []int `json:"ingress"`
		TX          []int `json:"egress"`
	}
	for _, field := range []struct {
		name string
		dest any
	}{{"max_mirror_num", &count}, {"max_port_num", &layout}, {"mirr_info", &data}} {
		if err := parseData(page, field.name, field.dest); err != nil {
			return nil, err
		}
	}
	if count < 1 || count > 16 || layout != d.profile.ports {
		return nil, fmt.Errorf("invalid TP-Link mirror session layout")
	}
	maxMask := (1 << count) - 1
	if !enumRow(data.Enabled, count, 0, 1) || !enumRow(data.Destination, count, 0, layout) ||
		!enumRow(data.RX, layout, 0, maxMask) || !enumRow(data.TX, layout, 0, maxMask) {
		return nil, fmt.Errorf("invalid TP-Link mirror session table")
	}
	// The native UI substitutes the lowest member of a trunk in these tables.
	// A representative port does not describe a logical mirror session.
	for i, physical := range ports {
		if physical.lag != 0 && (data.RX[i] != 0 || data.TX[i] != 0 || slices.Contains(data.Destination, i+1)) {
			return nil, fmt.Errorf("%w: TP-Link mirror session references a LAG", switches.ErrUnsupported)
		}
	}
	sessions := make([]switches.MirrorSession, count)
	for i := range sessions {
		row := &sessions[i]
		row.ID, row.Enabled = i+1, data.Enabled[i] == 1
		row.RXSourcePorts, row.TXSourcePorts = []string{}, []string{}
		destination := data.Destination[i]
		if destination != 0 {
			row.DestinationPort = strconv.Itoa(destination)
		} else if row.Enabled {
			return nil, fmt.Errorf("enabled TP-Link mirror session has no destination")
		}
		for port := range layout {
			mask := 1 << i
			if data.RX[port]&mask != 0 {
				row.RXSourcePorts = append(row.RXSourcePorts, strconv.Itoa(port+1))
			}
			if data.TX[port]&mask != 0 {
				row.TXSourcePorts = append(row.TXSourcePorts, strconv.Itoa(port+1))
			}
		}
	}
	return sessions, nil
}
