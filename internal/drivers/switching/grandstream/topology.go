package grandstream

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type nativeLAGRow struct {
	ID       int    `json:"id"`
	State    *int   `json:"state"`
	Active   string `json:"active"`
	Inactive string `json:"inactive"`
	Descr    string `json:"descr"`
	Link     int    `json:"link"`
	Speed    int    `json:"speed"`
	ANEn     int    `json:"ANEn"`
	FlowCtl  int    `json:"flowCtl"`
}

func (d *device) readLAGs(ctx context.Context) ([]nativeLAGRow, error) {
	var reply struct {
		List []nativeLAGRow `json:"list"`
	}
	if err := d.getJSON(ctx, "get_lag_list", nil, &reply); err != nil {
		return nil, err
	}
	if len(reply.List) != d.profile.lagSlots {
		return nil, errors.New("Grandstream LAG table does not match expected slot count")
	}
	rows := make([]nativeLAGRow, d.profile.lagSlots)
	seen := make([]bool, d.profile.lagSlots+1)
	for _, row := range reply.List {
		if row.ID < 1 || row.ID > d.profile.lagSlots || seen[row.ID] || row.State == nil {
			return nil, errors.New("Grandstream LAG table contains an invalid or duplicate slot")
		}
		seen[row.ID] = true
		rows[row.ID-1] = row
	}
	return rows, nil
}

func (d *device) decodeLAGMembers(row nativeLAGRow) (members, active []string, err error) {
	active, err = d.profile.decodePortMap(row.Active)
	if err != nil {
		return nil, nil, err
	}
	inactive, err := d.profile.decodePortMap(row.Inactive)
	if err != nil {
		return nil, nil, err
	}
	combined := make([]string, 0, len(active)+len(inactive))
	combined = append(combined, active...)
	for _, p := range inactive {
		if !slices.Contains(combined, p) {
			combined = append(combined, p)
		}
	}
	slices.SortFunc(combined, func(a, b string) int {
		na, _ := strconv.Atoi(a)
		nb, _ := strconv.Atoi(b)
		return na - nb
	})
	return combined, active, nil
}

var lagTableSnapshot = readsnapshot.NewKey[[]nativeLAGRow]("lag-table", "topology")

func (d *device) displayLAGs(ctx context.Context) ([]nativeLAGRow, error) {
	return readsnapshot.Get(ctx, &d.snapshots, lagTableSnapshot, 0, d.readLAGs)
}

func (d *device) LinkAggregation(ctx context.Context) ([]switches.LAG, error) {
	rows, err := d.displayLAGs(ctx)
	if err != nil {
		return nil, err
	}
	groups := make([]switches.LAG, 0)
	for _, row := range rows {
		members, active, err := d.decodeLAGMembers(row)
		if err != nil {
			return nil, err
		}
		if len(members) == 0 {
			continue
		}
		groups = append(groups, switches.LAG{
			ID:            "LAG" + strconv.Itoa(row.ID),
			Name:          row.Descr,
			Mode:          string(switches.LAGModeStatic),
			Members:       members,
			ActiveMembers: active,
			ChannelGroup:  row.ID,
		})
	}
	return groups, nil
}

func (d *device) ConfiguredLAGs(ctx context.Context) ([]switches.LAG, error) {
	return d.LinkAggregation(ctx)
}

func (d *device) LinkAggregationConfig(ctx context.Context) (switches.LinkAggregationConfig, error) {
	rows, err := d.displayLAGs(ctx)
	if err != nil {
		return switches.LinkAggregationConfig{}, err
	}
	slots := make([]switches.LAGSlot, len(rows))
	for i, row := range rows {
		members, _, err := d.decodeLAGMembers(row)
		if err != nil {
			return switches.LinkAggregationConfig{}, err
		}
		mode := switches.LAGModeDisabled
		if len(members) > 0 {
			mode = switches.LAGModeStatic
		}
		slots[i] = switches.LAGSlot{
			ID:      "LAG" + strconv.Itoa(row.ID),
			Mode:    mode,
			Members: members,
		}
	}
	return switches.LinkAggregationConfig{
		Slots:    slots,
		PortLACP: []switches.LACPPortConfig{},
	}, nil
}

func (d *device) parseLAGSlotID(id string) (int, bool) {
	raw := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(id)), "LAG")
	n, err := strconv.Atoi(raw)
	return n, err == nil && n >= 1 && n <= d.profile.lagSlots && ("LAG"+strconv.Itoa(n) == strings.ToUpper(strings.TrimSpace(id)))
}

func (d *device) MutateLAG(ctx context.Context, intent switches.LAGIntent, apply bool) (switches.Result, error) {
	ctx = readsnapshot.Bypass(ctx)
	if d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Mode != nil && *intent.Mode == switches.LAGModeLACP {
		return switches.Result{}, fmt.Errorf("%w: Grandstream GWN7721P supports static LAG only", switches.ErrUnsupported)
	}
	slotID, ok := d.parseLAGSlotID(intent.ID)
	if !ok {
		return switches.Result{}, switches.ErrNotFound
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	state, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	cfg, err := d.LinkAggregationConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	rows, err := d.readLAGs(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	before := cfg.Slots[slotID-1]
	if intent.Expected != nil {
		if before.ID != intent.Expected.ID || before.Mode != intent.Expected.Mode || !slices.Equal(before.Members, intent.Expected.Members) {
			return switches.Result{}, fmt.Errorf("%w: Grandstream %s configuration changed", switches.ErrConflict, before.ID)
		}
	}

	desired := before
	if intent.Mode != nil {
		desired.Mode = *intent.Mode
	}
	if intent.Members != nil {
		desired.Members = slices.Clone(*intent.Members)
	}
	if desired.Mode == switches.LAGModeDisabled || len(desired.Members) == 0 {
		desired.Mode = switches.LAGModeDisabled
		desired.Members = []string{}
	} else {
		if len(desired.Members) < 2 || len(desired.Members) > 8 {
			return switches.Result{}, fmt.Errorf("%w: Grandstream static LAG requires 2 to 8 member ports", switches.ErrInvalidRequest)
		}
		hexMap, err := d.profile.encodePortMap(desired.Members)
		if err != nil {
			return switches.Result{}, err
		}
		desired.Members, _ = d.profile.decodePortMap(hexMap)
		// All members must share the same media class (copper vs SFP+) and
		// must not belong to another LAG or include the sole active link.
		firstPID, _ := d.profile.parsePortID(desired.Members[0])
		mediaType := d.profile.expectedPortType(firstPID)
		for _, port := range desired.Members {
			pid, _ := d.profile.parsePortID(port)
			if d.profile.expectedPortType(pid) != mediaType {
				return switches.Result{}, fmt.Errorf("%w: Grandstream LAG cannot mix copper and SFP+ ports", switches.ErrInvalidRequest)
			}
			if state.soleActiveLink(pid) {
				return switches.Result{}, &switches.ConflictError{
					Reason:  switches.ConflictProtectedPort,
					Message: fmt.Sprintf("refusing to add sole active link port %s to %s", port, before.ID),
					Port:    port,
				}
			}
			for _, other := range cfg.Slots {
				if other.ID != before.ID && slices.Contains(other.Members, port) {
					return switches.Result{}, fmt.Errorf("%w: port %s already belongs to %s", switches.ErrConflict, port, other.ID)
				}
			}
		}
		desired.Mode = switches.LAGModeStatic
	}

	if before.Mode == desired.Mode && slices.Equal(before.Members, desired.Members) {
		return switches.Result{Changed: false, Before: before, After: before}, nil
	}
	if !apply {
		return switches.Result{Changed: true, Before: before, After: desired}, nil
	}

	var sendErr error
	if desired.Mode == switches.LAGModeDisabled {
		sendErr = d.postJSON(ctx, "reset_lag_list", map[string]int{"gid": slotID}, nil, true)
	} else {
		hexMap, _ := d.profile.encodePortMap(desired.Members)
		firstPID, _ := d.profile.parsePortID(desired.Members[0])
		speed := 3 // 2.5Gbps for copper ports
		if firstPID > d.profile.copperPorts {
			speed = 4 // 10Gbps for SFP+ ports
		}
		sendErr = d.postJSON(ctx, "edit_lag_list", map[string]any{
			"id":      slotID,
			"portMap": hexMap,
			"descr":   rows[slotID-1].Descr,
			"state":   1,
			"ANEn":    0,
			"speed":   speed,
			"flowCtl": rows[slotID-1].FlowCtl,
		}, nil, true)
	}
	actual, readErr := d.LinkAggregationConfig(ctx)
	if sendErr != nil || readErr != nil || len(actual.Slots) < slotID {
		return switches.Result{}, fmt.Errorf("%w: could not verify Grandstream %s change", switches.ErrApplyUncertain, before.ID)
	}
	got := actual.Slots[slotID-1]
	if got.Mode != desired.Mode || !slices.Equal(got.Members, desired.Members) {
		return switches.Result{}, fmt.Errorf("%w: Grandstream %s readback did not match intent", switches.ErrApplyUncertain, before.ID)
	}
	return switches.Result{Changed: true, Before: before, After: got}, nil
}

type nativeSTPGlobal struct {
	Enable       *int `json:"enable"`
	BPDUFwd      *int `json:"bpduFwd"`
	Mode         *int `json:"mode"`
	ForwardDelay *int `json:"forwardDelay"`
	MaxAge       *int `json:"maxAge"`
	HelloTime    *int `json:"HelloTime"`
	Priority     *int `json:"priority"`
	PathCost     *int `json:"pathCost"`
}

type nativeSTPPort struct {
	ID           int    `json:"id"`
	Enable       *int   `json:"enable"`
	Priority     int    `json:"priority"`
	PathCost     int    `json:"pathCost"`
	PathCostOper int    `json:"pathCostOper"`
	Edge         *int   `json:"edge"`
	EdgeOper     int    `json:"edgeOper"`
	P2P          *int   `json:"p2p"`
	P2POper      int    `json:"p2pOper"`
	Role         string `json:"role"`
	State        string `json:"state"`
}

func (d *device) readSTPGlobal(ctx context.Context) (nativeSTPGlobal, error) {
	var g nativeSTPGlobal
	if err := d.getJSON(ctx, "stp_global", nil, &g); err != nil {
		return nativeSTPGlobal{}, err
	}
	if g.Enable == nil || g.BPDUFwd == nil || g.Mode == nil ||
		g.ForwardDelay == nil || g.MaxAge == nil || g.HelloTime == nil || g.Priority == nil {
		return nativeSTPGlobal{}, errors.New("Grandstream STP global settings are incomplete")
	}
	return g, nil
}

func (d *device) readSTPPorts(ctx context.Context) ([]nativeSTPPort, error) {
	rows := make([]nativeSTPPort, d.profile.portCount)
	seen := make([]bool, d.profile.portCount+1)
	count := 0
	index := 0
	for range maxPages {
		var page struct {
			List   []nativeSTPPort `json:"list"`
			Remain int             `json:"remain"`
		}
		if err := d.getJSON(ctx, "stp_port", url.Values{"index": {strconv.Itoa(index)}}, &page); err != nil {
			return nil, err
		}
		for _, row := range page.List {
			if !d.profile.validPortNumber(row.ID) || seen[row.ID] || row.Enable == nil || row.Edge == nil || row.P2P == nil {
				return nil, errors.New("Grandstream STP port table is invalid or duplicate")
			}
			seen[row.ID] = true
			rows[row.ID-1] = row
			count++
		}
		if page.Remain <= 0 {
			break
		}
		if len(page.List) == 0 || page.List[len(page.List)-1].ID <= index {
			return nil, errors.New("Grandstream STP port pagination did not advance")
		}
		index = page.List[len(page.List)-1].ID
	}
	if count != d.profile.portCount {
		return nil, errors.New("Grandstream STP port table is incomplete")
	}
	return rows, nil
}

func stpProtocolName(mode int) string {
	if mode == 0 {
		return "stp"
	}
	return "rstp"
}

func stpP2PName(v int) (switches.RSTPPointToPoint, error) {
	switch v {
	case 0:
		return switches.RSTPPointToPointNo, nil
	case 1:
		return switches.RSTPPointToPointYes, nil
	case 2:
		return switches.RSTPPointToPointAuto, nil
	default:
		return "", fmt.Errorf("invalid Grandstream STP p2p value %d", v)
	}
}

func (d *device) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	g, err := d.readSTPGlobal(ctx)
	if err != nil {
		return switches.STPStatus{}, err
	}
	rows, err := d.readSTPPorts(ctx)
	if err != nil {
		return switches.STPStatus{}, err
	}
	protocol := stpProtocolName(*g.Mode)
	ports := make([]switches.STPPort, len(rows))
	for i, row := range rows {
		p2p, err := stpP2PName(*row.P2P)
		if err != nil {
			return switches.STPStatus{}, err
		}
		edge := "disabled"
		if *row.Edge != 0 {
			edge = "enabled"
		}
		cost := strconv.Itoa(row.PathCost)
		if row.PathCostOper > 0 {
			cost = strconv.Itoa(row.PathCostOper)
		}
		role := strings.TrimSpace(row.Role)
		var roleKind switches.STPPortRole
		switch strings.ToLower(role) {
		case "root port":
			roleKind = switches.STPPortRoleRoot
		case "designated port":
			roleKind = switches.STPPortRoleDesignated
		case "alternate port":
			roleKind = switches.STPPortRoleAlternate
		case "backup port":
			roleKind = switches.STPPortRoleBackup
		case "disabled port":
			roleKind = switches.STPPortRoleDisabled
		}
		ports[i] = switches.STPPort{
			Port:     strconv.Itoa(row.ID),
			State:    strings.TrimSpace(row.State),
			Role:     role,
			RoleKind: roleKind,
			PathCost: cost,
			Priority: strconv.Itoa(row.Priority),
			P2P:      string(p2p),
			Edge:     edge,
		}.WithTopologyKinds(protocol)
	}
	return switches.STPStatus{
		Enabled:  *g.Enable == 1,
		Version:  protocol,
		Priority: strconv.Itoa(*g.Priority),
		MaxAge:   strconv.Itoa(*g.MaxAge),
		Hello:    strconv.Itoa(*g.HelloTime),
		Forward:  strconv.Itoa(*g.ForwardDelay),
		Ports:    ports,
	}, nil
}

func (d *device) RSTPConfig(ctx context.Context) (switches.RSTPConfig, error) {
	g, err := d.readSTPGlobal(ctx)
	if err != nil {
		return switches.RSTPConfig{}, err
	}
	return switches.RSTPConfig{
		Enabled:             *g.Enable == 1,
		Protocol:            stpProtocolName(*g.Mode),
		Priority:            *g.Priority,
		ForwardDelaySeconds: *g.ForwardDelay,
		MaxAgeSeconds:       *g.MaxAge,
		HelloTimeSeconds:    *g.HelloTime,
	}, nil
}

func (d *device) RSTPPorts(ctx context.Context) ([]switches.RSTPPortConfig, error) {
	rows, err := d.readSTPPorts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]switches.RSTPPortConfig, len(rows))
	for i, row := range rows {
		p2p, err := stpP2PName(*row.P2P)
		if err != nil {
			return nil, err
		}
		enabled := *row.Enable == 1
		out[i] = switches.RSTPPortConfig{
			Port:         strconv.Itoa(row.ID),
			Enabled:      &enabled,
			Priority:     row.Priority,
			PathCost:     row.PathCost,
			Edge:         *row.Edge != 0,
			PointToPoint: p2p,
		}
	}
	return out, nil
}

func (d *device) BPDUPassthrough(ctx context.Context) ([]switches.BPDUPassthroughPort, error) {
	g, err := d.readSTPGlobal(ctx)
	if err != nil {
		return nil, err
	}
	enabled := *g.BPDUFwd == 1
	out := make([]switches.BPDUPassthroughPort, d.profile.portCount)
	for i := range d.profile.portCount {
		out[i] = switches.BPDUPassthroughPort{
			Port:    strconv.Itoa(i + 1),
			Enabled: enabled,
		}
	}
	return out, nil
}

func (d *device) LLDPConfig(ctx context.Context) (switches.LLDPConfig, error) {
	var cfg struct {
		Status      *int `json:"lldpStatus"`
		Interval    *int `json:"tlvAdvIntv"`
		HoldMulti   *int `json:"holdMulti"`
		ReinitDelay *int `json:"reinitDelay"`
		TransDelay  *int `json:"transDelay"`
	}
	if err := d.getJSON(ctx, "get_lldp_config", nil, &cfg); err != nil {
		return switches.LLDPConfig{}, err
	}
	if cfg.Status == nil || cfg.Interval == nil || cfg.HoldMulti == nil || cfg.ReinitDelay == nil || cfg.TransDelay == nil {
		return switches.LLDPConfig{}, errors.New("Grandstream LLDP configuration is incomplete")
	}
	return switches.LLDPConfig{
		Enabled:                      *cfg.Status == 1,
		AdvertisementIntervalSeconds: *cfg.Interval,
		HoldMultiplier:               *cfg.HoldMulti,
		ReinitDelaySeconds:           *cfg.ReinitDelay,
		TransmitDelaySeconds:         *cfg.TransDelay,
	}, nil
}

func (d *device) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	var reply struct {
		List []struct {
			LocalPort int    `json:"localPort"`
			ChassisID string `json:"chassisId"`
			PortID    string `json:"portId"`
			SysName   string `json:"sysName"`
			SysDesc   string `json:"sysDescp"`
		} `json:"list"`
	}
	if err := d.getJSON(ctx, "get_lldp_nei_info", nil, &reply); err != nil {
		return nil, err
	}
	out := make([]switches.Neighbor, 0, len(reply.List))
	for _, row := range reply.List {
		if !d.profile.validPortNumber(row.LocalPort) {
			return nil, errors.New("Grandstream LLDP neighbor reports an invalid local port")
		}
		out = append(out, switches.Neighbor{
			LocalPort:         strconv.Itoa(row.LocalPort),
			RemotePort:        strings.TrimSpace(row.PortID),
			ChassisID:         strings.TrimSpace(row.ChassisID),
			SystemName:        strings.TrimSpace(row.SysName),
			SystemDescription: strings.TrimSpace(row.SysDesc),
		})
	}
	return out, nil
}

type nativeLoopInfo struct {
	LoopEn    *int `json:"loopEn"`
	DataArray []struct {
		RunState int `json:"runState"`
		Status   int `json:"status"`
	} `json:"dataArray"`
}

func (d *device) readLoopInfo(ctx context.Context) (nativeLoopInfo, error) {
	var info nativeLoopInfo
	if err := d.getJSON(ctx, "get_loop_info", nil, &info); err != nil {
		return nativeLoopInfo{}, err
	}
	if info.LoopEn == nil || len(info.DataArray) != d.profile.portCount {
		return nativeLoopInfo{}, errors.New("Grandstream loop detection status is incomplete")
	}
	return info, nil
}

func loopPortState(status, runState int) string {
	if status != 0 {
		return "loop-detected"
	}
	switch runState {
	case 0:
		return "disabled"
	case 1:
		return "normal"
	case 2:
		return "idle"
	default:
		return "unknown"
	}
}

func (d *device) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	info, err := d.readLoopInfo(ctx)
	if err != nil {
		return switches.LoopStatus{}, err
	}
	mode := "disabled"
	if *info.LoopEn == 1 {
		mode = "enabled"
	}
	ports := make([]switches.LoopPortStatus, len(info.DataArray))
	for i, row := range info.DataArray {
		ports[i] = switches.LoopPortStatus{
			Port:  strconv.Itoa(i + 1),
			State: loopPortState(row.Status, row.RunState),
		}
	}
	return switches.LoopStatus{Mode: mode, Ports: ports}, nil
}

func (d *device) LoopDetectionConfig(ctx context.Context) (switches.LoopDetectionConfig, error) {
	info, err := d.readLoopInfo(ctx)
	if err != nil {
		return switches.LoopDetectionConfig{}, err
	}
	return switches.LoopDetectionConfig{Enabled: *info.LoopEn == 1}, nil
}

func (d *device) LoopDetectionPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	info, err := d.readLoopInfo(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]switches.LoopDetectionPortStatus, len(info.DataArray))
	for i, row := range info.DataArray {
		out[i] = switches.LoopDetectionPortStatus{
			Port:   strconv.Itoa(i + 1),
			Status: loopPortState(row.Status, row.RunState),
		}
	}
	return out, nil
}

func (d *device) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	var reply struct {
		List []struct {
			ID        int    `json:"id"`
			ObPort    int    `json:"obPort"`
			InPortMap string `json:"inPortMap"`
			EPortMap  string `json:"ePortMap"`
		} `json:"list"`
	}
	if err := d.getJSON(ctx, "get_mirror_info", nil, &reply); err != nil {
		return nil, err
	}
	out := make([]switches.MirrorSession, 0, len(reply.List))
	for _, row := range reply.List {
		if row.ID < 1 {
			return nil, errors.New("Grandstream mirror session has an invalid ID")
		}
		rx, err := d.profile.decodePortMap(row.InPortMap)
		if err != nil {
			return nil, err
		}
		tx, err := d.profile.decodePortMap(row.EPortMap)
		if err != nil {
			return nil, err
		}
		dest := ""
		if row.ObPort > 0 {
			if !d.profile.validPortNumber(row.ObPort) {
				return nil, errors.New("Grandstream mirror destination port is invalid")
			}
			dest = strconv.Itoa(row.ObPort)
		}
		enabled := dest != "" && (len(rx) > 0 || len(tx) > 0)
		out = append(out, switches.MirrorSession{
			ID:              row.ID,
			Enabled:         enabled,
			DestinationPort: dest,
			RXSourcePorts:   rx,
			TXSourcePorts:   tx,
		})
	}
	return out, nil
}

type nativeSnooping struct {
	IGMPEn     *int `json:"igmpEn"`
	ReportSuEn *int `json:"reportSuEn"`
	UMMoves    *int `json:"umMoves"`
	FastLeave  *int `json:"fastLeave"`
}

func (d *device) readSnooping(ctx context.Context) (nativeSnooping, error) {
	var s nativeSnooping
	if err := d.getJSON(ctx, "get_snooping_info", nil, &s); err != nil {
		return nativeSnooping{}, err
	}
	if s.IGMPEn == nil || s.ReportSuEn == nil {
		return nativeSnooping{}, errors.New("Grandstream IGMP snooping state is incomplete")
	}
	return s, nil
}

func (d *device) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	var reply struct {
		List []struct {
			Addr    string `json:"ipAddr"`
			MAC     string `json:"macAddr"`
			VID     int    `json:"vid"`
			PortMap string `json:"portMap"`
		} `json:"list"`
	}
	if err := d.getJSON(ctx, "get_l2mc_entry", url.Values{"pageSize": {"50"}, "page": {"1"}}, &reply); err != nil {
		return nil, err
	}
	groups := make([]switches.MulticastGroup, 0, len(reply.List))
	for _, row := range reply.List {
		addr := strings.TrimSpace(row.Addr)
		if addr == "" {
			addr = strings.TrimSpace(row.MAC)
		}
		if addr == "" {
			continue
		}
		ports, err := d.profile.decodePortMap(row.PortMap)
		if err != nil {
			return nil, err
		}
		for _, port := range ports {
			groups = append(groups, switches.MulticastGroup{
				Address: addr,
				Port:    port,
				VLAN:    row.VID,
			})
		}
	}
	return groups, nil
}

func (d *device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	s, err := d.readSnooping(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	groups, err := d.IGMPGroups(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	return switches.IGMPStatus{
		Enabled: *s.IGMPEn == 1,
		Groups:  groups,
	}, nil
}

func (d *device) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	s, err := d.readSnooping(ctx)
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	supp := *s.ReportSuEn
	return switches.MulticastSnoopingConfig{
		Global: switches.MulticastSnoopingGlobal{
			Enabled:           *s.IGMPEn == 1,
			ReportSuppression: &supp,
		},
		VLANs:            []switches.MulticastSnoopingVLAN{},
		VLANsUnavailable: true,
	}, nil
}

func (d *device) DHCPSnoopingConfig(ctx context.Context) (switches.DHCPSnoopingConfig, error) {
	var state struct {
		State *int `json:"state"`
	}
	if err := d.getJSON(ctx, "get_dhcp_snoop_state", nil, &state); err != nil {
		return switches.DHCPSnoopingConfig{}, err
	}
	if state.State == nil {
		return switches.DHCPSnoopingConfig{}, errors.New("Grandstream DHCP snooping state is missing")
	}
	var portsReply struct {
		List []struct {
			PortID int  `json:"portId"`
			Mode   *int `json:"mode"`
		} `json:"list"`
	}
	if err := d.getJSON(ctx, "get_dhcp_snoop_list", nil, &portsReply); err != nil {
		return switches.DHCPSnoopingConfig{}, err
	}
	if len(portsReply.List) != d.profile.portCount {
		return switches.DHCPSnoopingConfig{}, errors.New("Grandstream DHCP snooping port table is incomplete")
	}
	ports := make([]switches.DHCPSnoopingPort, d.profile.portCount)
	seen := make([]bool, d.profile.portCount+1)
	for _, row := range portsReply.List {
		if !d.profile.validPortNumber(row.PortID) || seen[row.PortID] || row.Mode == nil {
			return switches.DHCPSnoopingConfig{}, errors.New("Grandstream DHCP snooping port table is invalid")
		}
		seen[row.PortID] = true
		ports[row.PortID-1] = switches.DHCPSnoopingPort{
			Port:    strconv.Itoa(row.PortID),
			Trusted: *row.Mode == 1,
		}
	}
	return switches.DHCPSnoopingConfig{
		Global: switches.DHCPSnoopingGlobal{Enabled: *state.State == 1},
		VLANs:  []switches.DHCPSnoopingVLAN{},
		Ports:  ports,
	}, nil
}

func (d *device) StormControl(ctx context.Context) ([]switches.StormControl, error) {
	type stormRow struct {
		ID      int `json:"id"`
		En      int `json:"En"`
		BCState int `json:"BCState"`
		BCSpeed int `json:"BCSpeed"`
		MCState int `json:"MCState"`
		MCSpeed int `json:"MCSpeed"`
		UCState int `json:"UCState"`
		UCSpeed int `json:"UCSpeed"`
	}
	rows := make([]switches.StormControl, d.profile.portCount)
	seen := make([]bool, d.profile.portCount+1)
	count := 0
	index := 0
	unit := -1
	for range maxPages {
		var page struct {
			List   []stormRow `json:"list"`
			Remain int        `json:"remain"`
			Unit   *int       `json:"unit"`
		}
		if err := d.getJSON(ctx, "get_storm_ctrl_info", url.Values{"index": {strconv.Itoa(index)}}, &page); err != nil {
			return nil, err
		}
		if page.Unit != nil {
			unit = *page.Unit
		}
		for _, row := range page.List {
			if !d.profile.validPortNumber(row.ID) || seen[row.ID] {
				return nil, errors.New("Grandstream storm control table is invalid or duplicate")
			}
			// If global unit is pps (0) and any storm limiter is active, Kbps
			// cannot be represented losslessly. Disabled ports are 0 in either unit.
			var bc, mc, uc int
			if row.En == 1 {
				if unit == 0 && (row.BCState == 1 || row.MCState == 1 || row.UCState == 1) {
					return nil, fmt.Errorf("%w: Grandstream storm control is configured in pps rather than Kbps", switches.ErrUnsupported)
				}
				if row.BCState == 1 {
					bc = row.BCSpeed
				}
				if row.MCState == 1 {
					mc = row.MCSpeed
				}
				if row.UCState == 1 {
					uc = row.UCSpeed
				}
			}
			seen[row.ID] = true
			rows[row.ID-1] = switches.StormControl{
				Port:                 strconv.Itoa(row.ID),
				BroadcastKbps:        bc,
				UnknownMulticastKbps: mc,
				UnknownUnicastKbps:   uc,
			}
			count++
		}
		if page.Remain <= 0 {
			break
		}
		if len(page.List) == 0 || page.List[len(page.List)-1].ID <= index {
			return nil, errors.New("Grandstream storm control pagination did not advance")
		}
		index = page.List[len(page.List)-1].ID
	}
	if count != d.profile.portCount {
		return nil, errors.New("Grandstream storm control table is incomplete")
	}
	return rows, nil
}

func (d *device) PortQoS(ctx context.Context) ([]switches.PortQoS, error) {
	var reply struct {
		Mode *int `json:"mode"`
		List []struct {
			ID      int `json:"id"`
			PortVal int `json:"portval"`
		} `json:"list"`
	}
	if err := d.getJSON(ctx, "get_qos_info", nil, &reply); err != nil {
		return nil, err
	}
	if reply.Mode == nil || len(reply.List) != d.profile.portCount {
		return nil, errors.New("Grandstream QoS port table is incomplete")
	}
	trust := *reply.Mode != 0
	out := make([]switches.PortQoS, d.profile.portCount)
	seen := make([]bool, d.profile.portCount+1)
	for _, row := range reply.List {
		if !d.profile.validPortNumber(row.ID) || seen[row.ID] || row.PortVal < 0 || row.PortVal > 7 {
			return nil, errors.New("Grandstream QoS port table contains an invalid entry")
		}
		seen[row.ID] = true
		out[row.ID-1] = switches.PortQoS{
			Port:  strconv.Itoa(row.ID),
			COS:   row.PortVal,
			Trust: trust,
		}
	}
	return out, nil
}
