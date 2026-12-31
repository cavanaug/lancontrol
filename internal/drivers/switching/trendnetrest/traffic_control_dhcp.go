package trendnetrest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	trafficDHCP           = "/api/system/settings/dhcpsnp"
	trafficDHCPTrust      = trafficDHCP + "/trustports"
	trafficDHCPBindings   = trafficDHCP + "/bindingList"
	trafficDHCPBindingsV2 = trafficDHCP + "/staticBindList"
)

type nativeDHCPSnoopingVLAN struct {
	ID      int   `json:"vlanID"`
	Enabled *bool `json:"enable"`
}

type nativeDHCPSnoopingConfig struct {
	Enabled   *bool                    `json:"enable"`
	MACVerify *bool                    `json:"macVerify"`
	VLANs     []nativeDHCPSnoopingVLAN `json:"vlan,omitempty"`
}

type nativeDHCPTrustPort struct {
	Port  string `json:"portID"`
	State string `json:"State"`
}

func (d *device) DHCPSnoopingConfig(ctx context.Context) (switches.DHCPSnoopingConfig, error) {
	if !d.hasStockLayer2Reads() {
		return switches.DHCPSnoopingConfig{}, switches.ErrUnsupported
	}
	var reply struct {
		Config nativeDHCPSnoopingConfig `json:"dhcpsnpConfs"`
	}
	if err := d.get(ctx, trafficDHCP, &reply); err != nil {
		return switches.DHCPSnoopingConfig{}, err
	}
	raw := reply.Config
	if raw.Enabled == nil || raw.MACVerify == nil || raw.VLANs == nil {
		return switches.DHCPSnoopingConfig{}, errors.New("TRENDnet DHCP snooping configuration is incomplete")
	}
	cfg := switches.DHCPSnoopingConfig{
		Global: switches.DHCPSnoopingGlobal{Enabled: *raw.Enabled, MACVerify: *raw.MACVerify},
		VLANs:  make([]switches.DHCPSnoopingVLAN, 0, len(raw.VLANs)),
	}
	seen := make(map[int]bool, len(raw.VLANs))
	for _, row := range raw.VLANs {
		if !validVLAN(row.ID) || row.Enabled == nil || seen[row.ID] {
			return switches.DHCPSnoopingConfig{}, errors.New("TRENDnet DHCP snooping VLAN table contains an invalid or duplicate row")
		}
		seen[row.ID] = true
		cfg.VLANs = append(cfg.VLANs, switches.DHCPSnoopingVLAN{ID: row.ID, Enabled: *row.Enabled})
	}
	slices.SortFunc(cfg.VLANs, func(a, b switches.DHCPSnoopingVLAN) int { return a.ID - b.ID })
	ports, err := d.readDHCPTrustPorts(ctx)
	if err != nil {
		return switches.DHCPSnoopingConfig{}, err
	}
	cfg.Ports = ports
	return cfg, nil
}

func (d *device) readDHCPTrustPorts(ctx context.Context) ([]switches.DHCPSnoopingPort, error) {
	var reply struct {
		Ports []nativeDHCPTrustPort `json:"portStatus"`
	}
	if err := d.get(ctx, trafficDHCPTrust, &reply); err != nil {
		return nil, err
	}
	p := d.profile
	if len(reply.Ports) != p.physicalPorts+p.trunkPorts {
		return nil, errors.New("TRENDnet DHCP snooping trust table is incomplete")
	}
	ports := make([]switches.DHCPSnoopingPort, len(reply.Ports))
	for _, row := range reply.Ports {
		n := p.portNumber(row.Port)
		if n == 0 || ports[n-1].Port != "" || (row.State != "trusted" && row.State != "untrusted") {
			return nil, errors.New("TRENDnet DHCP snooping trust table contains an invalid or duplicate row")
		}
		ports[n-1] = switches.DHCPSnoopingPort{Port: row.Port, Trusted: row.State == "trusted"}
	}
	return ports, nil
}

type nativeDHCPBinding struct {
	VLAN int    `json:"vlanID"`
	MAC  string `json:"macAddr"`
	IP   string `json:"ipAddr"`
}

type nativeLearnedBinding struct {
	nativeDHCPBinding
	Port int `json:"portNo"`
}

func (d *device) DHCPSnoopingBindings(ctx context.Context) ([]switches.DHCPSnoopingBinding, error) {
	if !d.hasStockLayer2Reads() {
		return nil, switches.ErrUnsupported
	}
	rows, err := d.readDHCPLearnedBindings(ctx)
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, errors.New("TRENDnet DHCP snooping binding list is missing")
	}
	out := make([]switches.DHCPSnoopingBinding, 0, len(rows))
	seen := make(map[switches.DHCPSnoopingBinding]bool, len(rows))
	for _, row := range rows {
		ip, ipErr := netip.ParseAddr(row.IP)
		mac, macErr := net.ParseMAC(row.MAC)
		if !validVLAN(row.VLAN) || row.Port < 1 || row.Port > d.profile.physicalPorts ||
			ipErr != nil || !ip.Is4() || !ip.IsGlobalUnicast() ||
			macErr != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
			return nil, errors.New("TRENDnet DHCP snooping binding contains invalid VLAN, port, IP or MAC data")
		}
		binding := switches.DHCPSnoopingBinding{VLAN: row.VLAN, Port: strconv.Itoa(row.Port), MAC: mac.String(), IP: ip.String()}
		if seen[binding] {
			return nil, errors.New("TRENDnet DHCP snooping binding list contains a duplicate row")
		}
		seen[binding] = true
		out = append(out, binding)
	}
	slices.SortFunc(out, func(a, b switches.DHCPSnoopingBinding) int {
		return cmp.Or(cmp.Compare(a.VLAN, b.VLAN), d.profile.portNumber(a.Port)-d.profile.portNumber(b.Port),
			strings.Compare(a.MAC, b.MAC), strings.Compare(a.IP, b.IP))
	})
	return out, nil
}

func (d *device) readDHCPLearnedBindings(ctx context.Context) ([]nativeLearnedBinding, error) {
	if !d.profile.is7124Stock() {
		var reply struct {
			Bindings []nativeLearnedBinding `json:"dhcpsnpBindingList"`
		}
		err := d.get(ctx, trafficDHCPBindings, &reply)
		return reply.Bindings, err
	}
	// The 7124 browser reads both static and learned entries here. Only
	// learned DHCP entries belong to the public DHCP snooping resource.
	var reply struct {
		Bindings []struct {
			nativeDHCPBinding
			Port int    `json:"portId"`
			Type string `json:"bindingType"`
		} `json:"dhcpbindingList"`
	}
	if err := d.get(ctx, trafficDHCPBindingsV2, &reply); err != nil || reply.Bindings == nil {
		return nil, err
	}
	learned := make([]nativeLearnedBinding, 0, len(reply.Bindings))
	for _, row := range reply.Bindings {
		switch row.Type {
		case "DHCP":
			learned = append(learned, nativeLearnedBinding{nativeDHCPBinding: row.nativeDHCPBinding, Port: row.Port})
		case "STATIC":
		default:
			return nil, errors.New("TRENDnet DHCP snooping binding has an unknown type")
		}
	}
	return learned, nil
}

func (d *device) UpdateDHCPSnooping(ctx context.Context, intent switches.DHCPSnoopingIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	return applyTrafficEdit(ctx, d, apply, d.DHCPSnoopingConfig, func(before switches.DHCPSnoopingConfig) (trafficEdit[switches.DHCPSnoopingConfig], error) {
		switch {
		case intent.Global != nil:
			return planDHCPGlobal(before, *intent.Global)
		case intent.VLAN != nil:
			return planDHCPVLAN(before, *intent.VLAN)
		default:
			return planDHCPTrust(before, *intent.Port)
		}
	})
}

func planDHCPGlobal(before switches.DHCPSnoopingConfig, intent switches.DHCPSnoopingGlobalIntent) (trafficEdit[switches.DHCPSnoopingConfig], error) {
	edit := trafficEdit[switches.DHCPSnoopingConfig]{desired: before, path: trafficDHCP}
	after := before.Global
	applyTrafficField(&after.Enabled, intent.Enabled)
	applyTrafficField(&after.MACVerify, intent.MACVerify)
	result, err := trafficResult(before.Global, after, intent.Expected)
	if err != nil {
		return edit, err
	}
	edit.result, edit.desired.Global = result, after
	edit.payload = nativeDHCPSnoopingConfig{Enabled: &after.Enabled, MACVerify: &after.MACVerify}
	edit.check = func(state writeState) error {
		if !before.Global.Enabled && !after.Enabled {
			return nil
		}
		if !trafficVLANInventoryMatches(state, before.VLANs, func(v switches.DHCPSnoopingVLAN) int { return v.ID }) {
			return fmt.Errorf("%w: TRENDnet DHCP snooping and VLAN inventory views disagree", switches.ErrConflict)
		}
		for _, row := range before.VLANs {
			if row.Enabled {
				if err := checkDHCPVLAN(state, row.ID, after.Enabled, before.Ports); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return edit, nil
}

func planDHCPVLAN(before switches.DHCPSnoopingConfig, intent switches.DHCPSnoopingVLANIntent) (trafficEdit[switches.DHCPSnoopingConfig], error) {
	edit := trafficEdit[switches.DHCPSnoopingConfig]{desired: before, path: trafficDHCP}
	index := slices.IndexFunc(before.VLANs, func(row switches.DHCPSnoopingVLAN) bool { return row.ID == intent.ID })
	if index < 0 {
		return edit, switches.ErrNotFound
	}
	after := switches.DHCPSnoopingVLAN{ID: intent.ID, Enabled: *intent.Enabled}
	result, err := trafficResult(before.VLANs[index], after, intent.Expected)
	if err != nil {
		return edit, err
	}
	edit.result = result
	edit.desired.VLANs = slices.Clone(before.VLANs)
	edit.desired.VLANs[index] = after
	// The stock VLAN form replays both global bits with a one-row delta.
	edit.payload = nativeDHCPSnoopingConfig{
		Enabled: &before.Global.Enabled, MACVerify: &before.Global.MACVerify,
		VLANs: []nativeDHCPSnoopingVLAN{{ID: after.ID, Enabled: &after.Enabled}},
	}
	edit.check = func(state writeState) error {
		return checkDHCPVLAN(state, after.ID, before.Global.Enabled && after.Enabled, before.Ports)
	}
	return edit, nil
}

func planDHCPTrust(before switches.DHCPSnoopingConfig, intent switches.DHCPSnoopingPortIntent) (trafficEdit[switches.DHCPSnoopingConfig], error) {
	edit := trafficEdit[switches.DHCPSnoopingConfig]{desired: before, path: trafficDHCPTrust}
	index := slices.IndexFunc(before.Ports, func(row switches.DHCPSnoopingPort) bool { return row.Port == intent.Port })
	if index < 0 {
		return edit, switches.ErrNotFound
	}
	if strings.HasPrefix(intent.Port, "t") {
		return edit, fmt.Errorf("%w: TRENDnet DHCP trust writes require a physical port", switches.ErrUnsupported)
	}
	after := switches.DHCPSnoopingPort{Port: intent.Port, Trusted: *intent.Trusted}
	result, err := trafficResult(before.Ports[index], after, intent.Expected)
	if err != nil {
		return edit, err
	}
	edit.result = result
	edit.desired.Ports = slices.Clone(before.Ports)
	edit.desired.Ports[index] = after
	nativeState := "untrusted"
	if after.Trusted {
		nativeState = "trusted"
	}
	edit.payload = []nativeDHCPTrustPort{{Port: after.Port, State: nativeState}}
	edit.check = func(state writeState) error {
		if err := checkTrafficPorts(state, []string{after.Port}); err != nil {
			return err
		}
		if !before.Global.Enabled {
			return nil
		}
		if !trafficVLANInventoryMatches(state, before.VLANs, func(v switches.DHCPSnoopingVLAN) int { return v.ID }) {
			return fmt.Errorf("%w: TRENDnet DHCP snooping and VLAN inventory views disagree", switches.ErrConflict)
		}
		for _, row := range before.VLANs {
			vlan := state.vlans[row.ID]
			if !row.Enabled || !slices.Contains(vlan.Tagged, after.Port) && !slices.Contains(vlan.Untagged, after.Port) &&
				state.ports[after.Port].PVID != row.ID {
				continue
			}
			members, err := trafficVLANMembers(state, row.ID)
			if err != nil {
				return err
			}
			if err := state.checkPortMembership(members); err != nil {
				return err
			}
			if !hasDHCPTrustPath(state, members, edit.desired.Ports) {
				return fmt.Errorf("%w: DHCP snooping VLAN %d would have no trusted physical member", switches.ErrConflict, row.ID)
			}
		}
		return nil
	}
	return edit, nil
}

func checkDHCPVLAN(state writeState, id int, requiresTrust bool, trust []switches.DHCPSnoopingPort) error {
	members, err := trafficVLANMembers(state, id)
	if err != nil {
		return err
	}
	if err := checkTrafficPorts(state, members); err != nil {
		return err
	}
	if requiresTrust && !hasDHCPTrustPath(state, members, trust) {
		return fmt.Errorf("%w: DHCP snooping VLAN %d has no trusted physical member", switches.ErrConflict, id)
	}
	return nil
}

func hasDHCPTrustPath(state writeState, members []string, ports []switches.DHCPSnoopingPort) bool {
	for _, port := range ports {
		native, ok := state.ports[port.Port]
		if port.Trusted && ok && !state.blocked[port.Port] && state.portNumber(port.Port) <= state.physicalPorts &&
			native.Enabled != nil && *native.Enabled && slices.Contains(members, port.Port) {
			return true
		}
	}
	return false
}
