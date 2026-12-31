package netgear

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type homeInfo struct {
	Model  string                  `json:"model"`
	Ports  []struct{ Port string } `json:"ports"`
	Serial string                  `json:"sysSN"`
	XSRF   string                  `json:"xsrf"`
}

func (d *device) loadPortLabels(ctx context.Context) error {
	var home homeInfo
	if err := d.get(ctx, "home_home", &home); err != nil {
		return err
	}
	total := d.profile.ports + d.profile.lags
	// The home page has one extra UI-only port entry after the switch ports.
	if home.Model != d.profile.identity.Model || len(home.Ports) != total+1 {
		return errors.New("unrecognized NETGEAR interface inventory")
	}
	d.portLabels = make([]string, total)
	for i, row := range home.Ports[:total] {
		label := "g" + strconv.Itoa(i+1)
		if i >= d.profile.ports {
			label = "l" + strconv.Itoa(i-d.profile.ports+1)
		}
		if row.Port != label {
			return errors.New("unexpected NETGEAR interface labels")
		}
		d.portLabels[i] = label
	}
	d.serial = home.Serial
	return nil
}

type physicalPortRow struct {
	Index       int     `json:"ifindex"`
	Description *string `json:"descp"`
	Admin       *int    `json:"admin"`
	Link        *int    `json:"link"`
	Speed       string  `json:"speed"`
	Physical    string  `json:"phyStats"`
	Flow        *int    `json:"flowCtrl"`
	Duplex      *int    `json:"duplex"`
	Auto        *int    `json:"autoNego"`
	Trap        *int    `json:"trap"`
	MaxFrame    int     `json:"maxFrm"`
}

func (d *device) physicalPortRows(ctx context.Context) ([]physicalPortRow, error) {
	var data struct{ Ports []physicalPortRow }
	if err := d.get(ctx, "port_port", &data); err != nil {
		return nil, err
	}
	physical := make([]physicalPortRow, d.profile.ports)
	for _, row := range data.Ports {
		if row.Index >= 1000 && row.Index < 1000+d.profile.lags {
			continue // Logical LAG rows are a separate capability.
		}
		if row.Index < 1 || row.Index > len(physical) || physical[row.Index-1].Index != 0 ||
			!enumValue(row.Admin, 3) || !enumValue(row.Link, 2) || !enumValue(row.Flow, 3) ||
			!enumValue(row.Duplex, 3) || row.Speed == "" {
			return nil, errors.New("invalid NETGEAR port status row")
		}
		physical[row.Index-1] = row
	}
	for _, row := range physical {
		if row.Index == 0 {
			return nil, errors.New("incomplete NETGEAR physical port status")
		}
	}
	return physical, nil
}

var portStatusKey = readsnapshot.NewKey[[]switches.PortStatus]("netgear.portStatus", "configuration")

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	status, err := readsnapshot.Get(ctx, &d.snapshots, portStatusKey, 0, d.loadPortStatus)
	if err != nil {
		return nil, err
	}
	ports := slices.Clone(status)
	for i, port := range ports {
		if port.Enabled != nil {
			ports[i].Enabled = new(*port.Enabled)
		}
		if port.LinkUp != nil {
			ports[i].LinkUp = new(*port.LinkUp)
		}
		if port.Description != nil {
			ports[i].Description = new(*port.Description)
		}
	}
	return ports, nil
}

func (d *device) loadPortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	rows, err := d.physicalPortRows(ctx)
	if err != nil {
		return nil, err
	}
	ports := make([]switches.PortStatus, 0, len(rows))
	for i, row := range rows {
		speed := row.Speed
		if speed != "Auto" || *row.Duplex != 2 {
			speed += " / " + []string{"Half", "Full", "Auto"}[*row.Duplex]
		}
		enabled, linkUp := *row.Admin == 1, *row.Link == 1
		negotiated := "Link Down"
		if linkUp {
			negotiated = strings.TrimSpace(row.Physical)
			if negotiated == "" {
				negotiated = "Link Up (speed not reported)"
			}
		}
		port := switches.PortStatus{
			Port: d.portLabels[i], Admin: []string{"Disabled", "Enabled", "D-Disabled"}[*row.Admin], Speed: speed,
			Negotiated:  negotiated,
			FlowControl: []string{"Disabled", "Symmetric", "Asymmetric"}[*row.Flow], ActiveFlow: "not reported",
			Enabled: &enabled, LinkUp: &linkUp, Description: row.Description,
		}
		if *row.Admin == 2 {
			// D-Disabled reports an operational condition, not admin intent.
			port.Enabled = nil
		}
		ports = append(ports, port)
	}
	return ports, nil
}

func enumValue(value *int, count int) bool {
	return value != nil && *value >= 0 && *value < count
}

func (d *device) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	var data struct {
		Neighbors *[]struct {
			Local   *int   `json:"localPort"`
			Remote  string `json:"portID"`
			Chassis string `json:"chassisId"`
			Name    string `json:"sysName"`
		} `json:"neighbors"`
	}
	if err := d.get(ctx, "lldp_neighbor", &data); err != nil {
		return nil, err
	}
	if data.Neighbors == nil {
		return nil, errors.New("NETGEAR response is missing the LLDP neighbor table")
	}
	neighbors := make([]switches.Neighbor, 0, len(*data.Neighbors))
	for _, row := range *data.Neighbors {
		if row.Local == nil || *row.Local < 0 || *row.Local >= d.profile.ports ||
			row.Remote == "" || row.Chassis == "" {
			return nil, errors.New("invalid NETGEAR LLDP neighbor row")
		}
		neighbors = append(neighbors, switches.Neighbor{
			LocalPort: d.portLabels[*row.Local], RemotePort: row.Remote,
			ChassisID: row.Chassis, SystemName: row.Name,
		})
	}
	return neighbors, nil
}

type portVLANRow struct {
	PVID      int     `json:"pvid"`
	Admission *int    `json:"af"`
	Tagged    *string `json:"tagMbrStr"`
	Untagged  *string `json:"untagMbrStr"`
	Members   *string `json:"mbrStr"`
	Ingress   *int    `json:"if"`
	Priority  *int    `json:"ppri"`
	Dynamic   *string `json:"dynamicMbrStr"`
	Forbidden *string `json:"forbidMbrStr"`
}

var portAdmissionLabels = [...]string{"All", "VLAN Only", "Untagged Only"}

func (d *device) portVLANRows(ctx context.Context) ([]portVLANRow, error) {
	var data struct {
		Ports []portVLANRow `json:"ports"`
	}
	if err := d.get(ctx, "vlan_intf", &data); err != nil {
		return nil, err
	}
	if len(data.Ports) != len(d.portLabels) {
		return nil, errors.New("incomplete NETGEAR interface VLAN table")
	}
	for _, row := range data.Ports {
		if !validVID(row.PVID) || !enumValue(row.Admission, 3) || row.Tagged == nil || row.Untagged == nil {
			return nil, errors.New("invalid NETGEAR interface VLAN row")
		}
	}
	return data.Ports, nil
}

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	views, err := d.readVLANViews(ctx)
	if err != nil {
		return nil, err
	}
	ports := slices.Clone(views.ports) // Isolation is added only to this copy.
	var protected struct {
		Ports []struct{ State *int }
	}
	if err := d.get(ctx, "port_protect", &protected); err != nil {
		return nil, err
	}
	// The stock CLI and web UI call this protected-port membership.
	// The CGI table contains physical ports only, in native port order.
	if len(protected.Ports) != d.profile.ports {
		return nil, errors.New("NETGEAR protected-port table has an unexpected interface layout")
	}
	for i, row := range protected.Ports {
		if !enumValue(row.State, 2) {
			return nil, errors.New("NETGEAR protected-port state is missing or invalid")
		}
		ports[i].Isolated = new(*row.State == 1)
	}
	return ports, nil
}

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	views, err := d.readVLANViews(ctx)
	if err != nil {
		return nil, err
	}
	vlans := slices.Clone(views.vlans)
	for i := range vlans {
		vlans[i].Tagged = slices.Clone(vlans[i].Tagged)
		vlans[i].Untagged = slices.Clone(vlans[i].Untagged)
	}
	return vlans, nil
}

type vlanViews struct {
	vlans []switches.VLAN
	ports []switches.PortVLAN
}

var vlanViewsKey = readsnapshot.NewKey[vlanViews]("netgear.vlanViews", "configuration")

func (d *device) readVLANViews(ctx context.Context) (vlanViews, error) {
	return readsnapshot.Get(ctx, &d.snapshots, vlanViewsKey, 0, func(ctx context.Context) (vlanViews, error) {
		vlans, ports, _, err := d.loadVLANViews(ctx)
		return vlanViews{vlans: vlans, ports: ports}, err
	})
}

// loadVLANViews is the live reader for mutation guards and startup
// comparison. Native form fields are never part of the shared projection.
func (d *device) loadVLANViews(ctx context.Context) ([]switches.VLAN, []switches.PortVLAN, []portVLANRow, error) {
	var data struct {
		VLANs []struct {
			ID      int     `json:"vlan"`
			Name    string  `json:"name"`
			Members *string `json:"mbrs"`
		} `json:"vlans"`
	}
	if err := d.get(ctx, "vlan_status", &data); err != nil {
		return nil, nil, nil, err
	}
	index := make(map[int]int, len(data.VLANs))
	namedMembers := make([]map[string]bool, 0, len(data.VLANs))
	vlans := make([]switches.VLAN, 0, len(data.VLANs))
	for _, row := range data.VLANs {
		if _, exists := index[row.ID]; exists || !validVID(row.ID) || row.Members == nil {
			return nil, nil, nil, errors.New("invalid or duplicate NETGEAR VLAN")
		}
		members, err := d.membersByName(*row.Members)
		if err != nil {
			return nil, nil, nil, err
		}
		index[row.ID] = len(vlans)
		namedMembers = append(namedMembers, members)
		vlans = append(vlans, switches.VLAN{ID: row.ID, Name: row.Name})
	}
	if len(vlans) == 0 {
		return nil, nil, nil, errors.New("missing NETGEAR VLAN inventory")
	}
	rows, err := d.portVLANRows(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	ports := make([]switches.PortVLAN, 0, len(rows))
	// The stock UI labels vlan_intf rows by the matching home_home index.
	// Cross-check that positional layout against vlan_status's named members.
	// The named view does not report PVIDs or tagging.
	for i, row := range rows {
		port := d.portLabels[i]
		ports = append(ports, switches.PortVLAN{
			Port: port, PVID: row.PVID,
			Admission: portAdmissionLabels[*row.Admission],
		})
		seen := map[int]bool{}
		for tagged, text := range []*string{row.Untagged, row.Tagged} {
			membership, err := vlanIDs(*text)
			if err != nil {
				return nil, nil, nil, err
			}
			for _, vid := range membership {
				position, exists := index[vid]
				if !exists || seen[vid] || !namedMembers[position][port] {
					return nil, nil, nil, errors.New("NETGEAR interface rows disagree with named VLAN membership")
				}
				seen[vid] = true
				if tagged == 1 {
					vlans[position].Tagged = append(vlans[position].Tagged, port)
				} else {
					vlans[position].Untagged = append(vlans[position].Untagged, port)
				}
			}
		}
	}
	for i, vlan := range vlans {
		if len(vlan.Tagged)+len(vlan.Untagged) != len(namedMembers[i]) {
			return nil, nil, nil, errors.New("NETGEAR interface rows disagree with named VLAN membership")
		}
	}
	slices.SortFunc(vlans, func(a, b switches.VLAN) int { return a.ID - b.ID })
	return vlans, ports, rows, nil
}

func (d *device) membersByName(text string) (map[string]bool, error) {
	members := map[string]bool{}
	if strings.TrimSpace(text) == "" {
		return members, nil
	}
	for field := range strings.SplitSeq(text, ",") {
		left, right, span := strings.Cut(field, "-")
		firstLabel := strings.TrimSpace(left)
		first := slices.Index(d.portLabels, firstLabel)
		last := first
		if span {
			lastLabel := strings.TrimSpace(right)
			last = slices.Index(d.portLabels, lastLabel)
			if first < 0 || last < first || firstLabel[0] != lastLabel[0] {
				return nil, errors.New("invalid NETGEAR VLAN status port range")
			}
		}
		if first < 0 {
			return nil, errors.New("unrecognized NETGEAR VLAN status port")
		}
		for i := first; i <= last; i++ {
			port := d.portLabels[i]
			if members[port] {
				return nil, errors.New("duplicate NETGEAR VLAN status port")
			}
			members[port] = true
		}
	}
	return members, nil
}

func validVID(vid int) bool { return vid >= 1 && vid <= 4094 }

func vlanIDs(text string) ([]int, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var ids []int
	for field := range strings.SplitSeq(text, ",") {
		left, right, span := strings.Cut(field, "-")
		first, firstErr := strconv.Atoi(strings.TrimSpace(left))
		last := first
		var lastErr error
		if span {
			last, lastErr = strconv.Atoi(strings.TrimSpace(right))
		}
		if firstErr != nil || lastErr != nil || !validVID(first) || !validVID(last) ||
			first > last || last-first+1 > 4094-len(ids) {
			return nil, errors.New("invalid NETGEAR VLAN membership list")
		}
		for vid := first; vid <= last; vid++ {
			ids = append(ids, vid)
		}
	}
	return ids, nil
}
