package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/cavanaug/switchctl/internal/switches"
)

type netifdInterface struct {
	Device    string `json:"l3_device"`
	Protocol  string `json:"proto"`
	Up        bool   `json:"up"`
	Addresses []struct {
		Address string `json:"address"`
		Mask    *int   `json:"mask"`
	} `json:"ipv4-address"`
	Routes []struct {
		Target  string `json:"target"`
		Mask    *int   `json:"mask"`
		NextHop string `json:"nexthop"`
		Source  string `json:"source"`
		Table   uint32 `json:"table"`
		Type    uint32 `json:"type"`
	} `json:"route"`
	DNS []string `json:"dns-server"`
}

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	text, err := d.read(ctx, "management IPv4", "ubus call network.interface dump")
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	return decodeManagementIPv4(text, d.localIP)
}

func decodeManagementIPv4(status string, local netip.Addr) (switches.ManagementIPv4, error) {
	localAddress := local.String()
	var dump struct {
		Interfaces []netifdInterface `json:"interface"`
	}
	if err := json.Unmarshal([]byte(status), &dump); err != nil || dump.Interfaces == nil {
		return switches.ManagementIPv4{}, errors.New("invalid OpenWrt interface status")
	}
	var matched *netifdInterface
	var address netip.Prefix
	for i := range dump.Interfaces {
		row := &dump.Interfaces[i]
		if !row.Up {
			continue
		}
		for _, addr := range row.Addresses {
			if addr.Address != localAddress {
				continue
			}
			if matched != nil {
				return switches.ManagementIPv4{}, fmt.Errorf("%w: multiple OpenWrt interface entries match the SSH address", switches.ErrUnsupported)
			}
			if addr.Mask == nil || *addr.Mask < 0 || *addr.Mask > 32 {
				return switches.ManagementIPv4{}, errors.New("invalid OpenWrt management prefix length")
			}
			matched = row
			address = netip.PrefixFrom(local, *addr.Mask)
		}
	}
	if matched == nil || !interfaceName.MatchString(matched.Device) {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: no active OpenWrt interface matches the SSH address", switches.ErrUnsupported)
	}
	return matched.managementIPv4(address)
}

func (iface netifdInterface) managementIPv4(address netip.Prefix) (switches.ManagementIPv4, error) {
	if iface.Protocol != switches.IPv4DHCP && iface.Protocol != switches.IPv4Static {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: OpenWrt management interface is neither static nor DHCP", switches.ErrUnsupported)
	}
	network := &switches.IPv4Network{Address: address.String()}
	const mainTable = 254 // Linux RT_TABLE_MAIN
	const unicast = 1     // Linux RTN_UNICAST
	for _, route := range iface.Routes {
		if route.Target != "0.0.0.0" || route.Mask == nil || *route.Mask != 0 || route.NextHop == "" || route.NextHop == "0.0.0.0" ||
			(route.Table != 0 && route.Table != mainTable) || (route.Type != 0 && route.Type != unicast) {
			continue
		}
		if route.Source != "" {
			source, err := netip.ParsePrefix(route.Source)
			if err != nil || !source.Addr().Is4() {
				return switches.ManagementIPv4{}, errors.New("invalid OpenWrt IPv4 default route source")
			}
			if !source.Contains(address.Addr()) {
				continue
			}
		}
		if !switches.IPv4Host(route.NextHop) {
			return switches.ManagementIPv4{}, errors.New("invalid OpenWrt management IPv4 gateway")
		}
		if network.Gateway != "" && network.Gateway != route.NextHop {
			return switches.ManagementIPv4{}, fmt.Errorf("%w: multiple OpenWrt IPv4 gateways on the management interface", switches.ErrUnsupported)
		}
		network.Gateway = route.NextHop
	}
	servers := []string{}
	for _, server := range iface.DNS {
		if switches.IPv4Host(server) && !slices.Contains(servers, server) {
			servers = append(servers, server)
		}
	}
	return switches.ManagementIPv4{
		Interface: iface.Device, Mode: iface.Protocol, Effective: network,
		NameServers: servers, DNSEnabled: len(servers) != 0,
	}, nil
}
