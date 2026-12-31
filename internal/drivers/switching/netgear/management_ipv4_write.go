package netgear

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func (d *device) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	verifiedOnly := d.verifiedOnly || webmgmt.VerifiedOnly(ctx)
	if intent.NameServers != nil || verifiedOnly && !verifiedManagementIPv4Profile(d.Identity()) {
		return switches.Result{}, switches.ErrUnsupported
	}
	return d.withConfigurationSession(ctx, true, func(_ string) (switches.Result, error) {
		plan, err := d.planManagementIPv4(ctx, intent, true)
		if err != nil || !plan.Changed {
			return plan, err
		}
		before, after := plan.Before.(switches.ManagementIPv4), plan.After.(switches.ManagementIPv4)
		vlan, err := strconv.Atoi(strings.TrimPrefix(before.Interface, "Vlan"))
		if err != nil || vlan < 1 || vlan > 4093 {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR management VLAN could not be confirmed", switches.ErrConflict)
		}
		form := url.Values{"mode": {"2"}, "mgmtVid": {strconv.Itoa(vlan)}}
		target, address, mask, gateway := switches.ManagementIPv4Destination(intent, before, after)
		if after.Configured != nil {
			form.Set("mode", "0")
			form.Set("ip", address)
			form.Set("subnet", mask)
			form.Set("gw", gateway)
		}

		// home_home issues a new form token on each read, including during planning.
		var home homeInfo
		if err := d.get(ctx, "home_home", &home); err != nil {
			return switches.Result{}, err
		}
		if home.Serial != d.serial || home.Model != d.profile.identity.Model {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR device identity changed", switches.ErrConflict)
		}
		if !validFormToken(home.XSRF) {
			return switches.Result{}, errors.New("NETGEAR did not issue a management IPv4 form token")
		}
		if err := ctx.Err(); err != nil {
			return switches.Result{}, err
		}
		var reply struct{ Status string }
		sendErr := d.postForm(ctx, "sys_ip", form.Encode(), home.XSRF, &reply)
		check, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		actual, readErr := d.verifyManagementIPv4(check, target)
		if verifiedOnly && readErr == nil && after.Mode == switches.IPv4DHCP {
			subnet := netip.MustParsePrefix(before.Effective.Address)
			expected := switches.IPv4Network{
				Address: netip.PrefixFrom(netip.MustParseAddr(target), subnet.Bits()).String(),
				Gateway: before.Effective.Gateway,
			}
			if actual.Effective == nil || *actual.Effective != expected {
				readErr = fmt.Errorf("%w: NETGEAR DHCP readback did not confirm the expected address, prefix and gateway", switches.ErrConflict)
			}
		}
		acknowledged := !verifiedOnly && sendErr == nil && reply.Status == "ok"
		return switches.FinishManagementIPv4(before, after, actual, acknowledged, readErr)
	})
}

func (d *device) verifyManagementIPv4(ctx context.Context, address string) (switches.ManagementIPv4, error) {
	if address != "" && address != d.origin.Hostname() {
		fresh, err := openWeb(ctx, webmgmt.WithAddress(d.origin, address), d.origin.Scheme == "http", d.credentials)
		if err != nil {
			if errors.Is(err, switches.ErrNoMatch) || errors.Is(err, switches.ErrUnsupported) {
				err = fmt.Errorf("%w: NETGEAR readback reached a different profile", switches.ErrConflict)
			}
			return switches.ManagementIPv4{}, err
		}
		defer fresh.Close()
		if fresh.serial != d.serial || !d.profile.matches(fresh.Identity()) {
			return switches.ManagementIPv4{}, fmt.Errorf("%w: NETGEAR readback reached a different device", switches.ErrConflict)
		}
		if (d.verifiedOnly || webmgmt.VerifiedOnly(ctx)) && !verifiedManagementIPv4Profile(fresh.Identity()) {
			return switches.ManagementIPv4{}, fmt.Errorf("%w: NETGEAR readback reached a different bootloader", switches.ErrConflict)
		}
		return fresh.ManagementIPv4(ctx)
	}
	var home homeInfo
	if err := d.get(ctx, "home_home", &home); err != nil {
		return switches.ManagementIPv4{}, err
	}
	if home.Serial != d.serial || home.Model != d.profile.identity.Model {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: NETGEAR device identity changed", switches.ErrConflict)
	}
	return d.ManagementIPv4(ctx)
}
