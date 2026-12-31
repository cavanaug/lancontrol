package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type netifdIPv6Interface struct {
	Device   string          `json:"l3_device"`
	Up       bool            `json:"up"`
	IPv4     []netifdAddress `json:"ipv4-address"`
	IPv6     []netifdAddress `json:"ipv6-address"`
	Prefixes []struct {
		Mask  *int           `json:"mask"`
		Local *netifdAddress `json:"local-address"`
	} `json:"ipv6-prefix-assignment"`
	Routes []netifdRoute `json:"route"`
}

func (d *device) ManagementIPv6(ctx context.Context) (switches.ManagementIPv6, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	text, err := d.session.Command(ctx, "Read management IPv6", netifdDumpCommand)
	if err != nil {
		return switches.ManagementIPv6{}, err
	}
	return decodeManagementIPv6(text, d.localIP)
}

func decodeManagementIPv6(status string, local netip.Addr) (switches.ManagementIPv6, error) {
	var dump struct {
		Interfaces []netifdIPv6Interface `json:"interface"`
	}
	if err := json.Unmarshal([]byte(status), &dump); err != nil || dump.Interfaces == nil {
		return switches.ManagementIPv6{}, errors.New("invalid OpenWrt interface status")
	}
	zone := local.Zone()
	if local.Is6() && (!managementIPv6Host(local) || (local.IsLinkLocalUnicast() != (zone != ""))) {
		return switches.ManagementIPv6{}, fmt.Errorf("%w: unscoped or invalid OpenWrt SSH IPv6 address", switches.ErrUnsupported)
	}
	local = local.WithZone("")
	var matched *netifdIPv6Interface
	for i := range dump.Interfaces {
		iface := &dump.Interfaces[i]
		if !iface.Up || (zone != "" && zone != iface.Device) || !iface.ownsAddress(local) {
			continue
		}
		if matched != nil {
			return switches.ManagementIPv6{}, fmt.Errorf("%w: multiple OpenWrt interfaces match the SSH address", switches.ErrUnsupported)
		}
		matched = iface
	}
	if matched == nil || !interfaceName.MatchString(matched.Device) {
		return switches.ManagementIPv6{}, fmt.Errorf("%w: no active OpenWrt interface matches the SSH address", switches.ErrUnsupported)
	}
	return matched.managementIPv6(local)
}

func (iface netifdIPv6Interface) ipv6Addresses() []netifdAddress {
	addresses := slices.Clone(iface.IPv6)
	for _, prefix := range iface.Prefixes {
		if prefix.Local == nil {
			continue
		}
		// OpenWrt's network helpers include the local address of a delegated
		// prefix assignment, using the assignment mask as its subnet length.
		addresses = append(addresses, netifdAddress{Address: prefix.Local.Address, Mask: prefix.Mask})
	}
	return addresses
}

func (iface netifdIPv6Interface) ownsAddress(local netip.Addr) bool {
	addresses := iface.IPv4
	if local.Is6() {
		addresses = iface.ipv6Addresses()
	}
	for _, native := range addresses {
		addr, err := netip.ParseAddr(native.Address)
		if err == nil && addr == local {
			return true
		}
	}
	return false
}

func (iface netifdIPv6Interface) managementIPv6(local netip.Addr) (switches.ManagementIPv6, error) {
	out := switches.ManagementIPv6{Addresses: []switches.ManagementIPv6Address{}}
	masks := make(map[netip.Addr]int)
	for _, native := range iface.ipv6Addresses() {
		addr, err := netip.ParseAddr(native.Address)
		if err != nil || !managementIPv6Host(addr) || addr.Zone() != "" || native.Mask == nil ||
			*native.Mask < 0 || *native.Mask > 128 {
			return switches.ManagementIPv6{}, errors.New("invalid OpenWrt management IPv6 address or prefix length")
		}
		if mask, seen := masks[addr]; seen {
			if mask != *native.Mask {
				return switches.ManagementIPv6{}, fmt.Errorf("%w: conflicting prefixes for an OpenWrt management IPv6 address", switches.ErrUnsupported)
			}
			continue
		}
		masks[addr] = *native.Mask
		out.Addresses = append(out.Addresses, switches.ManagementIPv6Address{
			Interface: iface.Device, Address: netip.PrefixFrom(addr, *native.Mask).String(),
		})
	}
	gateway, err := iface.effectiveIPv6Gateway(local, masks)
	if err != nil {
		return switches.ManagementIPv6{}, err
	}
	out.EffectiveGateway = gateway
	return out, nil
}

func (iface netifdIPv6Interface) effectiveIPv6Gateway(local netip.Addr, addresses map[netip.Addr]int) (string, error) {
	var gateway string
	for _, route := range iface.Routes {
		target, _ := netip.ParseAddr(route.Target)
		if target != netip.IPv6Unspecified() || !route.mainUnicast() {
			continue
		}
		if route.Mask == nil || *route.Mask < 0 || *route.Mask > 128 {
			return "", errors.New("invalid OpenWrt IPv6 route prefix length")
		}
		if *route.Mask != 0 || route.NextHop == "" {
			continue
		}
		if route.Source != "" {
			source, err := netip.ParsePrefix(route.Source)
			if err != nil || !source.Addr().Is6() || source.Addr().Is4In6() {
				return "", errors.New("invalid OpenWrt IPv6 default route source")
			}
			applies := source.Contains(local)
			if local.Is4() {
				for addr := range addresses {
					if source.Contains(addr) {
						applies = true
						break
					}
				}
			}
			if !applies {
				continue
			}
		}
		nextHop, err := netip.ParseAddr(route.NextHop)
		if err == nil && nextHop == netip.IPv6Unspecified() {
			continue
		}
		if err != nil || !managementIPv6Host(nextHop) || nextHop.Zone() != "" {
			return "", errors.New("invalid OpenWrt management IPv6 gateway")
		}
		if gateway != "" && gateway != nextHop.String() {
			return "", fmt.Errorf("%w: multiple OpenWrt IPv6 gateways on the management interface", switches.ErrUnsupported)
		}
		gateway = nextHop.String()
	}
	return gateway, nil
}

func managementIPv6Host(addr netip.Addr) bool {
	return addr.Is6() && !addr.Is4In6() && (addr.IsGlobalUnicast() || addr.IsLinkLocalUnicast())
}
