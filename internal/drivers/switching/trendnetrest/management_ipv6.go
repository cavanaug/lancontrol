package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) ManagementIPv6(ctx context.Context) (switches.ManagementIPv6, error) {
	if !d.hasStockSystemReads() {
		return switches.ManagementIPv6{}, switches.ErrUnsupported
	}
	var reply struct {
		Config struct {
			Gateway   string `json:"ipv6Gateway"`
			Addresses []struct {
				VLAN   int    `json:"vlanID"`
				IP     string `json:"ipv6"`
				Prefix *int   `json:"prefixLen"`
				Method string `json:"method"`
			} `json:"mgmtIPv6Addr"`
		} `json:"mgmtIntfIPv6"`
	}
	if err := d.get(ctx, "/api/system/settings/mgmtinterface/ipv6/advanced", &reply); err != nil {
		return switches.ManagementIPv6{}, err
	}
	config := reply.Config
	if config.Addresses == nil {
		return switches.ManagementIPv6{}, errors.New("TRENDnet did not report management IPv6 addresses")
	}
	result := switches.ManagementIPv6{Addresses: make([]switches.ManagementIPv6Address, 0, len(config.Addresses))}
	if config.Gateway != "" {
		gateway, err := netip.ParseAddr(config.Gateway)
		if err != nil || !isManagementIPv6(gateway) {
			return switches.ManagementIPv6{}, errors.New("TRENDnet returned an invalid configured IPv6 gateway")
		}
		if !gateway.IsUnspecified() {
			result.ConfiguredGateway = gateway.String()
		}
	}
	for _, row := range config.Addresses {
		ip, err := netip.ParseAddr(row.IP)
		if err != nil || !isManagementIPv6(ip) || ip.IsUnspecified() ||
			row.VLAN < 1 || row.VLAN > 4094 || row.Prefix == nil || *row.Prefix < 0 || *row.Prefix > 128 {
			return switches.ManagementIPv6{}, errors.New("TRENDnet returned an invalid management IPv6 address row")
		}
		address := switches.ManagementIPv6Address{
			Interface: fmt.Sprintf("Vlan%d", row.VLAN),
			Address:   netip.PrefixFrom(ip, *row.Prefix).String(),
		}
		switch row.Method {
		case "Static":
			address.Origin = "static"
		case "Dynamic":
			address.Origin = "dynamic"
		}
		result.Addresses = append(result.Addresses, address)
	}
	return result, nil
}

func isManagementIPv6(address netip.Addr) bool {
	return address.Is6() && !address.Is4In6() && address.Zone() == "" && !address.IsMulticast()
}
