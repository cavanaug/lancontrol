package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	physicalPorts = 26
	logicalPorts  = 8
	pvidPath      = "/portPvidConfiguration.html"
	statusPath    = "/portsConfiguration.html"
	sfpInfoPath   = "/portsTransceiverInformation.html"
	vlanPath      = "/vlanStatus.html"
	firstColumn   = "1"
)

var frameAdmission = map[string]string{
	"Admit All": "All", "AdmitTaggedOnly": "Tagged Only", "AdmitUntaggedOnly": "Untagged Only",
}

var errVLANMembership = errors.New("NETGEAR VLAN and interface membership disagree")

type portVLANRow struct {
	switches.PortVLAN
	tagged, untagged   []int
	forbidden, dynamic []int
	membershipKnown    bool
	settings           [2]string
}

type portStatusRow struct {
	switches.PortStatus
	kind     string
	settings [3]string
}

var (
	portVLANRowsKey   = readsnapshot.NewKey[[]portVLANRow]("netgearhtml.portVLANs", "configuration")
	portStatusRowsKey = readsnapshot.NewKey[[]portStatusRow]("netgearhtml.portStatus", "configuration")
)

func (d *device) Inventory(ctx context.Context) (switches.Inventory, error) {
	rows, err := d.portVLANRows(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	status, err := d.portStatusRows(ctx)
	if err != nil {
		return switches.Inventory{}, err
	}
	vlans, err := d.vlans(ctx, rows, status, nil)
	if err != nil {
		return switches.Inventory{}, err
	}
	interfaces := make([]switches.Interface, 0, len(rows))
	for i, row := range rows {
		var portStatus switches.PortStatus
		if i < len(status) {
			portStatus = clonePortStatus(status[i].PortStatus)
		}
		interfaces = append(interfaces, switches.InterfaceFromPort(row.PortVLAN, portStatus))
	}
	lags := []switches.Aggregate{}
	if d.lagDraft {
		groups, err := d.LinkAggregation(ctx)
		if err != nil {
			return switches.Inventory{}, err
		}
		for _, group := range groups {
			lags = append(lags, switches.AggregateFromLAG(group))
		}
	}
	return switches.Inventory{VLANs: vlans, Interfaces: interfaces, LAGs: lags}, nil
}

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	rows, err := d.portVLANRows(ctx)
	if err != nil {
		return nil, err
	}
	status, err := d.portStatusRows(ctx)
	if err != nil {
		return nil, err
	}
	return d.vlans(ctx, rows, status, nil)
}

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	rows, err := d.portVLANRows(ctx)
	if err != nil {
		return nil, err
	}
	ports := make([]switches.PortVLAN, len(rows))
	for i, row := range rows {
		ports[i] = row.PortVLAN
	}
	return ports, nil
}

func (d *device) portVLANRows(ctx context.Context) ([]portVLANRow, error) {
	return readsnapshot.Get(ctx, &d.snapshots, portVLANRowsKey, 0, d.loadPortVLANRows)
}

func (d *device) loadPortVLANRows(ctx context.Context) ([]portVLANRow, error) {
	page, err := d.page(ctx, "Read PVIDs", pvidPath, loginPath, nil)
	if err != nil {
		return nil, err
	}
	token, err := csrfToken(page.Find(`form[action="/portPvidConfiguration.html/a1"]`))
	if err != nil {
		return nil, err
	}
	// The UI selects its All view using a form POST. These fields only change
	// the displayed interface filter; they contain no configuration fields.
	page, err = d.page(ctx, "Read more PVIDs", pvidPath+"/a1", pvidPath, url.Values{
		"CSRFToken": {token}, "v_1_1_1_extn": {"All"}, "v_1_1_2": {"^Physical$|^Channel$"},
		"inputBox_interface_1_1_2": {""}, "v_g_1_2_40": {"0"}, "v_1_3_1_extn": {"All"},
		"inputBox_interface_1_3_2": {""}, "submit_flag": {"1"}, "submit_target": {"portPvidConfiguration.html"},
		"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {"portPvidConfiguration.html"},
	})
	if err != nil {
		return nil, err
	}
	rows, err := tableRows(page, "Interface")
	if err != nil {
		return nil, err
	}
	ports := make([]portVLANRow, physicalPorts+logicalPorts)
	for _, row := range rows {
		fields, err := rowFields(row, firstColumn, "4", "5", "11", "12")
		if err != nil {
			return nil, err
		}
		port, pvidText, admissionText := fields[0], fields[1], fields[2]
		index, pvid := interfaceNumber(port), vlanNumber(pvidText)
		admission := frameAdmission[admissionText]
		if index == 0 || ports[index-1].Port != "" || pvid == 0 || admission == "" {
			return nil, errors.New("invalid or duplicate NETGEAR interface VLAN row")
		}
		untagged, err := numberList(fields[3], vlanNumber)
		if err != nil {
			return nil, fmt.Errorf("NETGEAR untagged VLAN list: %w", err)
		}
		tagged, err := numberList(fields[4], vlanNumber)
		if err != nil {
			return nil, fmt.Errorf("NETGEAR tagged VLAN list: %w", err)
		}
		portRow := portVLANRow{
			PortVLAN: switches.PortVLAN{Port: port, PVID: pvid, Admission: admission},
			tagged:   tagged, untagged: untagged,
		}
		settings, err := rowFields(row, "6", "8")
		if err == nil {
			copy(portRow.settings[:], settings)
		}
		protected, err := rowFields(row, "13", "14")
		if err == nil {
			portRow.forbidden, err = numberList(protected[0], vlanNumber)
			if err != nil {
				return nil, errors.New("invalid NETGEAR forbidden VLAN list")
			}
			portRow.dynamic, err = numberList(protected[1], vlanNumber)
			if err != nil {
				return nil, errors.New("invalid NETGEAR dynamic VLAN list")
			}
			portRow.membershipKnown = true
		}
		ports[index-1] = portRow
	}
	for _, port := range ports {
		if port.Port == "" {
			return nil, errors.New("incomplete NETGEAR interface VLAN table")
		}
	}
	return ports, nil
}

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	rows, err := d.portStatusRows(ctx)
	if err != nil {
		return nil, err
	}
	status := make([]switches.PortStatus, len(rows))
	for i, row := range rows {
		status[i] = clonePortStatus(row.PortStatus)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for port, module := range d.sfpModules(ctx) {
		status[port-1].SFPModule = module
	}
	return status, nil
}

func (d *device) InterfaceDescriptions(ctx context.Context) ([]switches.PortStatus, error) {
	physical, err := d.portStatusRows(ctx)
	if err != nil {
		return nil, err
	}
	logical, err := d.lagSlots(ctx)
	if err != nil {
		return nil, err
	}
	ports := make([]switches.PortStatus, 0, len(physical)+len(logical))
	for _, row := range physical {
		ports = append(ports, clonePortStatus(row.PortStatus))
	}
	for _, slot := range logical {
		ports = append(ports, clonePortStatus(slot.status))
	}
	return ports, nil
}

func clonePortStatus(status switches.PortStatus) switches.PortStatus {
	if status.Enabled != nil {
		status.Enabled = new(*status.Enabled)
	}
	if status.LinkUp != nil {
		status.LinkUp = new(*status.LinkUp)
	}
	if status.Description != nil {
		status.Description = new(*status.Description)
	}
	return status
}

func (d *device) sfpModules(ctx context.Context) map[int]switches.SFPModule {
	page, err := d.page(ctx, "Read transceivers", sfpInfoPath, loginPath, nil)
	if err != nil {
		return nil
	}
	rows, err := labeledTableRows(page, "1_1_1", "Port")
	if err != nil {
		return nil
	}
	modules := make(map[int]switches.SFPModule, 2)
	for _, row := range rows {
		fields, err := tableFields(row, "1_1_", "1", "9")
		if err != nil {
			continue
		}
		port := interfaceNumber(fields[0])
		if port != 25 && port != 26 {
			continue
		}
		if _, duplicate := modules[port]; duplicate {
			return nil
		}
		modules[port] = netgearSFPCompliance(fields[1])
	}
	return modules
}

func netgearSFPCompliance(value string) switches.SFPModule {
	switch strings.ToUpper(value) {
	case "100BASE-FX", "1000BASE-SX", "1000BASE-LX", "1000BASE-LX10", "1000BASE-BX10",
		"1000BASE-BX10-D", "1000BASE-BX10-U", "1000BASE-EX", "1000BASE-ZX":
		return switches.SFPModuleFiber
	case "1000BASE-T", "10GBASE-T":
		return switches.SFPModuleRJ45
	case "10GBASE-CR", "10GSFP+CU":
		return switches.SFPModuleDAC
	default:
		return switches.SFPModuleUnknown
	}
}

func (d *device) portStatusRows(ctx context.Context) ([]portStatusRow, error) {
	return readsnapshot.Get(ctx, &d.snapshots, portStatusRowsKey, 0, d.loadPortStatusRows)
}

func (d *device) loadPortStatusRows(ctx context.Context) ([]portStatusRow, error) {
	page, err := d.page(ctx, "Read port status", statusPath, loginPath, nil)
	if err != nil {
		return nil, err
	}
	rows, err := tableRows(page, "Port")
	if err != nil {
		return nil, err
	}
	ports := make([]portStatusRow, physicalPorts)
	for _, row := range rows {
		fields, err := rowFields(row, firstColumn, "2", "4", "6", "17", "18", "9", "10", "20")
		if err != nil {
			return nil, err
		}
		port, description, kind, admin := fields[0], fields[1], fields[2], fields[3]
		speed, duplex, physical, link, flow := fields[4], fields[5], fields[6], fields[7], fields[8]
		index := interfaceNumber(port)
		if index == 0 || index > physicalPorts || ports[index-1].Port != "" ||
			(admin != "Enable" && admin != "Disable") || (link != "Link Up" && link != "Link Down") || speed == "" || kind == "" {
			return nil, errors.New("invalid or duplicate NETGEAR physical port status")
		}
		enabled, linkUp := admin == "Enable", link == "Link Up"
		if duplex != "" && (speed != "Auto" || duplex != "Auto") {
			speed += " / " + duplex
		}
		if !linkUp || physical == "" || physical == "Unknown" {
			physical = link
		}
		portRow := portStatusRow{
			PortStatus: switches.PortStatus{
				Port: port, Admin: admin, Speed: speed, Negotiated: physical, FlowControl: flow,
				Enabled: &enabled, LinkUp: &linkUp, Description: &description,
			},
			kind: kind,
		}
		settings, err := rowFields(row, "7", "11", "12")
		if err == nil {
			copy(portRow.settings[:], settings)
		}
		ports[index-1] = portRow
	}
	for _, port := range ports {
		if port.Port == "" {
			return nil, errors.New("incomplete NETGEAR physical port status")
		}
	}
	return ports, nil
}

func (d *device) vlans(ctx context.Context, ports []portVLANRow, status []portStatusRow, mirror *switches.MirrorSession) ([]switches.VLAN, error) {
	page, err := d.page(ctx, "List VLANs", vlanPath, loginPath, nil)
	if err != nil {
		return nil, err
	}
	rows, err := tableRows(page, "VLAN ID")
	if err != nil {
		return nil, err
	}
	type nativeVLAN struct {
		switches.VLAN
		members []int
	}
	byID := make(map[int]*nativeVLAN, len(rows))
	for _, row := range rows {
		fields, err := rowFields(row, firstColumn, "2", "4")
		if err != nil {
			return nil, err
		}
		vid := vlanNumber(fields[0])
		if vid == 0 || byID[vid] != nil {
			return nil, errors.New("invalid or duplicate NETGEAR VLAN")
		}
		members, err := interfaceList(fields[2])
		if err != nil {
			return nil, fmt.Errorf("NETGEAR VLAN member list: %w", err)
		}
		byID[vid] = &nativeVLAN{
			VLAN:    switches.VLAN{ID: vid, Name: fields[1], Tagged: []string{}, Untagged: []string{}},
			members: members,
		}
	}
	if byID[1] == nil {
		return nil, errors.New("NETGEAR VLAN table is missing the default VLAN")
	}
	for index, port := range ports {
		if byID[port.PVID] == nil {
			return nil, fmt.Errorf("NETGEAR %s PVID %d is missing from the VLAN table", port.Port, port.PVID)
		}
		for _, vid := range port.untagged {
			row := byID[vid]
			if row == nil || slices.Contains(port.tagged, vid) {
				return nil, errVLANMembership
			}
			if !slices.Contains(row.members, index+1) {
				// The PVID view reports default untagged membership for
				// inactive LAGs and physical ports assigned to a LAG. The
				// VLAN Status page reports effective members.
				if vid == 1 && port.PVID == 1 && (index >= len(status) || status[index].kind == "Trunk Member") {
					continue
				}
				if index >= physicalPorts && vid == port.PVID {
					if err := d.confirmLogicalVLANSlot(ctx, row.VLAN, port, index, "2"); err != nil {
						return nil, err
					}
					row.members = append(row.members, index+1)
					row.Untagged = append(row.Untagged, port.Port)
					continue
				}
				// VLAN Status omits the active Probe's untagged PVID; the
				// Port PVID Configuration table still reports it unchanged.
				if vid != port.PVID || index >= len(status) || status[index].Port != port.Port || status[index].kind != "Probe" {
					return nil, errVLANMembership
				}
				if err := d.confirmMirrorProbe(ctx, port.Port, status, mirror); err != nil {
					return nil, err
				}
				row.members = append(row.members, index+1)
			}
			row.Untagged = append(row.Untagged, port.Port)
		}
		for _, vid := range port.tagged {
			row := byID[vid]
			if row == nil {
				return nil, errVLANMembership
			}
			if !slices.Contains(row.members, index+1) {
				if err := d.confirmLogicalVLANSlot(ctx, row.VLAN, port, index, "1"); err != nil {
					return nil, err
				}
				row.members = append(row.members, index+1)
			}
			row.Tagged = append(row.Tagged, port.Port)
		}
	}
	vlans := make([]switches.VLAN, 0, len(byID))
	for _, row := range byID {
		if len(row.Tagged)+len(row.Untagged) != len(row.members) {
			return nil, errVLANMembership
		}
		vlans = append(vlans, row.VLAN)
	}
	slices.SortFunc(vlans, func(a, b switches.VLAN) int { return a.ID - b.ID })
	return vlans, nil
}

func (d *device) confirmLogicalVLANSlot(ctx context.Context, vlan switches.VLAN, port portVLANRow, index int, want string) error {
	if index < physicalPorts || d.identity.Boot != rebootBootloader || !port.membershipKnown ||
		slices.Contains(port.forbidden, vlan.ID) || slices.Contains(port.dynamic, vlan.ID) {
		return errVLANMembership
	}
	// VLAN Status can omit a detached aggregate. The configured membership
	// must agree with the independent native bitmap before reporting it.
	slot, err := d.logicalVLANBitmapSlot(ctx, vlan, index)
	if err != nil || slot != want {
		return fmt.Errorf("%w: could not confirm configured NETGEAR LAG membership", errVLANMembership)
	}
	return nil
}

func tableRows(page *goquery.Document, firstHeader string) ([]*goquery.Selection, error) {
	return labeledTableRows(page, "1_2_1", firstHeader)
}

func labeledTableRows(page *goquery.Document, headerID, header string) ([]*goquery.Selection, error) {
	table := page.Find("table#tbl1")
	rows := table.ChildrenFiltered("tbody, thead").ChildrenFiltered("tr")
	if table.Length() != 1 || rows.Length() == 0 ||
		strings.TrimSpace(rows.First().ChildrenFiltered(`[id="`+headerID+`"]`).Text()) != header {
		return nil, fmt.Errorf("NETGEAR page is missing the %s table", header)
	}
	var data []*goquery.Selection
	rows.Each(func(i int, row *goquery.Selection) {
		id, _ := row.Attr("id")
		if i == 0 || (i == 1 && id == "g_1_2" && header != "VLAN ID") {
			return
		}
		data = append(data, row)
	})
	return data, nil
}

func rowFields(row *goquery.Selection, columns ...string) ([]string, error) {
	return tableFields(row, "1_2_", columns...)
}

func tableFields(row *goquery.Selection, prefix string, columns ...string) ([]string, error) {
	values := make([]string, 0, len(columns))
	for _, column := range columns {
		value, ok := tableField(row, prefix+column)
		if !ok {
			return nil, fmt.Errorf("NETGEAR table row is missing a unique value for column %s", column)
		}
		values = append(values, value)
	}
	return values, nil
}

func tableField(row *goquery.Selection, id string) (string, bool) {
	input := row.ChildrenFiltered(`[id="` + id + `"]`).Find(`input[type=hidden]`)
	if input.Length() != 1 {
		return "", false
	}
	value, ok := input.Attr("value")
	return strings.TrimSpace(value), ok
}

func interfaceNumber(label string) int {
	if len(label) < 2 {
		return 0
	}
	n, err := strconv.Atoi(label[1:])
	if err != nil || n < 1 || label[1:] != strconv.Itoa(n) {
		return 0
	}
	switch {
	case label[0] == 'g' && n <= physicalPorts:
		return n
	case label[0] == 'l' && n <= logicalPorts:
		return physicalPorts + n
	default:
		return 0
	}
}

func vlanNumber(text string) int {
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 || n > 4094 {
		return 0
	}
	return n
}

func interfaceList(text string) ([]int, error) {
	number := func(label string) int {
		if id, ok := strings.CutPrefix(label, "lag "); ok {
			label = "l" + id
		}
		return interfaceNumber(label)
	}
	for item := range strings.SplitSeq(text, ",") {
		first, last, ranged := strings.Cut(item, "-")
		if !ranged {
			continue
		}
		startPorts := number(strings.TrimSpace(first)) <= physicalPorts
		endPorts := number(strings.TrimSpace(last)) <= physicalPorts
		if startPorts != endPorts {
			return nil, errors.New("NETGEAR interface range crosses physical and logical port classes")
		}
	}
	return numberList(text, number)
}

func numberList(text string, number func(string) int) ([]int, error) {
	if text == "" || text == "None" {
		return nil, nil
	}
	var values []int
	seen := map[int]bool{}
	for _, item := range strings.Split(text, ",") {
		start, end, ranged := strings.Cut(item, "-")
		first := number(strings.TrimSpace(start))
		last := first
		if ranged {
			last = number(strings.TrimSpace(end))
		}
		if first == 0 || last < first {
			return nil, errors.New("invalid range or identifier")
		}
		for n := first; n <= last; n++ {
			if seen[n] {
				return nil, errors.New("duplicate identifier")
			}
			seen[n] = true
			values = append(values, n)
		}
	}
	return values, nil
}
