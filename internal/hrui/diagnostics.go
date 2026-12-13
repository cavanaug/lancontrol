package hrui

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/switchctl/internal/switches"
)

func tableRows(page *goquery.Document, columns ...string) (*goquery.Selection, error) {
	tables := page.Find("table").FilterFunction(func(_ int, table *goquery.Selection) bool {
		headers := table.Find("tr").First().ChildrenFiltered("th")
		for i, label := range columns {
			if !strings.EqualFold(cellText(headers, i), label) {
				return false
			}
		}
		return true
	})
	if tables.Length() != 1 {
		return nil, errors.New("unrecognized or ambiguous table: " + strings.Join(columns, ", "))
	}
	return tables.Find("tr"), nil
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
	rows, err := tableRows(page, "Group ID", "Type", "Member port", "Aggregated Port")
	if err != nil {
		return nil, err
	}
	var groups []switches.LAG
	seen := map[string]bool{}
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		id, ok := d.portLabel(cellText(cells, 0))
		members, memberErr := d.portList(cellText(cells, 2))
		active, activeErr := d.portList(cellText(cells, 3))
		if cells.Length() < 4 || !ok || !strings.HasPrefix(id, "Trunk") || memberErr != nil ||
			activeErr != nil || len(members) == 0 || seen[id] {
			return nil, errors.New("invalid or duplicate link aggregation row")
		}
		for _, port := range active {
			if !slices.Contains(members, port) {
				return nil, errors.New("aggregated port is not a configured group member")
			}
		}
		seen[id] = true
		groups = append(groups, switches.LAG{
			ID: id, Mode: cellText(cells, 1), Members: members, ActiveMembers: active,
		})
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
	enabled := ""
	for _, row := range form.Find("tr").EachIter() {
		if cellText(row.ChildrenFiltered("th"), 0) == "Spanning Tree Status" {
			enabled = cellText(row.ChildrenFiltered("td"), 0)
		}
	}
	status.Enabled = enabled == "Enable"
	status.Version, status.Priority = selectedOption(form, "version"), selectedOption(form, "priority")
	status.MaxAge, status.Hello, status.Forward = controlValue(form, "maxage"), controlValue(form, "hello"), controlValue(form, "delay")
	if (enabled != "Enable" && enabled != "Disable") || status.Version == "" || status.Priority == "" ||
		status.MaxAge == "" || status.Hello == "" || status.Forward == "" {
		return switches.STPStatus{}, errors.New("incomplete global spanning-tree information")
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
		})
	}
	return status, nil
}

func (d *Device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	var status switches.IGMPStatus
	page, err := d.readPage(ctx, "/igmp.cgi?page=dump")
	if err != nil {
		return status, err
	}
	input := page.Find("form[name='igmp'] input[name='enable_igmp']")
	if input.Length() != 1 {
		return status, errors.New("unrecognized IGMP snooping status")
	}
	_, status.Enabled = input.Attr("checked")
	rows, err := tableRows(page, "IP Address", "Port", "VLAN ID")
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		address, addrErr := netip.ParseAddr(cellText(cells, 0))
		vid, vidErr := strconv.Atoi(cellText(cells, 2))
		if cells.Length() != 3 || addrErr != nil || !address.IsMulticast() || vidErr != nil || !validVID(vid) {
			return switches.IGMPStatus{}, errors.New("invalid IGMP multicast group row")
		}
		status.Groups = append(status.Groups, switches.MulticastGroup{
			Address: address.String(), Port: cellText(cells, 1), VLAN: vid,
		})
	}
	return status, nil
}

func (d *Device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	page, err := d.readPage(ctx, "/loop.cgi")
	if err != nil {
		return switches.LoopStatus{}, err
	}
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
