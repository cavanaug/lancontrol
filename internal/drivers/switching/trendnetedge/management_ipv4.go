package trendnetedge

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"

	"github.com/cavanaug/switchctl/internal/switches"
)

func (d *device) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.NameServers != nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.checkIdentity(ctx); err != nil {
		return switches.Result{}, err
	}
	before, retry, err := d.readManagementIPv4(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && !before.SameConfiguration(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: EdgeSmart management IPv4 settings changed", switches.ErrConflict)
	}
	after := intent.Candidate(before)
	if after.Mode == switches.IPv4Static {
		if err := validateStaticIPv4(*after.Configured); err != nil {
			return switches.Result{}, err
		}
	} else {
		if intent.Address != nil || intent.Gateway != nil {
			return switches.Result{}, fmt.Errorf("%w: static mode is required to change address or gateway", switches.ErrInvalidRequest)
		}
		if retry < 5 || retry > 120 {
			return switches.Result{}, fmt.Errorf("%w: EdgeSmart DHCP retry time must be between 5 and 120 seconds", switches.ErrConflict)
		}
	}
	return switches.Result{Changed: !before.SameConfiguration(after), Before: before, After: after}, nil
}

func validateStaticIPv4(network switches.IPv4Network) error {
	prefix, err := netip.ParsePrefix(network.Address)
	if err != nil || !nativeIPv4Host(prefix.Addr()) || prefix.Bits() < 1 || prefix.Bits() > 30 {
		return fmt.Errorf("%w: EdgeSmart static mode requires a usable IPv4 address with a /1 to /30 prefix", switches.ErrInvalidRequest)
	}
	address := prefix.Addr().As4()
	hostMask := (uint32(1) << (32 - prefix.Bits())) - 1
	host := binary.BigEndian.Uint32(address[:]) & hostMask
	if host == 0 || host == hostMask {
		return fmt.Errorf("%w: static IPv4 address is the network or broadcast address", switches.ErrInvalidRequest)
	}
	if network.Gateway != "" {
		gateway, err := netip.ParseAddr(network.Gateway)
		if err != nil || !nativeIPv4Host(gateway) || !prefix.Contains(gateway) || gateway == prefix.Addr() {
			return fmt.Errorf("%w: gateway must be a different IPv4 host on the management subnet", switches.ErrInvalidRequest)
		}
	}
	return nil
}

func nativeIPv4Host(address netip.Addr) bool {
	if !address.Is4() || !address.IsGlobalUnicast() {
		return false
	}
	octets := address.As4()
	if octets[0] == 0 || octets[0] >= 224 {
		return false
	}
	if octets[0] < 128 {
		host := [3]byte{octets[1], octets[2], octets[3]}
		return host != [3]byte{} && host != [3]byte{255, 255, 255}
	}
	return [3]byte{octets[0], octets[1], octets[2]} != [3]byte{192, 0, 0}
}
