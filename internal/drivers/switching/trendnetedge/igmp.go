package trendnetedge

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const igmpGroupsScript = "/DS/IgsGroup.js"

func (d *device) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	global, err := d.readIGMPConfig(ctx)
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	return switches.MulticastSnoopingConfig{Global: global, VLANs: []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true}, nil
}

func (d *device) readIGMPConfig(ctx context.Context) (switches.MulticastSnoopingGlobal, error) {
	data, err := d.script(ctx, "/DS/IGMP.js")
	if err != nil {
		return switches.MulticastSnoopingGlobal{}, err
	}
	enabled, err := data.number("ds_IGMPSEn", 0, 1)
	return switches.MulticastSnoopingGlobal{Enabled: enabled == 1}, err
}

func (d *device) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	global, err := d.readIGMPConfig(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	groups, err := d.readIGMPGroups(ctx)
	if err != nil {
		return switches.IGMPStatus{}, err
	}
	return switches.IGMPStatus{Enabled: global.Enabled, Groups: groups}, nil
}

func (d *device) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.readIGMPGroups(ctx)
}

func (d *device) readIGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	data, err := d.script(ctx, igmpGroupsScript)
	if err != nil {
		return nil, err
	}
	var table []dataRow
	if data.decode("ds_igsGroup", &table) != nil || len(table) > 128 {
		return nil, invalidData("multicast group table")
	}
	groups := make([]switches.MulticastGroup, 0)
	if len(table) == 0 {
		return groups, nil
	}
	independent, err := d.independentVLANLearning(ctx, data)
	if err != nil {
		return nil, err
	}
	trunks, err := d.readTrunks(ctx, data)
	if err != nil {
		return nil, err
	}
	enabledTrunks := trunks.enabledMasks()
	seen := make(map[switches.MulticastGroup]bool)
	for _, row := range table {
		var vlan, mask int
		var text string
		if !row.decode(&vlan, &text, &mask) || mask < 0 || mask >= 1<<d.ports {
			return nil, invalidData("multicast group row")
		}
		address, err := netip.ParseAddr(text)
		if err != nil || !address.Is4() || !address.IsMulticast() {
			return nil, invalidData("multicast group address")
		}
		if independent {
			if !validVID(vlan) {
				return nil, invalidData("multicast group VLAN")
			}
		} else {
			vlan = 0
		}
		for _, port := range d.multicastMemberPorts(mask, enabledTrunks) {
			member := switches.MulticastGroup{Address: address.String(), Port: port, VLAN: vlan}
			if !seen[member] {
				groups = append(groups, member)
				seen[member] = true
			}
		}
	}
	return groups, nil
}

func (d *device) multicastMemberPorts(mask int, trunkMasks []string) []string {
	var logical []string
	physicalMask := mask
	// The stock UI prints a trunk once if any of its configured members
	// are present in the group mask. Only ungrouped bits are physical rows.
	for slot, trunkMask := range trunkMasks {
		grouped := 0
		for port, bit := range trunkMask {
			if bit == '1' {
				grouped |= 1 << port
			}
		}
		if mask&grouped != 0 {
			logical = append(logical, trunkID(slot))
			physicalMask &^= grouped
		}
	}
	var physical []string
	for port := range d.ports {
		if physicalMask&(1<<port) != 0 {
			physical = append(physical, strconv.Itoa(port+1))
		}
	}
	return append(physical, logical...)
}

func (d *device) independentVLANLearning(ctx context.Context, data dataScript) (bool, error) {
	mode := data
	var err error
	if mode["ds_QVEnable"] == nil {
		mode, err = d.script(ctx, vlanScript)
		if err != nil {
			return false, err
		}
	}
	dot1q, err := mode.number("ds_QVEnable", 0, 1)
	if err != nil || dot1q == 0 {
		return false, err
	}
	asymmetric, err := d.flag(ctx, mode, "ds_AsyVlanEn", "/DS/AsyVlan.js")
	return !asymmetric, err
}

func (d *device) UpdateIGMP(ctx context.Context, intent switches.MulticastSnoopingIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Global == nil || intent.Global.ReportSuppression != nil || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	before, err := d.readIGMPConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Global.Expected != nil && *intent.Global.Expected != before {
		return switches.Result{}, fmt.Errorf("%w: EdgeSmart IGMP configuration changed", switches.ErrConflict)
	}
	desired := switches.MulticastSnoopingGlobal{Enabled: *intent.Global.Enabled}
	result := switches.Result{Changed: desired != before, Before: before, After: desired}
	if !result.Changed {
		return result, nil
	}
	baseline, err := d.readProtectedIGMPState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	fresh, err := d.readProtectedIGMPState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	current, err := d.readIGMPConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if current != before || !baseline.sameConfig(fresh) || !slices.Equal(baseline.ports, fresh.ports) {
		return switches.Result{}, fmt.Errorf("%w: EdgeSmart IGMP or protected switch state changed before apply", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	value := "0"
	if desired.Enabled {
		value = "1"
	}
	if _, err := d.request(ctx, http.MethodPost, "/cgi/IGMPSNState.cgi", url.Values{"IGS": {value}}); err != nil {
		return switches.Result{}, uncertain(err)
	}
	if err := d.checkIdentity(ctx); err != nil {
		return switches.Result{}, uncertain(err)
	}
	actual, err := d.readIGMPConfig(ctx)
	if err != nil {
		return switches.Result{}, uncertain(err)
	}
	state, err := d.readProtectedIGMPState(ctx)
	if err != nil {
		return switches.Result{}, uncertain(err)
	}
	if actual != desired || !fresh.sameConfig(state) || !slices.Equal(fresh.ports, state.ports) {
		return switches.Result{}, uncertain(fmt.Errorf("native readback did not match the EdgeSmart IGMP change"))
	}
	result.After = actual
	return result, nil
}

func (d *device) readProtectedIGMPState(ctx context.Context) (writeState, error) {
	state, err := d.readWriteState(ctx)
	if err != nil {
		return writeState{}, err
	}
	for _, mask := range state.trunks.enabledMasks() {
		if strings.Contains(mask, "1") {
			return writeState{}, fmt.Errorf("%w: EdgeSmart IGMP change requires no configured trunks", switches.ErrConflict)
		}
	}
	live := 0
	for _, port := range state.ports {
		switch port.link {
		case 0:
		case 2:
			live++
		default:
			return writeState{}, fmt.Errorf("%w: EdgeSmart physical link state is unknown", switches.ErrConflict)
		}
	}
	// With a single live port the switch can still be reached, while a
	// global snooping change cannot affect forwarding between live ports.
	if live > 1 {
		return writeState{}, fmt.Errorf("%w: EdgeSmart IGMP change allows at most one live physical port", switches.ErrConflict)
	}
	data, err := d.script(ctx, igmpGroupsScript)
	if err != nil {
		return writeState{}, err
	}
	for _, field := range []string{"ds_staticGrp", "ds_igsGroup"} {
		var rows []dataRow
		if err := data.decode(field, &rows); err != nil {
			return writeState{}, err
		}
		if len(rows) != 0 {
			return writeState{}, fmt.Errorf("%w: EdgeSmart IGMP change requires empty static and observed group tables", switches.ErrConflict)
		}
	}
	return state, nil
}
