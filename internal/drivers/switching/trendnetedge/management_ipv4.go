package trendnetedge

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func (d *device) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	result, _, err := d.planManagementIPv4(ctx, intent)
	return result, err
}

func (d *device) planManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, nativeManagementIPv4, error) {
	var native nativeManagementIPv4
	if err := intent.Validate(); err != nil {
		return switches.Result{}, native, err
	}
	if intent.NameServers != nil {
		return switches.Result{}, native, switches.ErrUnsupported
	}
	if err := d.checkIdentity(ctx); err != nil {
		return switches.Result{}, native, err
	}
	before, native, err := d.readManagementIPv4(ctx)
	if err != nil {
		return switches.Result{}, native, err
	}
	if intent.Expected != nil && !before.SameConfiguration(*intent.Expected) {
		return switches.Result{}, native, fmt.Errorf("%w: EdgeSmart management IPv4 settings changed", switches.ErrConflict)
	}
	after := intent.Candidate(before)
	if after.Mode == switches.IPv4Static {
		if err := validateStaticIPv4(*after.Configured); err != nil {
			return switches.Result{}, native, err
		}
	} else {
		if intent.Address != nil || intent.Gateway != nil {
			return switches.Result{}, native, fmt.Errorf("%w: static mode is required to change address or gateway", switches.ErrInvalidRequest)
		}
		if native.retry < 5 || native.retry > 120 {
			return switches.Result{}, native, fmt.Errorf("%w: EdgeSmart DHCP retry time must be between 5 and 120 seconds", switches.ErrConflict)
		}
	}
	return switches.Result{Changed: !before.SameConfiguration(after), Before: before, After: after}, native, nil
}

func (d *device) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	lock, err := lockApply(d.mac)
	if err != nil {
		return switches.Result{}, err
	}
	defer lock.Close()
	plan, native, err := d.planManagementIPv4(ctx, intent)
	if err != nil || !plan.Changed {
		return plan, err
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	before, after := plan.Before.(switches.ManagementIPv4), plan.After.(switches.ManagementIPv4)
	target, address, mask, gateway := switches.ManagementIPv4Destination(intent, before, after)
	mode := "0"
	if after.Configured == nil {
		mode = "1"
		address, mask, gateway = native.address, native.mask, native.gateway
	}
	form := url.Values{"dhcp": {mode}, "dhcptm": {strconv.Itoa(native.retry)}, "ip": {address},
		"submask": {mask}, "gateway": {gateway}}
	_, _ = d.request(ctx, http.MethodPost, "/cgi/set_ip.cgi", form)
	check, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	actual, readErr := d.verifyManagementIPv4(check, target, native.retry)
	return switches.FinishManagementIPv4(before, after, actual, false, readErr)
}

func (d *device) verifyManagementIPv4(ctx context.Context, address string, retry int) (switches.ManagementIPv4, error) {
	fresh := d
	if address != "" && address != d.origin.Hostname() {
		connection, err := Connect(ctx, webmgmt.WithAddress(d.origin, address), d.origin.Scheme == "http", d.credentials)
		if err != nil {
			if errors.Is(err, switches.ErrNoMatch) || errors.Is(err, switches.ErrUnsupported) {
				err = fmt.Errorf("%w: EdgeSmart readback reached a different profile", switches.ErrConflict)
			}
			return switches.ManagementIPv4{}, err
		}
		defer connection.Close()
		fresh = connection.Session.(*device)
		if fresh.identity != d.identity || fresh.mac != d.mac {
			return switches.ManagementIPv4{}, fmt.Errorf("%w: EdgeSmart readback reached a different device", switches.ErrConflict)
		}
	}
	if err := fresh.checkIdentity(ctx); err != nil {
		return switches.ManagementIPv4{}, err
	}
	actual, native, err := fresh.readManagementIPv4(ctx)
	if err == nil && native.retry != retry {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: EdgeSmart DHCP retry setting changed", switches.ErrConflict)
	}
	return actual, err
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
