package tplink

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	portPath = "/PortSettingRpm.htm"
	vlanPath = "/Vlan8021QRpm.htm"
	pvidPath = "/Vlan8021QPvidRpm.htm"
	lagCount = 2

	autoSpeed       = 1
	unreportedSpeed = 7
)

const (
	portGroup = "easy-smart-ports"
	vlanGroup = "easy-smart-vlans"
)

var (
	portSettingsKey = readsnapshot.NewKey[portSettings](portGroup)
	vlanTableKey    = readsnapshot.NewKey[vlanTable](vlanGroup)
	pvidKey         = readsnapshot.NewKey[[]switches.PortVLAN]("easy-smart-pvids", vlanGroup)
)

func (d *device) VLANs(ctx context.Context) ([]switches.VLAN, error) {
	table, err := readsnapshot.Get(ctx, &d.reads, vlanTableKey, 0, d.readVLANTable)
	if err != nil {
		return nil, err
	}
	vlans := make([]switches.VLAN, 0, len(table.rows))
	if !table.enabled {
		return vlans, nil
	}
	for _, row := range table.rows {
		vlans = append(vlans, row.value())
	}
	return vlans, nil
}

type vlanRow struct {
	id               int
	name             string
	tagged, untagged uint
}

func (v vlanRow) value() switches.VLAN {
	return switches.VLAN{ID: v.id, Name: v.name, Tagged: maskPorts(v.tagged), Untagged: maskPorts(v.untagged)}
}

type vlanTable struct {
	enabled bool
	limit   int
	rows    []vlanRow
}

func (d *device) readVLANTable(ctx context.Context) (vlanTable, error) {
	var data struct {
		Mode     *int     `json:"state"`
		Ports    int      `json:"portNum"`
		Count    *int     `json:"count"`
		Max      int      `json:"maxVids"`
		IDs      []int    `json:"vids"`
		Names    []string `json:"names"`
		Tagged   []uint   `json:"tagMbrs"`
		Untagged []uint   `json:"untagMbrs"`
	}
	if err := d.readData(ctx, vlanPath, "qvlan_ds", &data); err != nil {
		return vlanTable{}, err
	}
	if data.Ports != portCount || data.Mode == nil || (*data.Mode != 0 && *data.Mode != 1) ||
		data.Count == nil || *data.Count < 0 || *data.Count > 32 ||
		data.IDs == nil || data.Names == nil || data.Tagged == nil || data.Untagged == nil ||
		len(data.IDs) != *data.Count || len(data.Names) != *data.Count ||
		len(data.Tagged) != *data.Count || len(data.Untagged) != *data.Count {
		return vlanTable{}, errors.New("invalid TP-Link 802.1Q VLAN table")
	}
	table := vlanTable{enabled: *data.Mode == 1, limit: data.Max}
	seen := make(map[int]bool, *data.Count)
	for i, id := range data.IDs {
		tagged, untagged := data.Tagged[i], data.Untagged[i]
		if !validVLAN(id) || seen[id] || tagged&untagged != 0 || (tagged|untagged)>>portCount != 0 {
			return vlanTable{}, errors.New("invalid TP-Link 802.1Q VLAN membership")
		}
		seen[id] = true
		table.rows = append(table.rows, vlanRow{id: id, name: data.Names[i], tagged: tagged, untagged: untagged})
	}
	return table, nil
}

func maskPorts(mask uint) []string {
	ports := make([]string, 0, portCount)
	for i := range portCount {
		if mask&(1<<i) != 0 {
			ports = append(ports, strconv.Itoa(i+1))
		}
	}
	return ports
}

func validVLAN(id int) bool { return id >= 1 && id <= 4094 }

func (d *device) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	ports, err := readsnapshot.Get(ctx, &d.reads, pvidKey, 0, func(ctx context.Context) ([]switches.PortVLAN, error) {
		ports, _, err := d.readPVIDs(ctx)
		return ports, err
	})
	return slices.Clone(ports), err
}

func (d *device) readPVIDs(ctx context.Context) ([]switches.PortVLAN, *int, error) {
	var data struct {
		Mode  *int  `json:"state"`
		Ports int   `json:"portNum"`
		PVIDs []int `json:"pvids"`
	}
	if err := d.readData(ctx, pvidPath, "pvid_ds", &data); err != nil {
		return nil, nil, err
	}
	if data.Ports != portCount || len(data.PVIDs) != portCount {
		return nil, nil, errors.New("invalid TP-Link PVID port layout")
	}
	ports := make([]switches.PortVLAN, 0, portCount)
	for i, id := range data.PVIDs {
		if !validVLAN(id) {
			return nil, nil, errors.New("invalid TP-Link port PVID")
		}
		ports = append(ports, switches.PortVLAN{Port: strconv.Itoa(i + 1), PVID: id})
	}
	return ports, data.Mode, nil
}

type portSettings struct {
	State      []int `json:"state"`
	Speed      []int `json:"spd_cfg"`
	Negotiated []int `json:"spd_act"`
	Flow       []int `json:"fc_cfg"`
	ActiveFlow []int `json:"fc_act"`
	LAG        []int `json:"trunk_info"`
}

var portSpeeds = [...]string{"down", "auto", "10M half", "10M full", "100M half", "100M full", "1G full", ""}

func (d *device) ports(ctx context.Context) (portSettings, error) {
	return readsnapshot.Get(ctx, &d.reads, portSettingsKey, 0, d.loadPorts)
}

func (d *device) loadPorts(ctx context.Context) (portSettings, error) {
	var data portSettings
	if err := d.readData(ctx, portPath, "all_info", &data); err != nil {
		return portSettings{}, err
	}
	for _, field := range []struct {
		values []int
		max    int
	}{
		{data.State, 1}, {data.Speed, len(portSpeeds) - 1}, {data.Negotiated, len(portSpeeds) - 1},
		{data.Flow, 1}, {data.ActiveFlow, 1}, {data.LAG, lagCount},
	} {
		// Version 4.0 serves two zero-filled slots after the eight physical ports.
		if len(field.values) != portCount+2 || field.values[portCount] != 0 || field.values[portCount+1] != 0 ||
			slices.ContainsFunc(field.values, func(value int) bool { return value < 0 || value > field.max }) {
			return portSettings{}, errors.New("invalid TP-Link port status table")
		}
	}
	return data, nil
}

func (d *device) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	data, err := d.ports(ctx)
	if err != nil {
		return nil, err
	}
	return data.portStatus(), nil
}

func (data portSettings) portStatus() []switches.PortStatus {
	ports := make([]switches.PortStatus, 0, portCount)
	for i := range portCount {
		ports = append(ports, data.status(i))
	}
	return ports
}

func (data portSettings) status(i int) switches.PortStatus {
	admin := [...]string{"disabled", "enabled"}
	flow := [...]string{"off", "on"}
	enabled := data.State[i] == 1
	negotiated := data.Negotiated[i]
	var linkUp *bool
	if negotiated != autoSpeed && negotiated != unreportedSpeed {
		up := negotiated != 0
		linkUp = &up
	}
	return switches.PortStatus{
		Port: strconv.Itoa(i + 1), Admin: admin[data.State[i]], Enabled: &enabled, LinkUp: linkUp,
		Speed: portSpeeds[data.Speed[i]], Negotiated: portSpeeds[negotiated],
		FlowControl: flow[data.Flow[i]], ActiveFlow: flow[data.ActiveFlow[i]],
	}
}

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	data, err := d.ports(ctx)
	if err != nil {
		return nil, err
	}
	return data.linkAggregation(), nil
}

// LinkAggregationWithPortStatus reads both views from one validated port page.
func (d *device) LinkAggregationWithPortStatus(ctx context.Context) ([]switches.LAG, []switches.PortStatus, error) {
	data, err := d.ports(ctx)
	if err != nil {
		return nil, nil, err
	}
	return data.linkAggregation(), data.portStatus(), nil
}

func (data portSettings) linkAggregation() []switches.LAG {
	var members [lagCount + 1][]string
	for i, id := range data.LAG[:portCount] {
		if id != 0 {
			members[id] = append(members[id], strconv.Itoa(i+1))
		}
	}
	lags := make([]switches.LAG, 0, lagCount)
	for id, ports := range members {
		if len(ports) != 0 {
			lags = append(lags, switches.LAG{ID: strconv.Itoa(id), Mode: string(switches.LAGModeStatic), Members: ports})
		}
	}
	return lags
}
