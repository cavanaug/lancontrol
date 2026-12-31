package trendnetrest

import (
	"cmp"
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type nativeTrafficGroup struct {
	IP      string  `json:"groupIpAddr"`
	UpperIP string  `json:"groupIPAddr"`
	MAC     string  `json:"groupMacAddr"`
	Members *string `json:"groupMember"`
}

type nativeTrafficGroups struct {
	Mode  string `json:"mode"`
	VLANs []struct {
		ID     int                  `json:"vlanID"`
		Groups []nativeTrafficGroup `json:"groupList"`
	} `json:"vlan"`
}

func (d *device) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	return d.readTrafficGroups(ctx, trafficIGMP)
}

func (d *device) MLDGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	return d.readTrafficGroups(ctx, trafficMLD)
}

func (d *device) readTrafficGroups(ctx context.Context, protocol multicastProtocol) ([]switches.MulticastGroup, error) {
	if !d.hasStockLayer2Reads() {
		return nil, switches.ErrUnsupported
	}
	var reply struct {
		IGMP nativeTrafficGroups `json:"igmpConfs"`
		MLD  nativeTrafficGroups `json:"mldConfs"`
	}
	if err := d.get(ctx, protocol.path, &reply); err != nil {
		return nil, err
	}
	table := reply.IGMP
	if protocol == trafficMLD {
		table = reply.MLD
	}
	if (table.Mode != "MAC" && table.Mode != "IP") || table.VLANs == nil {
		return nil, errors.New("TRENDnet multicast group table is incomplete")
	}
	rows := make([]switches.MulticastGroup, 0)
	seenVLANs := make(map[int]bool, len(table.VLANs))
	for _, vlan := range table.VLANs {
		if !validVLAN(vlan.ID) || seenVLANs[vlan.ID] || vlan.Groups == nil {
			return nil, errors.New("TRENDnet multicast group table contains an invalid or duplicate VLAN")
		}
		seenVLANs[vlan.ID] = true
		seenGroups := make(map[string]bool, len(vlan.Groups))
		for _, group := range vlan.Groups {
			address := group.address(table.Mode, protocol == trafficIGMP)
			if address == "" || seenGroups[address] || group.Members == nil {
				return nil, errors.New("TRENDnet multicast group table contains invalid or duplicate group data")
			}
			seenGroups[address] = true
			ports, err := d.profile.vlanMembers(*group.Members, d.profile.portSet())
			if err != nil {
				return nil, err
			}
			for _, port := range ports {
				rows = append(rows, switches.MulticastGroup{VLAN: vlan.ID, Address: address, Port: port})
			}
		}
	}
	slices.SortFunc(rows, func(a, b switches.MulticastGroup) int {
		return cmp.Or(cmp.Compare(a.VLAN, b.VLAN), cmp.Compare(a.Address, b.Address),
			d.profile.portNumber(a.Port)-d.profile.portNumber(b.Port))
	})
	return rows, nil
}

func (g nativeTrafficGroup) address(mode string, ipv4 bool) string {
	if mode == "MAC" {
		raw := g.MAC
		if raw == "" && ipv4 {
			// The firmware ships an IGMP example with the MAC in groupIpAddr.
			raw = g.IP
		}
		mac, err := net.ParseMAC(raw)
		if err != nil || len(mac) != 6 || mac[0]&1 == 0 || mac.String() == "ff:ff:ff:ff:ff:ff" {
			return ""
		}
		return mac.String()
	}
	raw := g.IP
	if raw == "" {
		raw = g.UpperIP
	}
	ip, err := netip.ParseAddr(raw)
	if err != nil || !ip.IsMulticast() || ip.Is4() != ipv4 || ip.Zone() != "" {
		return ""
	}
	if g.UpperIP != "" {
		alias, err := netip.ParseAddr(g.UpperIP)
		if err != nil || alias != ip {
			return ""
		}
	}
	return ip.String()
}
