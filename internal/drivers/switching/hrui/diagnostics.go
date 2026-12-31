package hrui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func tableRows(page *goquery.Document, columns ...string) (*goquery.Selection, error) {
	tables := tablesWithColumns(page, columns...)
	if tables.Length() != 1 {
		return nil, errors.New("unrecognized or ambiguous table: " + strings.Join(columns, ", "))
	}
	return tables.Find("tr"), nil
}

func tablesWithColumns(page *goquery.Document, columns ...string) *goquery.Selection {
	return page.Find("table").FilterFunction(func(_ int, table *goquery.Selection) bool {
		headers := table.Find("tr").First().ChildrenFiltered("th")
		for i, label := range columns {
			if !strings.EqualFold(cellText(headers, i), label) {
				return false
			}
		}
		return true
	})
}

func (d *Device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	page, err := d.readPage(ctx, "/port.cgi")
	if err != nil {
		return nil, err
	}
	tables := page.Find("table").FilterFunction(func(_ int, table *goquery.Selection) bool {
		headers := table.Find("tr").First().ChildrenFiltered("th")
		return cellText(headers, 0) == "Port" && cellText(headers, 1) == "State" &&
			cellText(headers, 2) == "Speed/Duplex" && headers.Eq(2).AttrOr("colspan", "") == "2"
	})
	if tables.Length() != 1 {
		return nil, errors.New("unrecognized port link status table")
	}
	rows := tables.Find("tr")
	headers := rows.Eq(1).ChildrenFiltered("th")
	if cellText(headers, 0) != "Config" || cellText(headers, 1) != "Actual" {
		return nil, errors.New("unrecognized port link status columns")
	}
	var ports []switches.PortStatus
	seen := map[string]bool{}
	for _, row := range rows.Slice(2, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		port, ok := d.portLabel(cellText(cells, 0))
		actual := cellText(cells, 3)
		if cells.Length() != 6 || !ok || actual == "" || seen[port] {
			return nil, errors.New("invalid or duplicate port link status row")
		}
		seen[port] = true
		status := switches.PortStatus{
			Port: port, Admin: cellText(cells, 1), Speed: cellText(cells, 2),
			Negotiated: actual, FlowControl: cellText(cells, 4), ActiveFlow: cellText(cells, 5),
		}
		if status.Admin == "Enable" || status.Admin == "Disable" {
			enabled := status.Admin == "Enable"
			status.Enabled = &enabled
		}
		if actual == "Link Down" || strings.HasSuffix(actual, "Full") || strings.HasSuffix(actual, "Half") {
			linkUp := actual != "Link Down"
			status.LinkUp = &linkUp
		}
		ports = append(ports, status)
	}
	for port := 1; port <= d.profile.ports; port++ {
		if !seen[strconv.Itoa(port)] {
			return nil, errors.New("incomplete physical port link status table")
		}
	}
	return ports, nil
}

func (d *Device) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	page, err := d.readPage(ctx, "/port.cgi?page=stats")
	if err != nil {
		return nil, err
	}
	rows, err := tableRows(page, "Port", "State", "Link Status", "TxGoodPkt", "TxBadPkt", "RxGoodPkt", "RxBadPkt")
	if err != nil {
		return nil, err
	}
	var counters []switches.PortCounters
	seen := map[string]bool{}
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		port, ok := d.portLabel(cellText(cells, 0))
		if cells.Length() != 7 || !ok || seen[port] {
			return nil, errors.New("invalid or duplicate port statistics row")
		}
		row := switches.PortCounters{Port: port, Link: cellText(cells, 2)}
		for i, value := range []*uint64{&row.TXGood, &row.TXBad, &row.RXGood, &row.RXBad} {
			number, err := strconv.ParseUint(cellText(cells, i+3), 10, 64)
			if err != nil {
				return nil, errors.New("invalid packet counter")
			}
			*value = number
		}
		seen[port] = true
		counters = append(counters, row)
	}
	for port := 1; port <= d.profile.ports; port++ {
		if !seen[strconv.Itoa(port)] {
			return nil, errors.New("incomplete physical port statistics table")
		}
	}
	return counters, nil
}

func (d *Device) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	page, err := d.readPage(ctx, "/mac.cgi?page=fwd_tbl")
	if err != nil {
		return nil, err
	}
	rows, err := tableRows(page, "No.", "MAC Address", "VLAN ID", "Type", "Port")
	if err != nil {
		return nil, err
	}
	var entries []switches.MACEntry
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		mac, macErr := net.ParseMAC(cellText(cells, 1))
		vid, vidErr := strconv.Atoi(cellText(cells, 2))
		if cells.Length() != 5 || macErr != nil || len(mac) != 6 || vidErr != nil || !validVID(vid) {
			return nil, errors.New("invalid MAC forwarding table row")
		}
		port := cellText(cells, 4)
		if label, ok := d.portLabel(port); ok {
			port = label
		}
		entries = append(entries, switches.MACEntry{
			Address: mac.String(), VLAN: vid, Type: cellText(cells, 3), Port: port,
		})
	}
	return entries, nil
}

func (d *Device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	page, err := d.readPage(ctx, "/trunk.cgi")
	if err != nil {
		return nil, err
	}
	columns := []string{"Group ID", "Type", "Member port", "Aggregated Port"}
	memberColumn := 2
	if d.profile.staticTrunks {
		columns = []string{"Group ID", "Port", "Select"}
		memberColumn = 1
	}
	rows, err := tableRows(page, columns...)
	if err != nil {
		return nil, err
	}
	var groups []switches.LAG
	seen := map[string]bool{}
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		id, ok := d.portLabel(cellText(cells, 0))
		members, memberErr := d.portList(cellText(cells, memberColumn))
		if cells.Length() < len(columns) || !ok || !strings.HasPrefix(id, "Trunk") || memberErr != nil ||
			len(members) == 0 || seen[id] {
			return nil, errors.New("invalid or duplicate link aggregation row")
		}
		group := switches.LAG{ID: id, Mode: "Static", Members: members}
		if !d.profile.staticTrunks {
			group.Mode = cellText(cells, 1)
			active, err := d.portList(cellText(cells, 3))
			if err != nil {
				return nil, fmt.Errorf("invalid aggregated ports: %w", err)
			}
			for _, port := range active {
				if !slices.Contains(members, port) {
					return nil, errors.New("aggregated port is not a configured group member")
				}
			}
			if active == nil {
				active = []string{}
			}
			group.ActiveMembers = active
		}
		seen[id] = true
		groups = append(groups, group)
	}
	return groups, nil
}

func selectedOption(form *goquery.Selection, name string) string {
	option := form.Find("select[name='" + name + "'] option[selected]")
	if option.Length() != 1 {
		return ""
	}
	return strings.TrimSpace(option.Text())
}

func controlValue(form *goquery.Selection, name string) string {
	return strings.TrimSpace(form.Find("input[name='"+name+"']").AttrOr("value", ""))
}

func (d *Device) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	var status switches.STPStatus
	page, err := d.readPage(ctx, "/loop.cgi?page=stp_global")
	if err != nil {
		return status, err
	}
	form := page.Find("form[name='stp']")
	if form.Length() != 1 {
		return status, errors.New("unrecognized global spanning-tree form")
	}
	fields := make(map[string]string)
	for _, row := range form.Find("tr").EachIter() {
		label := cellText(row.ChildrenFiltered("th"), 0)
		switch label {
		case "Spanning Tree Status", "Root Priority", "Root MAC Address", "Root Path Cost", "Root Port":
			if _, exists := fields[label]; exists {
				return status, errors.New("duplicate global spanning-tree field")
			}
			fields[label] = cellText(row.ChildrenFiltered("td"), 0)
		}
	}
	enabled := fields["Spanning Tree Status"]
	status.Enabled = enabled == "Enable"
	status.Version, status.Priority = selectedOption(form, "version"), selectedOption(form, "priority")
	status.MaxAge, status.Hello, status.Forward = controlValue(form, "maxage"), controlValue(form, "hello"), controlValue(form, "delay")
	if (enabled != "Enable" && enabled != "Disable") || status.Version == "" || status.Priority == "" ||
		status.MaxAge == "" || status.Hello == "" || status.Forward == "" {
		return switches.STPStatus{}, errors.New("incomplete global spanning-tree information")
	}
	if status.Enabled && len(fields) > 1 {
		priority, priorityErr := strconv.ParseUint(fields["Root Priority"], 10, 16)
		mac, macErr := net.ParseMAC(fields["Root MAC Address"])
		cost, costErr := strconv.ParseUint(fields["Root Path Cost"], 10, 32)
		if priorityErr != nil || macErr != nil || len(mac) != 6 || costErr != nil {
			return switches.STPStatus{}, errors.New("invalid spanning-tree root information")
		}
		if label := fields["Root Port"]; label != "-" {
			port, ok := d.portLabel(label)
			if !ok {
				return switches.STPStatus{}, errors.New("invalid spanning-tree root port")
			}
			status.RootPort = port
		}
		status.RootBridgeID = fmt.Sprintf("%04x.%x", priority, []byte(mac))
		rootCost := uint32(cost)
		status.RootPathCost = &rootCost
	}
	page, err = d.readPage(ctx, "/loop.cgi?page=stp_port")
	if err != nil {
		return switches.STPStatus{}, err
	}
	rows, err := tableRows(page, "Port", "State", "Role", "Path Cost", "Priority", "P2P", "Edge")
	if err != nil {
		return switches.STPStatus{}, err
	}
	if rows.Length() < 2 || cellText(rows.Eq(1).ChildrenFiltered("th"), 1) != "Actual" {
		return switches.STPStatus{}, errors.New("unrecognized per-port spanning-tree columns")
	}
	for _, row := range rows.Slice(2, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		port, ok := d.portLabel(cellText(cells, 0))
		if cells.Length() != 10 || !ok {
			return switches.STPStatus{}, errors.New("invalid per-port spanning-tree row")
		}
		status.Ports = append(status.Ports, switches.STPPort{
			Port: port, State: cellText(cells, 1), Role: cellText(cells, 2), PathCost: cellText(cells, 4),
			Priority: cellText(cells, 5), P2P: cellText(cells, 7), Edge: cellText(cells, 9),
		}.WithTopologyKinds(status.Version))
	}
	return status, nil
}

func (d *Device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	page, err := d.readPage(ctx, "/igmp.cgi?page=dump")
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	enabled, err := igmpEnabled(page)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	groups, err := d.igmpGroups(page)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	return switches.IGMPStatus{Enabled: enabled, Groups: groups}, nil
}

func (d *Device) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	page, err := d.readPage(ctx, "/igmp.cgi?page=dump")
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	enabled, err := igmpEnabled(page)
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	return switches.MulticastSnoopingConfig{
		Global: switches.MulticastSnoopingGlobal{Enabled: enabled}, VLANs: []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true,
	}, nil
}

func igmpEnabled(page *goquery.Document) (bool, error) {
	input := page.Find("form[name='igmp'] input[name='enable_igmp']")
	if input.Length() != 1 {
		return false, errors.New("unrecognized IGMP snooping status")
	}
	_, enabled := input.Attr("checked")
	return enabled, nil
}

func (d *Device) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	page, err := d.readPage(ctx, "/igmp.cgi?page=dump")
	if err != nil {
		return nil, err
	}
	return d.igmpGroups(page)
}

func (d *Device) igmpGroups(page *goquery.Document) ([]switches.MulticastGroup, error) {
	rows, err := tableRows(page, "IP Address", "Port", "VLAN ID")
	if err != nil {
		return nil, err
	}
	groups := make([]switches.MulticastGroup, 0)
	seen := make(map[switches.MulticastGroup]bool)
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		address, addrErr := netip.ParseAddr(cellText(cells, 0))
		vid, vidErr := strconv.Atoi(cellText(cells, 2))
		ports, portErr := d.portList(cellText(cells, 1))
		if cells.Length() != 3 || addrErr != nil || !address.Is4() || !address.IsMulticast() ||
			vidErr != nil || !validVID(vid) || portErr != nil || len(ports) == 0 {
			return nil, errors.New("invalid IGMP multicast group row")
		}
		for _, port := range ports {
			member := switches.MulticastGroup{Address: address.String(), Port: port, VLAN: vid}
			if !seen[member] {
				groups = append(groups, member)
				seen[member] = true
			}
		}
	}
	return groups, nil
}

func (d *Device) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	view, err := d.readLoopView(ctx)
	if err != nil {
		return switches.LoopDetectionConfig{}, err
	}
	return loopDetectionConfig(view.status)
}

func loopDetectionConfig(status switches.LoopStatus) (switches.LoopDetectionConfig, error) {
	switch strings.ToLower(status.Mode) {
	case "loop detection":
		return switches.LoopDetectionConfig{Enabled: true, Mode: switches.LoopDetectionDetect}, nil
	case "loop prevention":
		return switches.LoopDetectionConfig{Enabled: true, Mode: switches.LoopDetectionPrevent}, nil
	case "off", "spanning tree":
		return switches.LoopDetectionConfig{Mode: switches.LoopDetectionDisabled}, nil
	default:
		return switches.LoopDetectionConfig{}, errors.New("unrecognized loop-protection mode")
	}
}

func (d *Device) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	status, err := d.LoopProtection(ctx)
	if err != nil {
		return nil, err
	}
	if status.Ports == nil && strings.EqualFold(status.Mode, "loop detection") {
		return nil, switches.ErrUnsupported
	}
	ports := make([]switches.LoopDetectionPortStatus, len(status.Ports))
	for i, port := range status.Ports {
		ports[i] = switches.LoopDetectionPortStatus{Port: port.Port, Status: port.State}
	}
	return ports, nil
}

func (d *Device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	view, err := d.readLoopView(ctx)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	if view.portsErr != nil {
		return switches.LoopStatus{}, view.portsErr
	}
	status := view.status
	status.Ports = slices.Clone(status.Ports)
	return status, nil
}

type loopView struct {
	status   switches.LoopStatus
	portsErr error // A bad operational table does not invalidate global settings.
}

var loopViewKey = readsnapshot.NewKey[loopView]("hrui.loop", "configuration")

func (d *Device) readLoopView(ctx context.Context) (loopView, error) {
	return readsnapshot.Get(ctx, &d.snapshots, loopViewKey, 0, func(ctx context.Context) (loopView, error) {
		page, err := d.readPage(ctx, loopPath)
		if err != nil {
			return loopView{}, err
		}
		status, err := readLoopSettings(page)
		if err != nil {
			return loopView{}, err
		}
		ports, portsErr := d.readLoopPorts(page, status.Mode)
		status.Ports = ports
		return loopView{status: status, portsErr: portsErr}, nil
	})
}

// Mutation preflights parse the live form they are about to submit.
func (d *Device) parseLoopProtection(page *goquery.Document) (switches.LoopStatus, error) {
	status, err := readLoopSettings(page)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	status.Ports, err = d.readLoopPorts(page, status.Mode)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	return status, nil
}

func (d *Device) readLoopPorts(page *goquery.Document, mode string) ([]switches.LoopPortStatus, error) {
	tables := tablesWithColumns(page, "Port", "Loop State", "Loop Status")
	if tables.Length() == 0 && !strings.EqualFold(mode, "Loop Prevention") {
		return nil, nil
	}
	if tables.Length() != 1 {
		return nil, errors.New("unrecognized or ambiguous port loop status table")
	}
	rows := tables.Find("tr")
	seen := map[string]bool{}
	var ports []switches.LoopPortStatus
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		port, ok := d.portLabel(cellText(cells, 0))
		state := cellText(cells, 2)
		if cells.Length() != 3 || !ok || strings.HasPrefix(port, "Trunk") || seen[port] || state == "" {
			return nil, errors.New("invalid or duplicate port loop status row")
		}
		seen[port] = true
		ports = append(ports, switches.LoopPortStatus{Port: port, State: state})
	}
	if len(seen) != d.profile.ports {
		return nil, errors.New("incomplete physical port loop status table")
	}
	return ports, nil
}

func readLoopSettings(page *goquery.Document) (switches.LoopStatus, error) {
	form := page.Find("form[name='loop']")
	status := switches.LoopStatus{
		Mode: selectedOption(form, "func_type"), Interval: controlValue(form, "interval_time"),
		Recovery: controlValue(form, "recover_time"),
	}
	if form.Length() != 1 || status.Mode == "" {
		return switches.LoopStatus{}, errors.New("unrecognized loop-protection form")
	}
	return status, nil
}
