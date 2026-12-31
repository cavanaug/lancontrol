package netgearhtml

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	const path = "/basicAddressTable.html"
	const pageSize = 200
	const maxRows = 32768
	page, err := d.page(ctx, "Read MAC table", path, loginPath, nil)
	if err != nil {
		return nil, err
	}
	formSelector := `form[action="` + path + `/a1"]`
	form := page.Find(formSelector)
	rawTotal, ok := xuiInput(form, "v_1_5_1")
	total, err := strconv.Atoi(rawTotal)
	if !ok || err != nil || total < 0 || total > maxRows || !xuiAck(page, path) {
		return nil, errors.New("NETGEAR MAC address table has an invalid entry count")
	}
	rows, err := labeledTableRows(page, "1_2_2", "VLAN ID")
	if err != nil {
		return nil, err
	}
	if len(rows) == total {
		return parseMACRows(rows)
	}
	if len(rows) > total {
		return nil, errors.New("NETGEAR MAC address table count disagrees with the displayed entries")
	}
	out := make([]switches.MACEntry, 0, total)
	seen := make(map[switches.MACEntry]bool)
	for start := 1; start <= total; start += pageSize {
		form = page.Find(formSelector)
		token, err := csrfToken(form)
		if err != nil {
			return nil, err
		}
		end := min(start+pageSize-1, total)
		fromText, toText := strconv.Itoa(start), strconv.Itoa(end)
		// The stock XUI paginator changes only the display range and uses
		// reload (submit_flag 1), which does not change switch configuration.
		page, err = d.page(ctx, "Read more MAC entries", path+"/a1", path, url.Values{
			"CSRFToken": {token}, "submit_flag": {"1"}, "submit_target": {"basicAddressTable.html"},
			"clazz_information": {"basicAddressTable.html"}, "err_flag": {"0"}, "err_msg": {""},
			"v_1_5_1": {rawTotal}, "v_1_5_2": {fromText}, "v_1_5_3": {toText}, "v_1_5_4": {strconv.Itoa(pageSize)},
		})
		if err != nil {
			return nil, err
		}
		form = page.Find(formSelector)
		count, _ := xuiInput(form, "v_1_5_1")
		confirmedStart, _ := xuiInput(form, "v_1_5_2")
		confirmedEnd, _ := xuiInput(form, "v_1_5_3")
		if !xuiAck(page, path) || count != rawTotal || confirmedStart != fromText || confirmedEnd != toText {
			return nil, errors.New("NETGEAR MAC address table changed during pagination")
		}
		rows, err = labeledTableRows(page, "1_2_2", "VLAN ID")
		if err != nil {
			return nil, err
		}
		if len(rows) != end-start+1 {
			return nil, errors.New("NETGEAR returned an incomplete MAC address table page")
		}
		entries, err := parseMACRows(rows)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if seen[entry] {
				return nil, errors.New("NETGEAR returned overlapping MAC address table pages")
			}
			seen[entry] = true
		}
		out = append(out, entries...)
	}
	return out, nil
}

func parseMACRows(rows []*goquery.Selection) ([]switches.MACEntry, error) {
	out := make([]switches.MACEntry, 0, len(rows))
	for _, row := range rows {
		fields, err := rowFields(row, "2", "3", "4", "5")
		if err != nil {
			return nil, err
		}
		vlan := vlanNumber(fields[0])
		address, err := net.ParseMAC(fields[1])
		port, kind := fields[2], fields[3]
		if port == "c1" && kind == "Management" {
			port = "CPU"
		}
		if vlan == 0 || err != nil || len(address) != 6 || (port != "CPU" && interfaceNumber(port) == 0) || kind == "" {
			return nil, errors.New("NETGEAR returned invalid MAC address data")
		}
		out = append(out, switches.MACEntry{VLAN: vlan, Address: address.String(), Port: port, Type: kind})
	}
	return out, nil
}

func (d *device) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	page, err := d.page(ctx, "Read LLDP neighbors", "/lldpRemoteDevice.html", loginPath, nil)
	if err != nil {
		return nil, err
	}
	rows, err := labeledTableRows(page, "1_1_2", "Local Port")
	if err != nil {
		return nil, err
	}
	out := make([]switches.Neighbor, 0, len(rows))
	for _, row := range rows {
		fields, err := tableFields(row, "1_1_", "2", "5", "7", "8")
		if err != nil {
			return nil, err
		}
		if n := interfaceNumber(fields[0]); n == 0 || n > physicalPorts || fields[1] == "" || fields[2] == "" {
			return nil, errors.New("NETGEAR returned invalid LLDP neighbor data")
		}
		out = append(out, switches.Neighbor{LocalPort: fields[0], ChassisID: fields[1], RemotePort: fields[2], SystemName: fields[3]})
	}
	return out, nil
}

func (d *device) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	page, err := d.page(ctx, "Read port counters", "/portStatistics.html", loginPath, nil)
	if err != nil {
		return nil, err
	}
	rows, err := labeledTableRows(page, "1_1_103", "Interface")
	if err != nil {
		return nil, err
	}
	if len(rows) != physicalPorts {
		return nil, errors.New("NETGEAR physical port counter table is incomplete")
	}
	status, err := d.portStatusRows(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]switches.PortCounters, physicalPorts)
	for _, row := range rows {
		fields, err := tableFields(row, "1_1_", "103", "2", "3", "5", "6")
		if err != nil {
			return nil, err
		}
		i := interfaceNumber(fields[0]) - 1
		if i < 0 || i >= len(out) || out[i].Port != "" || status[i].LinkUp == nil {
			return nil, errors.New("NETGEAR returned an invalid port counter interface")
		}
		var counts [4]uint64
		for j, field := range fields[1:] {
			counts[j], err = strconv.ParseUint(field, 10, 64)
			if err != nil {
				return nil, errors.New("NETGEAR returned an invalid port counter")
			}
		}
		link := "Down"
		if *status[i].LinkUp {
			link = "Up"
		}
		out[i] = switches.PortCounters{
			Port: fields[0], Link: link, RXGood: counts[0], RXBad: counts[1], TXGood: counts[2], TXBad: counts[3],
			Traffic: switches.TrafficErrorTotals(counts[1], counts[3]),
		}
	}
	return out, nil
}

func (d *device) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	const path = "/stpConfiguration.html"
	page, err := d.page(ctx, "Read STP", path, loginPath, nil)
	if err != nil {
		return switches.STPStatus{}, err
	}
	form := page.Find(`form[action="` + path + `/a1"]`)
	mode, modeOK := xuiInput(form, "v_2_1_1")
	version, versionOK := xuiInput(form, "v_2_2_1")
	maxAge, maxAgeOK := xuiInput(form, "v_5_8_1")
	forward, forwardOK := xuiInput(form, "v_5_9_1")
	if !modeOK || mode != "Enable" && mode != "Disable" || !versionOK || version == "" || !maxAgeOK || !forwardOK {
		return switches.STPStatus{}, errors.New("NETGEAR spanning tree settings are incomplete")
	}
	out := switches.STPStatus{
		Enabled: mode == "Enable", Version: version, MaxAge: maxAge, Forward: forward,
		Ports: make([]switches.STPPort, physicalPorts),
	}
	if bridgeID, ok := xuiInput(form, "v_5_1_1"); ok {
		out.BridgeID = strings.TrimSpace(bridgeID)
	}
	if out.Enabled {
		if rootID, ok := xuiInput(form, "v_5_5_1"); ok {
			out.RootBridgeID = strings.TrimSpace(rootID)
		}
		port, portOK := xuiInput(form, "v_5_7_1")
		if port = strings.TrimSpace(port); portOK && interfaceNumber(port) != 0 {
			out.RootPort = port
		}
		if rawCost, ok := xuiInput(form, "v_5_6_1"); ok {
			if cost, err := strconv.ParseUint(strings.TrimSpace(rawCost), 10, 32); err == nil {
				out.RootPathCost = new(uint32(cost))
			}
		}
	}
	page, err = d.page(ctx, "Read STP ports", "/cstPortStatus.html", loginPath, nil)
	if err != nil {
		return switches.STPStatus{}, err
	}
	rows, err := tableRows(page, "Interface")
	if err != nil {
		return switches.STPStatus{}, err
	}
	if len(rows) != physicalPorts {
		return switches.STPStatus{}, errors.New("NETGEAR physical spanning tree port table is incomplete")
	}
	for _, row := range rows {
		fields, err := rowFields(row, "1", "4", "13", "10", "11", "17")
		if err != nil {
			return switches.STPStatus{}, err
		}
		i := interfaceNumber(fields[0]) - 1
		if i < 0 || i >= len(out.Ports) || out.Ports[i].Port != "" || fields[1] == "" || fields[5] == "" {
			return switches.STPStatus{}, errors.New("NETGEAR returned invalid spanning tree port data")
		}
		out.Ports[i] = switches.STPPort{
			Port: fields[0], Role: fields[1], PathCost: fields[2], Edge: fields[3], P2P: fields[4], State: fields[5],
		}.WithTopologyKinds(out.Version)
	}
	return out, nil
}

func (d *device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	enabled, err := d.igmpEnabled(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	groups, err := d.IGMPGroups(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	return switches.IGMPStatus{Enabled: enabled, Groups: groups}, nil
}

func (d *device) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	enabled, err := d.igmpEnabled(ctx)
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	return switches.MulticastSnoopingConfig{
		Global: switches.MulticastSnoopingGlobal{Enabled: enabled},
		VLANs:  []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true,
	}, nil
}

func (d *device) igmpEnabled(ctx context.Context) (bool, error) {
	const path = "/igmpSnoopingConfiguration.html"
	page, err := d.page(ctx, "Read IGMP snooping", path, loginPath, nil)
	if err != nil {
		return false, err
	}
	mode, ok := xuiInput(page.Find(`form[action="`+path+`/a1"]`), "v_1_2_1")
	if !ok || mode != "Enable" && mode != "Disable" {
		return false, errors.New("NETGEAR IGMP snooping state is missing or invalid")
	}
	return mode == "Enable", nil
}

func (d *device) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	page, err := d.page(ctx, "Read IGMP groups", "/igmpSnoopingTable.html", loginPath, nil)
	if err != nil {
		return nil, err
	}
	rows, err := labeledTableRows(page, "1_2_2", "MAC Address")
	if err != nil {
		return nil, err
	}
	groups := make([]switches.MulticastGroup, 0, len(rows))
	for _, row := range rows {
		fields, err := rowFields(row, "2", "3", "7")
		if err != nil {
			return nil, err
		}
		mac, err := net.ParseMAC(fields[0])
		vlan := vlanNumber(fields[1])
		if err != nil || len(mac) != 6 || mac[0]&1 == 0 || vlan == 0 {
			return nil, errors.New("NETGEAR returned an invalid IGMP group")
		}
		ports, err := interfaceList(fields[2])
		if err != nil {
			return nil, err
		}
		for _, port := range ports {
			id := "g" + strconv.Itoa(port)
			if port > physicalPorts {
				id = "l" + strconv.Itoa(port-physicalPorts)
			}
			groups = append(groups, switches.MulticastGroup{Address: mac.String(), VLAN: vlan, Port: id})
		}
	}
	return groups, nil
}
