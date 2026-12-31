package trendnetedge

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	data, err := d.script(ctx, "/DS/Statistics.js")
	if err != nil {
		return nil, err
	}
	var table [][]*uint64
	if data.decode("ds_Statistics", &table) != nil || len(table) != d.ports {
		return nil, invalidData("statistics table")
	}
	rows := make([]switches.PortCounters, len(table))
	for i, row := range table {
		if len(row) != 4 || row[0] == nil || row[1] == nil || row[2] == nil || row[3] == nil {
			return nil, invalidData("statistics row")
		}
		// The statistics page indexes the row as TxOK, RxOK, TxErr, RxErr.
		rows[i] = switches.PortCounters{
			Port: strconv.Itoa(i + 1), TXGood: *row[0], RXGood: *row[1], TXBad: *row[2], RXBad: *row[3],
		}
	}
	return rows, nil
}

func (d *device) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	global, err := d.script(ctx, "/DS/STP.js")
	if err != nil {
		return switches.STPStatus{}, err
	}
	enabled, err := global.number("ds_STPEn", 0, 1)
	if err != nil {
		return switches.STPStatus{}, err
	}
	mode, err := global.number("ds_RSTPMode", 0, 1)
	if err != nil {
		return switches.STPStatus{}, err
	}
	status := switches.STPStatus{Enabled: enabled == 1, Version: [...]string{"STP", "RSTP"}[mode]}
	if status.Enabled {
		var root dataRow
		var rootID string
		var cost uint32
		var maxAge, forwardDelay, rootPort int
		if global.decode("ds_STPInfo", &root) != nil || !root.decode(&rootID, &cost, &maxAge, &forwardDelay, &rootPort) {
			return switches.STPStatus{}, invalidData("spanning-tree root")
		}
		priorityText, macText, _ := strings.Cut(rootID, ":")
		priority, priorityErr := strconv.ParseUint(priorityText, 10, 16)
		mac, macErr := net.ParseMAC(macText)
		if priorityErr != nil || macErr != nil || len(mac) != 6 || rootPort < 0 || rootPort > 255 {
			return switches.STPStatus{}, invalidData("spanning-tree root")
		}
		status.RootBridgeID = fmt.Sprintf("%04x.%x", priority, []byte(mac))
		status.RootPathCost = &cost
		// Only the mapping for physical port IDs is qualified.
		if rootPort > 0 && rootPort <= d.ports {
			status.RootPort = strconv.Itoa(rootPort)
		}
	}

	data, err := d.script(ctx, "/DS/STP_Port.js")
	if err != nil {
		return switches.STPStatus{}, err
	}
	states := [...]string{"Link down", "Disabled", "Blocking", "Learning", "Forwarding"}
	table, err := d.portStateTable(data, "ds_STPPtList", 2, len(states)-1)
	if err != nil {
		return switches.STPStatus{}, err
	}
	status.Ports = make([]switches.STPPort, len(table))
	for i, row := range table {
		status.Ports[i] = switches.STPPort{
			Port: strconv.Itoa(i + 1), State: states[*row[1]],
		}.WithTopologyKinds(status.Version)
	}
	return status, nil
}

func (d *device) portStateTable(data dataScript, field string, maxConfig, maxStatus int) ([][]*int, error) {
	var table [][]*int
	if data.decode(field, &table) != nil || len(table) != d.ports {
		return nil, invalidData(field)
	}
	for _, row := range table {
		if len(row) != 2 || row[0] == nil || row[1] == nil ||
			*row[0] < 0 || *row[0] > maxConfig || *row[1] < 0 || *row[1] > maxStatus {
			return nil, invalidData(field)
		}
	}
	return table, nil
}

func (d *device) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	data, err := d.script(ctx, "/DS/LBD.js")
	if err != nil {
		return switches.LoopDetectionConfig{}, err
	}
	enabled, err := data.number("ds_LBDEn", 0, 1)
	return switches.LoopDetectionConfig{Enabled: enabled == 1}, err
}

func (d *device) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	data, err := d.script(ctx, "/DS/LBD.js")
	if err != nil {
		return nil, err
	}
	return d.loopPorts(data)
}

func (d *device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	data, err := d.script(ctx, "/DS/LBD.js")
	if err != nil {
		return switches.LoopStatus{}, err
	}
	enabled, err := data.number("ds_LBDEn", 0, 1)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	interval, err := data.number("ds_LBDIntv", 0, 32767)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	recovery, err := data.number("ds_LBDRecv", 0, 1000000)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	rows, err := d.loopPorts(data)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	status := switches.LoopStatus{
		Mode: [...]string{"Disabled", "Enabled"}[enabled], Interval: strconv.Itoa(interval), Recovery: strconv.Itoa(recovery),
		Ports: make([]switches.LoopPortStatus, len(rows)),
	}
	for i, row := range rows {
		status.Ports[i] = switches.LoopPortStatus{Port: row.Port, State: row.Status}
	}
	return status, nil
}

func (d *device) loopPorts(data dataScript) ([]switches.LoopDetectionPortStatus, error) {
	table, err := d.portStateTable(data, "ds_LBDList", 1, 1)
	if err != nil {
		return nil, err
	}
	rows := make([]switches.LoopDetectionPortStatus, len(table))
	for i, row := range table {
		rows[i] = switches.LoopDetectionPortStatus{Port: strconv.Itoa(i + 1), Status: [...]string{"Normal", "Loop"}[*row[1]]}
	}
	return rows, nil
}
