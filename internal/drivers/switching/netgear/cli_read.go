package netgear

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

var (
	cliSTPMode   = regexp.MustCompile(`^Spanning tree (enabled|disabled)(?: mode (STP|RSTP|MSTP)| \(BPDU (?:flooding|filtering)\))?$`)
	cliSTPBridge = regexp.MustCompile(`^Bridge ID\s+Priority\s+(\d+)$`)
	cliSTPTimers = regexp.MustCompile(`^Hello Time\s+(\d+) sec\s+Max Age\s+(\d+) sec\s+Forward Delay\s+(\d+) sec$`)
)

func (d *cliDevice) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	text, err := d.show(ctx, "show spanning-tree", " ")
	if err != nil {
		return switches.STPStatus{}, err
	}
	out := switches.STPStatus{Ports: []switches.STPPort{}}
	foundMode, inTable := false, false
	seen := make(map[string]bool)
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		if matches := cliSTPMode.FindStringSubmatch(line); matches != nil {
			foundMode, out.Enabled, out.Version = true, matches[1] == "enabled", matches[2]
		}
		if matches := cliSTPBridge.FindStringSubmatch(line); matches != nil {
			out.Priority = matches[1]
		}
		if matches := cliSTPTimers.FindStringSubmatch(line); out.Priority != "" && matches != nil {
			out.Hello, out.MaxAge, out.Forward = matches[1], matches[2], matches[3]
		}
		fields := strings.Fields(line)
		if slices.Equal(fields, []string{"Name", "State", "Prio.Nbr", "Cost", "Sts", "Role", "EdgePort", "Type"}) {
			inTable = true
			continue
		}
		if !inTable || len(fields) == 0 || line == d.prompt || strings.Trim(line, "- ") == "" {
			continue
		}
		if len(fields) < 8 {
			return switches.STPStatus{}, errors.New("unrecognized NETGEAR Telnet spanning tree row")
		}
		port := fields[0]
		if id, ok := strings.CutPrefix(port, "lag"); ok {
			port = "l" + id
		}
		valid := false
		for i := range d.model.ports + d.model.lags {
			if port == d.portLabel(i) {
				valid = true
				break
			}
		}
		priority, _, hasPriority := strings.Cut(fields[2], ".")
		if !valid || !hasPriority || seen[port] {
			return switches.STPStatus{}, errors.New("NETGEAR Telnet returned an invalid spanning tree interface")
		}
		seen[port] = true
		state, role := fields[4], fields[5]
		if state == "Frw" {
			state = "Forwarding"
		}
		if role == "Desg" {
			role = "Designated"
		}
		out.Ports = append(out.Ports, switches.STPPort{
			Port: port, State: state, Role: role, PathCost: fields[3], Priority: priority, Edge: fields[6], P2P: strings.Join(fields[7:], " "),
		})
	}
	if !foundMode || out.Enabled && !inTable {
		return switches.STPStatus{}, errors.New("NETGEAR Telnet spanning tree output is incomplete")
	}
	return out, nil
}

func (d *cliDevice) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	text, err := d.show(ctx, "show vlan 1-4094", " ")
	if err != nil {
		return nil, err
	}
	hasHeader := false
	seen := make(map[int]bool)
	var vlans []switches.VLAN
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.Contains(line, "|") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) != 5 {
			return nil, errors.New("unrecognized NETGEAR CLI VLAN table")
		}
		for i := range cols {
			cols[i] = strings.TrimSpace(cols[i])
		}
		if cols[0] == "VID" {
			hasHeader = slices.Equal(cols, []string{"VID", "VLAN Name", "Untagged Ports", "Tagged Ports", "Type"})
			continue
		}
		vid, err := strconv.Atoi(cols[0])
		if !hasHeader || err != nil || !validVID(vid) || seen[vid] {
			return nil, errors.New("invalid NETGEAR CLI VLAN row")
		}
		vlan := switches.VLAN{ID: vid, Name: cols[1]}
		vlan.Untagged, err = d.cliMembers(cols[2])
		if err != nil {
			return nil, err
		}
		vlan.Tagged, err = d.cliMembers(cols[3])
		if err != nil {
			return nil, err
		}
		for _, port := range vlan.Tagged {
			if slices.Contains(vlan.Untagged, port) {
				return nil, errors.New("NETGEAR CLI VLAN lists the same port as tagged and untagged")
			}
		}
		seen[vid] = true
		vlans = append(vlans, vlan)
	}
	if !seen[1] {
		return nil, errors.New("NETGEAR CLI VLAN table is missing the default VLAN")
	}
	slices.SortFunc(vlans, func(a, b switches.VLAN) int { return a.ID - b.ID })
	return vlans, nil
}

func (d *cliDevice) cliMembers(text string) ([]string, error) {
	if text == "---" {
		return nil, nil
	}
	var ports []string
	for field := range strings.SplitSeq(text, ",") {
		first, last, span := strings.Cut(strings.TrimSpace(field), "-")
		first = strings.TrimSpace(first)
		var prefix, nativePrefix string
		var limit int
		switch {
		case strings.HasPrefix(first, "g"):
			prefix, nativePrefix, limit = "g", "g", d.model.ports
		case strings.HasPrefix(first, "lag"):
			prefix, nativePrefix, limit = "l", "lag", d.model.lags
		default:
			return nil, errors.New("invalid NETGEAR CLI VLAN member")
		}
		start, startErr := strconv.Atoi(strings.TrimPrefix(first, nativePrefix))
		end, endErr := start, startErr
		if span {
			end, endErr = strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(last), nativePrefix))
		}
		if startErr != nil || endErr != nil || start < 1 || end < start || end > limit {
			return nil, errors.New("invalid NETGEAR CLI VLAN member range")
		}
		for n := start; n <= end; n++ {
			label := prefix + strconv.Itoa(n)
			if slices.Contains(ports, label) {
				return nil, errors.New("duplicate NETGEAR CLI VLAN member")
			}
			ports = append(ports, label)
		}
	}
	return ports, nil
}

func (d *cliDevice) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	ports := make([]switches.PortVLAN, 0, d.model.ports+d.model.lags)
	for i := range cap(ports) {
		label := d.portLabel(i)
		text, err := d.show(ctx, "show interfaces switchport "+label, "")
		if err != nil {
			return nil, err
		}
		port := cliField(text, "Port")
		if number, ok := strings.CutPrefix(port, "lag"); ok {
			port = "l" + number
		}
		pvid, err := strconv.Atoi(cliField(text, "Ingress UnTagged VLAN ( NATIVE )"))
		if port != label || err != nil || !validVID(pvid) {
			return nil, fmt.Errorf("invalid NETGEAR CLI switchport data for %s", label)
		}
		var admission string
		switch strings.ToLower(cliField(text, "Acceptable Frame Type")) {
		case "all", "admit all":
			admission = "All"
		case "vlan only", "tagged only", "admit tagged only":
			admission = "VLAN Only"
		case "untagged only", "admit untagged only":
			admission = "Untagged Only"
		default:
			return nil, fmt.Errorf("unrecognized NETGEAR CLI frame admission for %s", label)
		}
		ports = append(ports, switches.PortVLAN{Port: label, PVID: pvid, Admission: admission})
	}
	return ports, nil
}

func (d *cliDevice) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	text, err := d.show(ctx, "show mac address-table", " ")
	if err != nil {
		return nil, err
	}
	hasHeader := false
	var entries []switches.MACEntry
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.Contains(line, "|") {
			continue
		}
		cols := strings.Split(line, "|")
		if len(cols) != 4 {
			return nil, errors.New("unrecognized NETGEAR CLI MAC table")
		}
		for i := range cols {
			cols[i] = strings.TrimSpace(cols[i])
		}
		if cols[0] == "VID" {
			hasHeader = slices.Equal(cols, []string{"VID", "MAC Address", "Type", "Ports"})
			continue
		}
		vid, vidErr := strconv.Atoi(cols[0])
		address, macErr := net.ParseMAC(cols[1])
		if !hasHeader || vidErr != nil || !validVID(vid) || macErr != nil || len(address) != 6 {
			return nil, errors.New("invalid NETGEAR CLI MAC row")
		}
		entry := switches.MACEntry{Address: address.String(), VLAN: vid, Type: cols[2]}
		switch entry.Type {
		case "Dynamic":
			entry.Type = "Learned"
		case "Management", "Static":
		default:
			return nil, errors.New("unrecognized NETGEAR CLI MAC entry type")
		}
		if cols[3] == "CPU" {
			entry.Port = "CPU"
		} else {
			ports, err := d.cliMembers(cols[3])
			if err != nil {
				return nil, err
			}
			entry.Port = strings.Join(ports, ",")
		}
		entries = append(entries, entry)
	}
	if !hasHeader {
		return nil, errors.New("missing NETGEAR CLI MAC table")
	}
	return entries, nil
}
