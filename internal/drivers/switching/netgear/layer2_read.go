package netgear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) LLDPLocal(ctx context.Context) (switches.LLDPLocal, error) {
	var reply struct {
		ChassisID string `json:"chassisId"`
		Name      string `json:"sysName"`
		Desc      string `json:"sysDescp"`
		Support   []struct {
			Capability string `json:"cap"`
		} `json:"supportCap"`
	}
	if err := d.get(ctx, "lldp_local", &reply); err != nil {
		return switches.LLDPLocal{}, err
	}
	if strings.TrimSpace(reply.ChassisID) == "" {
		return switches.LLDPLocal{}, errors.New("NETGEAR LLDP local chassis ID is missing")
	}
	out := switches.LLDPLocal{ChassisID: reply.ChassisID, SystemName: reply.Name, SystemDescription: reply.Desc}
	for _, row := range reply.Support {
		if strings.TrimSpace(row.Capability) == "" || slices.Contains(out.SupportedCapabilities, row.Capability) {
			return switches.LLDPLocal{}, errors.New("invalid or duplicate NETGEAR LLDP local capability")
		}
		out.SupportedCapabilities = append(out.SupportedCapabilities, row.Capability)
	}
	return out, nil
}

type stpConfiguration struct {
	Enabled  *bool  `json:"state"`
	Mode     string `json:"operMode"`
	Hold     *int   `json:"holdTime"`
	Name     *string
	Revision *int
}

func (d *device) stpConfiguration(ctx context.Context) (stpConfiguration, error) {
	var global stpConfiguration
	if err := d.get(ctx, "stp_conf", &global); err != nil {
		return stpConfiguration{}, err
	}
	global.Mode = strings.ToLower(global.Mode)
	if global.Enabled == nil || (global.Mode != "stp" && global.Mode != "rstp" && global.Mode != "mstp") {
		return stpConfiguration{}, errors.New("invalid NETGEAR configured spanning tree mode")
	}
	return global, nil
}

func (d *device) RSTPConfig(ctx context.Context) (switches.RSTPConfig, error) {
	global, err := d.stpConfiguration(ctx)
	if err != nil {
		return switches.RSTPConfig{}, err
	}
	if global.Hold == nil || *global.Hold <= 0 {
		return switches.RSTPConfig{}, errors.New("invalid NETGEAR spanning tree transmit hold count")
	}
	var cst struct {
		Priority *int `json:"pri"`
		Hello    *int `json:"helloTime"`
		MaxAge   *int `json:"maxAge"`
		Forward  *int `json:"fwdDelay"`
	}
	if err := d.get(ctx, "stp_cst", &cst); err != nil {
		return switches.RSTPConfig{}, err
	}
	if !enumValue(cst.Priority, 65536) || cst.Hello == nil || *cst.Hello <= 0 ||
		cst.MaxAge == nil || *cst.MaxAge <= 0 || cst.Forward == nil || *cst.Forward <= 0 {
		return switches.RSTPConfig{}, errors.New("invalid NETGEAR configured spanning tree priority or timers")
	}
	// The stock CGI fills holdTime from the Tx Hold Count getter.
	return switches.RSTPConfig{
		Enabled: *global.Enabled, Protocol: global.Mode, Priority: *cst.Priority, TransmitHoldCount: *global.Hold,
		HelloTimeSeconds: *cst.Hello, MaxAgeSeconds: *cst.MaxAge, ForwardDelaySeconds: *cst.Forward,
	}, nil
}

func (d *device) MSTP(ctx context.Context) (switches.MSTP, error) {
	global, err := d.stpConfiguration(ctx)
	if err != nil {
		return switches.MSTP{}, err
	}
	out := switches.MSTP{Enabled: *global.Enabled, Protocol: global.Mode, Instances: []switches.MSTPInstance{}}
	if global.Mode != "mstp" {
		return out, nil
	}
	region := switches.MSTPRegionIntent{Name: global.Name, Revision: global.Revision}
	if region.Name == nil || region.Revision == nil || region.Validate() != nil {
		return switches.MSTP{}, errors.New("invalid NETGEAR MSTP region configuration")
	}
	var reply struct {
		Instances []struct {
			ID       *int    `json:"msti"`
			Priority *int    `json:"pri"`
			VLANs    *string `json:"vlans"`
		} `json:"mstis"`
	}
	if err := d.get(ctx, "stp_mst", &reply); err != nil {
		return switches.MSTP{}, err
	}
	out.Region = &switches.MSTPRegion{Name: *region.Name, Revision: *region.Revision}
	var slots [16]bool
	var knownVLAN [4095]bool
	for _, row := range reply.Instances {
		if !enumValue(row.ID, len(slots)) || slots[*row.ID] || row.VLANs == nil ||
			!enumValue(row.Priority, 61441) || *row.Priority%4096 != 0 {
			return switches.MSTP{}, errors.New("invalid or duplicate NETGEAR MSTP instance")
		}
		slots[*row.ID] = true
		vids, err := vlanIDs(*row.VLANs)
		if err != nil {
			return switches.MSTP{}, err
		}
		for _, vid := range vids {
			if knownVLAN[vid] {
				return switches.MSTP{}, errors.New("overlapping NETGEAR MSTP VLAN assignments")
			}
			knownVLAN[vid] = true
		}
		// Instance 0 is the stock CIST and cannot be edited or deleted.
		if *row.ID != 0 {
			if len(vids) == 0 {
				return switches.MSTP{}, errors.New("NETGEAR MSTP instance has no assigned VLANs")
			}
			out.Instances = append(out.Instances, switches.MSTPInstance{ID: *row.ID, VLANs: vids, Priority: *row.Priority})
		}
	}
	if !slots[0] {
		return switches.MSTP{}, errors.New("NETGEAR MSTP instance table is missing its CIST")
	}
	slices.SortFunc(out.Instances, func(a, b switches.MSTPInstance) int { return a.ID - b.ID })
	return out, nil
}

func (d *device) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	var reply struct{ Status json.RawMessage }
	if err := d.get(ctx, "mcast_igsTb", &reply); err != nil {
		return nil, err
	}
	var rows []struct {
		Address string  `json:"addr"`
		VLAN    int     `json:"vlanId"`
		Ports   *string `json:"intf"`
	}
	// The stock CGI returns a present null status for an empty table.
	if len(reply.Status) == 0 || json.Unmarshal(reply.Status, &rows) != nil {
		return nil, errors.New("NETGEAR IGMP membership table is missing or invalid")
	}
	out := make([]switches.MulticastGroup, 0, len(rows))
	seen := make(map[switches.MulticastGroup]bool)
	for _, row := range rows {
		mac, err := net.ParseMAC(row.Address)
		if err != nil || len(mac) != 6 || mac[0]&1 == 0 || !validVID(row.VLAN) || row.Ports == nil {
			return nil, errors.New("invalid NETGEAR IGMP membership row")
		}
		ports, err := d.membersByName(*row.Ports)
		if err != nil {
			return nil, fmt.Errorf("invalid NETGEAR IGMP group interfaces: %w", err)
		}
		address := mac.String()
		for _, port := range d.portLabels {
			if !ports[port] {
				continue
			}
			group := switches.MulticastGroup{Address: address, VLAN: row.VLAN, Port: port}
			if seen[group] {
				return nil, errors.New("duplicate NETGEAR IGMP membership")
			}
			seen[group] = true
			out = append(out, group)
		}
	}
	return out, nil
}

func (d *device) IGMPFastLeave(ctx context.Context) ([]switches.MulticastFastLeave, error) {
	var reply struct {
		Ports []struct {
			Enabled *int `json:"fastLv"`
		}
	}
	if err := d.get(ctx, "mcast_igsIntf", &reply); err != nil {
		return nil, err
	}
	if len(reply.Ports) != len(d.portLabels) {
		return nil, errors.New("NETGEAR IGMP fast-leave table has an unexpected interface layout")
	}
	ports := make([]switches.MulticastFastLeave, d.profile.ports)
	for i, row := range reply.Ports[:d.profile.ports] {
		if !enumValue(row.Enabled, 2) {
			return nil, errors.New("NETGEAR IGMP fast-leave state is missing or invalid")
		}
		ports[i] = switches.MulticastFastLeave{Port: d.portLabels[i], Enabled: *row.Enabled == 1}
	}
	return ports, nil
}
