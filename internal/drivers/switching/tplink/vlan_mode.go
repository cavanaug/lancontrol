package tplink

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const allPhysicalPorts = (1 << portCount) - 1

type vlanModeState struct {
	config    writeState
	portBased bool
	groupIDs  []int
	groups    []uint
	mtu       bool
	mtuUplink int
}

func (d *device) readVLANModeState(ctx context.Context) (vlanModeState, error) {
	config, err := d.readWriteState(ctx)
	if err != nil {
		return vlanModeState{}, err
	}
	var portBased struct {
		Enabled *int   `json:"state"`
		Ports   int    `json:"portNum"`
		Count   *int   `json:"count"`
		IDs     []int  `json:"vids"`
		Groups  []uint `json:"mbrs"`
	}
	if err := d.readData(ctx, "/VlanPortBasicRpm.htm", "pvlan_ds", &portBased); err != nil {
		return vlanModeState{}, err
	}
	if !modeFlag(portBased.Enabled) || portBased.Ports != portCount || portBased.Count == nil ||
		portBased.IDs == nil || portBased.Groups == nil ||
		*portBased.Count != len(portBased.IDs) || len(portBased.IDs) != len(portBased.Groups) {
		return vlanModeState{}, errors.New("TP-Link Port Based VLAN state is incomplete")
	}
	var mtu struct {
		Enabled *int `json:"state"`
		Ports   int  `json:"portNum"`
		Uplink  int  `json:"uplinkPort"`
	}
	if err := d.readData(ctx, "/VlanMtuRpm.htm", "mtu_ds", &mtu); err != nil {
		return vlanModeState{}, err
	}
	if !modeFlag(mtu.Enabled) || mtu.Ports != portCount || mtu.Uplink < 1 || mtu.Uplink > portCount {
		return vlanModeState{}, errors.New("TP-Link MTU VLAN state is incomplete")
	}
	state := vlanModeState{
		config: config, portBased: *portBased.Enabled == 1, mtu: *mtu.Enabled == 1,
		groupIDs: portBased.IDs, groups: portBased.Groups, mtuUplink: mtu.Uplink,
	}
	if state.portBased && state.mtu || state.config.vlanEnabled && (state.portBased || state.mtu) {
		return vlanModeState{}, errors.New("TP-Link VLAN modes disagree")
	}
	return state, nil
}

func modeFlag(value *int) bool {
	return value != nil && (*value == 0 || *value == 1)
}

func (s vlanModeState) value() switches.VLANMode {
	mode := "none"
	var members uint
	switch {
	case s.config.vlanEnabled:
		mode = "802.1q"
		row := s.config.vlans[1]
		members = row.tagged | row.untagged
	case s.portBased:
		mode = "port-based"
		if i := slices.Index(s.groupIDs, 1); i >= 0 {
			members = s.groups[i]
		}
	case s.mtu:
		mode = "mtu"
	}
	pvids := make(map[string]int, len(s.config.pvids))
	for _, port := range s.config.pvids {
		pvids[port.Port] = port.PVID
	}
	return switches.VLANMode{Mode: mode, VLAN1Members: maskPorts(members), PVIDs: pvids}
}

func (s vlanModeState) flatPortBased() bool {
	if !s.portBased && len(s.groups) == 0 {
		return true
	}
	return len(s.groups) == 1 && s.groupIDs[0] == 1 && s.groups[0] == allPhysicalPorts
}

func (s vlanModeState) checkModeChange(enable bool) error {
	if s.mtu || s.mtuUplink != 1 {
		return fmt.Errorf("%w: TP-Link has an active or customized MTU VLAN configuration", switches.ErrConflict)
	}
	if !s.flatPortBased() || (enable && len(s.config.vlans) != 0) ||
		(!enable && (!s.defaultDot1Q() || s.config.vlans[1].name != "Default")) {
		return fmt.Errorf("%w: changing 802.1Q mode would replace existing TP-Link VLAN configuration", switches.ErrConflict)
	}
	up := 0
	for i, port := range s.config.pvids {
		speed := s.config.ports.Negotiated[i]
		if port.PVID != 1 || s.config.ports.LAG[i] != 0 || speed == autoSpeed || speed == unreportedSpeed {
			return fmt.Errorf("%w: TP-Link port %s has a non-default PVID, LAG membership, or unknown link state", switches.ErrConflict, port.Port)
		}
		if speed != 0 {
			up++
		}
	}
	if up > 1 {
		return fmt.Errorf("%w: changing 802.1Q mode could disrupt traffic between active TP-Link ports", switches.ErrConflict)
	}
	return nil
}

func (s vlanModeState) defaultDot1Q() bool {
	vlan := s.config.vlans[1]
	return len(s.config.vlans) == 1 && vlan.tagged == 0 && vlan.untagged == allPhysicalPorts
}

func (d *device) setDot1Q(ctx context.Context, enable, apply bool) (switches.Result, error) {
	before, err := d.readVLANModeState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Before: before.value(), After: before.value()}
	if before.config.vlanEnabled == enable {
		if !enable && (before.portBased || before.mtu) {
			return switches.Result{}, fmt.Errorf("%w: a different TP-Link VLAN mode is active", switches.ErrConflict)
		}
		return result, nil
	}
	if err := before.checkModeChange(enable); err != nil {
		return switches.Result{}, err
	}
	management, err := d.readVLANModeManagement(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	result.Changed = true
	expected := before.value()
	flag := "0"
	expected.Mode, expected.VLAN1Members = "none", maskPorts(0)
	if enable {
		flag = "1"
		expected.Mode, expected.VLAN1Members = "802.1q", maskPorts(allPhysicalPorts)
	}
	result.After = expected
	if !apply {
		return result, nil
	}
	fresh, err := d.readVLANModeState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !before.config.equalConfig(fresh.config) || before.portBased != fresh.portBased ||
		before.mtu != fresh.mtu || before.mtuUplink != fresh.mtuUplink ||
		!slices.Equal(before.groupIDs, fresh.groupIDs) || !slices.Equal(before.groups, fresh.groups) ||
		!slices.Equal(before.config.ports.Negotiated, fresh.config.ports.Negotiated) {
		return switches.Result{}, fmt.Errorf("%w: TP-Link VLAN mode changed during validation", switches.ErrConflict)
	}
	if err := fresh.checkModeChange(enable); err != nil {
		return switches.Result{}, err
	}
	currentManagement, err := d.readVLANModeManagement(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if currentManagement != management {
		return switches.Result{}, fmt.Errorf("%w: TP-Link management settings changed during validation", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}

	query := url.Values{"qvlan_en": {flag}, "qvlan_mode": {"Apply"}}
	_, writeErr := d.applyForm(ctx, "/qvlanSet.cgi", vlanPath, query, vlanGroup)
	actual, readErr := d.readVLANModeState(ctx)
	mac, identityErr := d.readIdentity(ctx)
	currentManagement, managementErr := d.readVLANModeManagement(ctx)
	want := before.config
	want.vlanEnabled = enable
	want.vlans = actual.config.vlans // Check the VLAN inventory separately; its default label can vary.
	if writeErr != nil || readErr != nil || identityErr != nil || mac != d.mac || managementErr != nil || currentManagement != management ||
		actual.portBased || actual.mtu || actual.mtuUplink != before.mtuUplink || !actual.flatPortBased() ||
		(enable && !actual.defaultDot1Q()) || (!enable && len(actual.config.vlans) != 0) ||
		!slices.Equal(fresh.config.ports.Negotiated, actual.config.ports.Negotiated) ||
		!want.equalConfig(actual.config) {
		return switches.Result{}, fmt.Errorf("%w: could not verify TP-Link 802.1Q mode, VLAN membership, PVIDs, links and management state", switches.ErrApplyUncertain)
	}
	result.After = actual.value()
	return result, nil
}

type vlanModeManagement struct {
	dhcp                   bool
	address, mask, gateway string
}

func (d *device) readVLANModeManagement(ctx context.Context) (vlanModeManagement, error) {
	var data struct {
		State   *int
		VLAN    *int     `json:"vlan"`
		Address []string `json:"ipStr"`
		Mask    []string `json:"netmaskStr"`
		Gateway []string `json:"gatewayStr"`
	}
	if err := d.readData(ctx, "/IpSettingRpm.htm", "ip_ds", &data); err != nil {
		return vlanModeManagement{}, err
	}
	if !modeFlag(data.State) || data.VLAN == nil || *data.VLAN != 1 ||
		len(data.Address) != 1 || len(data.Mask) != 1 || len(data.Gateway) != 1 {
		return vlanModeManagement{}, fmt.Errorf("%w: TP-Link default management VLAN or IPv4 settings could not be verified", switches.ErrConflict)
	}
	return vlanModeManagement{
		dhcp: *data.State == 1, address: data.Address[0], mask: data.Mask[0], gateway: data.Gateway[0],
	}, nil
}
