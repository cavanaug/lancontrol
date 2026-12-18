package netgear

import (
	"context"
	"errors"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

var cliPortStatusRow = regexp.MustCompile(`^g([1-9][0-9]*)\s+(?:(.*?)\s+)?(disable|connected|notconnect)\s+[0-9]+\s+(a-full|a-half|full|half|auto)\s+(a-(?:10|100|1000)M|(?:10|100|1000)M|auto)\s+Copper$`)

func (d *cliDevice) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	command := "show interfaces g1-" + strconv.Itoa(d.model.ports) + " status"
	text, err := d.show(ctx, command, " ")
	if err != nil {
		return nil, err
	}
	out := make([]switches.PortStatus, d.model.ports)
	header := false
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if slices.Equal(strings.Fields(line), []string{"Port", "Name", "Status", "Vlan", "Duplex", "Speed", "Type"}) && !header {
			header = true
			continue
		}
		if line == "" || line == d.prompt || (!header && line == command) {
			continue
		}
		row := cliPortStatusRow.FindStringSubmatch(line)
		if !header || row == nil {
			return nil, errors.New("unrecognized NETGEAR CLI port status row")
		}
		number, err := strconv.Atoi(row[1])
		if err != nil || number < 1 || number > len(out) || out[number-1].Port != "" {
			return nil, errors.New("invalid or duplicate NETGEAR CLI physical interface")
		}
		status := switches.PortStatus{Port: d.portLabel(number - 1), Description: new(row[2])}
		switch row[3] {
		case "disable":
			status.Admin, status.Enabled = "Disabled", new(false)
			// The CLI reports admin disablement in place of link state.
		case "notconnect":
			// This result also covers ports disabled by a running policy.
			status.LinkUp, status.Negotiated = new(false), "Link Down"
		case "connected":
			status.Admin, status.Enabled, status.LinkUp = "Enabled", new(true), new(true)
			duplex := strings.TrimPrefix(row[4], "a-")
			speed := strings.TrimSuffix(strings.TrimPrefix(row[5], "a-"), "M")
			status.Negotiated = "Link Up (speed not reported)"
			if speed != "auto" && duplex == "full" {
				status.Negotiated = speed + " Mbps Full Duplex"
			} else if speed != "auto" && duplex == "half" {
				status.Negotiated = speed + " Mbps Half Duplex"
			}
		}
		out[number-1] = status
	}
	for _, port := range out {
		if port.Port == "" {
			return nil, errors.New("NETGEAR CLI physical port status table is incomplete")
		}
	}
	return out, nil
}

func (d *cliDevice) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	text, err := d.show(ctx, "show lag", " ")
	if err != nil {
		return nil, err
	}
	header := false
	slots := make([]switches.LAG, d.model.lags)
	configured := make(map[string]bool, d.model.ports)
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.Contains(line, "|") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) != 3 {
			return nil, errors.New("unrecognized NETGEAR CLI LAG table")
		}
		for i := range cols {
			cols[i] = strings.TrimSpace(cols[i])
		}
		if slices.Equal(cols, []string{"Group ID", "Type", "Ports"}) && !header {
			header = true
			continue
		}
		slot, err := strconv.Atoi(cols[0])
		if !header || err != nil || slot < 1 || slot > len(slots) || slots[slot-1].ID != "" {
			return nil, errors.New("invalid or duplicate NETGEAR CLI LAG slot")
		}
		group := switches.LAG{ID: d.portLabel(d.model.ports + slot - 1), ActiveMembers: []string{}}
		switch cols[1] {
		case "LACP", "Static":
			group.Mode = strings.ToLower(cols[1])
		case "------":
		default:
			return nil, errors.New("invalid NETGEAR CLI LAG mode")
		}
		active, inactive := "", ""
		if value, ok := strings.CutPrefix(cols[2], "Active: "); ok {
			active, inactive, _ = strings.Cut(value, " Inactive: ")
		} else if cols[2] != "" {
			var ok bool
			inactive, ok = strings.CutPrefix(cols[2], "Inactive: ")
			if !ok {
				return nil, errors.New("invalid NETGEAR CLI LAG membership display")
			}
		}
		for i, membership := range []string{active, inactive} {
			if membership == "" {
				continue
			}
			members, err := d.cliMembers(membership)
			if err != nil {
				return nil, err
			}
			for _, member := range members {
				if !strings.HasPrefix(member, "g") || configured[member] {
					return nil, errors.New("invalid or overlapping NETGEAR CLI LAG members")
				}
				configured[member] = true
				group.Members = append(group.Members, member)
				if i == 0 {
					group.ActiveMembers = append(group.ActiveMembers, member)
				}
			}
		}
		slots[slot-1] = group
	}
	out := make([]switches.LAG, 0, len(slots))
	for _, group := range slots {
		if group.ID == "" {
			return nil, errors.New("NETGEAR CLI LAG table is incomplete")
		}
		if len(group.Members) != 0 {
			slices.Sort(group.Members) // The qualified CLI has only g1–g8.
			out = append(out, group)
		}
	}
	return out, nil
}

func (d *cliDevice) LLDPLocal(ctx context.Context) (switches.LLDPLocal, error) {
	text, err := d.show(ctx, "show lldp local-device", " ")
	if err != nil {
		return switches.LLDPLocal{}, err
	}
	address, err := net.ParseMAC(cliField(text, "Chassis ID"))
	support := cliField(text, "System Capabilities Support")
	enabled := cliField(text, "System Capabilities Enable")
	if err != nil || len(address) != 6 || cliField(text, "Chassis Type") != "Mac Address" || support == "" || enabled == "" {
		return switches.LLDPLocal{}, errors.New("invalid NETGEAR CLI LLDP local identity")
	}
	return switches.LLDPLocal{
		ChassisID: address.String(), SystemName: cliField(text, "System Name"),
		SystemDescription:     cliField(text, "System Description"),
		SupportedCapabilities: []string{support}, EnabledCapabilities: []string{enabled},
	}, nil
}

func (d *cliDevice) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	text, err := d.show(ctx, "show lldp neighbor", " ")
	if err != nil {
		return nil, err
	}
	header := false
	var port string
	out := []switches.Neighbor{}
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.Contains(line, "|") {
			continue
		}
		if !header {
			cols := strings.Split(line, "|")
			for i := range cols {
				cols[i] = strings.TrimSpace(cols[i])
			}
			if !slices.Equal(cols, []string{"Port", "Device ID", "Port ID", "SysName", "Capabilities", "TTL"}) {
				return nil, errors.New("unrecognized NETGEAR CLI LLDP neighbor table")
			}
			header = true
			continue
		}
		row, err := parseCLILLDPNeighborRow(line)
		if err != nil {
			return nil, err
		}
		// The native table prints the local interface on the first
		// neighbor's row and leaves it blank for the rest of that port.
		if row.LocalPort != "" {
			members, err := d.cliMembers(row.LocalPort)
			if err != nil || len(members) != 1 || members[0] != row.LocalPort || !strings.HasPrefix(row.LocalPort, "g") {
				return nil, errors.New("invalid NETGEAR CLI LLDP local interface")
			}
			port = row.LocalPort
		}
		if port == "" {
			return nil, errors.New("incomplete NETGEAR CLI LLDP neighbor row")
		}
		row.LocalPort = port
		out = append(out, row)
	}
	if !header {
		return nil, errors.New("missing NETGEAR CLI LLDP neighbor table")
	}
	return out, nil
}

func parseCLILLDPNeighborRow(line string) (switches.Neighbor, error) {
	const separator = " |"
	const chassisWidth, portWidth, nameWidth = 18, 17, 18

	local, peer, ok := strings.Cut(line, separator)
	ttl := strings.LastIndex(peer, separator)
	if !ok || ttl < 0 {
		return switches.Neighbor{}, errors.New("incomplete NETGEAR CLI LLDP neighbor row")
	}
	if _, err := strconv.ParseUint(strings.TrimSpace(peer[ttl+len(separator):]), 10, 16); err != nil {
		return switches.Neighbor{}, errors.New("invalid NETGEAR CLI LLDP neighbor TTL")
	}
	capabilities := strings.LastIndex(peer[:ttl], separator)
	if capabilities < 0 {
		return switches.Neighbor{}, errors.New("incomplete NETGEAR CLI LLDP neighbor row")
	}
	peer = peer[:capabilities]

	// Stock cmd_lldp_remote_show prints the peer fields with %18s, %17s,
	// and %18s. These are minimum widths: a peer field can contain an
	// unescaped pipe and can overflow its display width. The local port and
	// the firmware-generated capabilities/TTL bound the three peer fields.
	// Reject a row when multiple splits meet the stock widths.
	var row switches.Neighbor
	for chassisEnd := chassisWidth; chassisEnd+2*len(separator)+portWidth+nameWidth <= len(peer); chassisEnd++ {
		if !strings.HasPrefix(peer[chassisEnd:], separator) || strings.TrimSpace(peer[:chassisEnd]) == "" {
			continue
		}
		rest := peer[chassisEnd+len(separator):]
		for portEnd := portWidth; portEnd+len(separator)+nameWidth <= len(rest); portEnd++ {
			if !strings.HasPrefix(rest[portEnd:], separator) || strings.TrimSpace(rest[:portEnd]) == "" {
				continue
			}
			if row.ChassisID != "" {
				return switches.Neighbor{}, errors.New("ambiguous NETGEAR CLI LLDP neighbor columns")
			}
			row = switches.Neighbor{
				LocalPort: strings.TrimSpace(local), ChassisID: strings.TrimSpace(peer[:chassisEnd]),
				RemotePort: strings.TrimSpace(rest[:portEnd]), SystemName: strings.TrimSpace(rest[portEnd+len(separator):]),
			}
		}
	}
	if row.ChassisID == "" {
		return switches.Neighbor{}, errors.New("incomplete NETGEAR CLI LLDP neighbor row")
	}
	return row, nil
}
