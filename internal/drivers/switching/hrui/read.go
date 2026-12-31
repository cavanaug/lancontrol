package hrui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type VLAN = switches.VLAN
type PortVLAN = switches.PortVLAN

func parseIdentity(page *goquery.Document) (Identity, string, error) {
	values := map[string]string{}
	for _, row := range page.Find("table tr").EachIter() {
		cells := row.ChildrenFiltered("td")
		for i, header := range row.ChildrenFiltered("th").EachIter() {
			label := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(header.Text()), ":"))
			switch label {
			case "device model", "hardware version", "firmware version", "mac address":
				cell := cells.Eq(i)
				value := strings.TrimSpace(cell.Text())
				if value == "" {
					value = strings.TrimSpace(cell.Find("input").AttrOr("value", ""))
				}
				if previous := values[label]; previous != "" && previous != value {
					return Identity{}, "", errors.New("conflicting switch identity fields")
				}
				values[label] = value
			}
		}
	}
	if values["device model"] == "" || values["hardware version"] == "" || values["firmware version"] == "" {
		return Identity{}, "", errors.New("system information did not report model, hardware, and firmware")
	}
	mac := ""
	if addr, err := net.ParseMAC(values["mac address"]); err == nil && len(addr) == 6 {
		mac = addr.String()
	}
	return Identity{Model: values["device model"], Hardware: values["hardware version"], Firmware: values["firmware version"]}, mac, nil
}

func (d *Device) VLANs(ctx context.Context) ([]VLAN, error) {
	page, err := d.readPage(ctx, vlanForm)
	if err != nil {
		return nil, err
	}
	table := page.Find("form[name='formVlanStatus'] table")
	if table.Length() != 1 {
		return nil, errors.New("unrecognized VLAN membership table")
	}
	rows := table.Find("tr")
	headers := rows.First().ChildrenFiltered("th, td")
	columns := [][]string{
		{"vlan", "id", "vlan id"}, {"vlan name", "name"}, {"member ports", "members"},
		{"tagged ports", "tagged"}, {"untagged ports", "untagged"},
	}
	for i, labels := range columns {
		if !slices.Contains(labels, strings.ToLower(cellText(headers, i))) {
			return nil, errors.New("unrecognized VLAN membership columns")
		}
	}
	var vlans []VLAN
	seen := map[int]bool{}
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		if cells.Length() == 0 {
			continue
		}
		id, err := strconv.Atoi(cellText(cells, 0))
		if cells.Length() < 5 || err != nil || !validVID(id) || seen[id] {
			return nil, errors.New("invalid or duplicate VLAN row")
		}
		name := cellText(cells, 1)
		members, errMembers := d.portList(cellText(cells, 2))
		tagged, errTagged := d.portList(cellText(cells, 3))
		untagged, errUntagged := d.portList(cellText(cells, 4))
		if errMembers != nil || errTagged != nil || errUntagged != nil ||
			!validMembership(members, tagged, untagged) {
			return nil, fmt.Errorf("invalid membership in VLAN %d", id)
		}
		seen[id] = true
		vlans = append(vlans, VLAN{ID: id, Name: name, Tagged: tagged, Untagged: untagged})
	}
	if len(vlans) == 0 {
		return nil, errors.New("no VLAN rows returned")
	}
	slices.SortFunc(vlans, func(a, b VLAN) int { return a.ID - b.ID })
	return vlans, nil
}

func (d *Device) PortVLANs(ctx context.Context) ([]PortVLAN, error) {
	page, err := d.readPage(ctx, portForm)
	if err != nil {
		return nil, err
	}
	tables := page.Find("table").FilterFunction(func(_ int, table *goquery.Selection) bool {
		headers := table.Find("tr").First().ChildrenFiltered("th, td")
		// The edit form uses the same headers as the readback table.
		return strings.EqualFold(cellText(headers, 0), "Port") &&
			strings.EqualFold(cellText(headers, 1), "PVID") &&
			strings.EqualFold(cellText(headers, 2), "Accepted Frame Type") &&
			table.Find("input, select").Length() == 0
	})
	if tables.Length() != 1 {
		return nil, errors.New("unrecognized port VLAN table")
	}
	rows := tables.Find("tr")
	var ports []PortVLAN
	seen := map[string]bool{}
	for _, row := range rows.Slice(1, rows.Length()).EachIter() {
		cells := row.ChildrenFiltered("td")
		if cells.Length() == 0 {
			continue
		}
		port, ok := d.portLabel(cellText(cells, 0))
		pvid, err := strconv.Atoi(cellText(cells, 1))
		if cells.Length() < 3 || !ok || err != nil || !validVID(pvid) || seen[port] {
			return nil, errors.New("invalid or duplicate port PVID row")
		}
		seen[port] = true
		ports = append(ports, PortVLAN{Port: port, PVID: pvid, Admission: cellText(cells, 2)})
	}
	for port := 1; port <= d.profile.ports; port++ {
		if !seen[strconv.Itoa(port)] {
			return nil, errors.New("incomplete physical-port PVID table")
		}
	}
	return ports, nil
}

func cellText(cells *goquery.Selection, index int) string {
	return strings.TrimSpace(cells.Eq(index).Text())
}

func validVID(vid int) bool { return vid >= 1 && vid <= 4094 }

func (d *Device) portLabel(label string) (string, bool) {
	label = strings.ToLower(strings.TrimSpace(label))
	if trunk, ok := strings.CutPrefix(label, "trunk"); ok {
		number, err := strconv.Atoi(strings.TrimSpace(trunk))
		return "Trunk" + strconv.Itoa(number), err == nil && number > 0
	}
	number, err := strconv.Atoi(strings.TrimPrefix(label, "port "))
	return strconv.Itoa(number), err == nil && number >= 1 && number <= d.profile.ports
}

func (d *Device) portList(text string) ([]string, error) {
	if text == "" || text == "-" {
		return nil, nil
	}
	var ports []string
	for part := range strings.SplitSeq(text, ",") {
		if left, right, span := strings.Cut(part, "-"); span {
			first, firstErr := strconv.Atoi(strings.TrimSpace(left))
			last, lastErr := strconv.Atoi(strings.TrimSpace(right))
			if firstErr != nil || lastErr != nil || first < 1 || last > d.profile.ports || first > last {
				return nil, errors.New("invalid physical port range")
			}
			for port := first; port <= last; port++ {
				ports = append(ports, strconv.Itoa(port))
			}
			continue
		}
		label, ok := d.portLabel(part)
		if !ok {
			return nil, errors.New("invalid port label")
		}
		ports = append(ports, label)
	}
	return ports, nil
}

func validMembership(members, tagged, untagged []string) bool {
	if len(tagged)+len(untagged) != len(members) {
		return false
	}
	seen := map[string]bool{}
	for _, list := range [][]string{tagged, untagged} {
		for _, port := range list {
			if seen[port] || !slices.Contains(members, port) {
				return false
			}
			seen[port] = true
		}
	}
	return true
}
