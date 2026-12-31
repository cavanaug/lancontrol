package grandstream

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

var (
	ipv4VerifyTimeout      = 12 * time.Second
	ipv4VerifyPollInterval = 500 * time.Millisecond
)

func (d *device) qualifiedManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.ManagementIPv4{}, err
	}
	return d.ManagementIPv4(ctx)
}

func (d *device) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	before, err := d.qualifiedManagementIPv4(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := switches.PlanManagementAddress(intent, before)
	if err != nil {
		return switches.Result{}, err
	}
	// Switching to DHCP on GWN7721P enables automatic DNS from DHCP; static
	// mode retains configured DNS servers with auto-DNS disabled.
	if after.Mode == switches.IPv4DHCP {
		after.DNSEnabled = true
	} else {
		after.DNSEnabled = len(after.NameServers) > 0
	}
	return switches.Result{Changed: !before.SameConfiguration(after), Before: before, After: after}, nil
}

func (d *device) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	if d.mac == "" || d.credentials == nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	lock, err := lockDevice("apply", d.mac)
	if err != nil {
		return switches.Result{}, err
	}
	defer lock.Close()
	plan, err := d.PlanManagementIPv4(ctx, intent)
	if err != nil || !plan.Changed {
		return plan, err
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	before, after := plan.Before.(switches.ManagementIPv4), plan.After.(switches.ManagementIPv4)
	verifyAddress, address, mask, gateway := switches.ManagementIPv4Destination(intent, before, after)

	dns1, dns2 := "", ""
	if len(before.NameServers) > 0 {
		dns1 = before.NameServers[0]
	}
	if len(before.NameServers) > 1 {
		dns2 = before.NameServers[1]
	}
	payload := map[string]any{
		"dhcpStatus": 1,
		"ipAddr":     "",
		"netMask":    "",
		"gateway":    "",
		"dnsEn":      1,
		"dnsServer1": dns1,
		"dnsServer2": dns2,
	}
	if after.Configured != nil {
		if gateway == "0.0.0.0" {
			gateway = ""
		}
		payload = map[string]any{
			"dhcpStatus": 0,
			"ipAddr":     address,
			"netMask":    mask,
			"gateway":    gateway,
			"dnsEn":      0,
			"dnsServer1": dns1,
			"dnsServer2": dns2,
		}
	} else if before.Effective != nil {
		if pfx, err := netip.ParsePrefix(before.Effective.Address); err == nil {
			payload["ipAddr"] = pfx.Addr().String()
			payload["gateway"] = before.Effective.Gateway
		}
	}

	sendErr := d.postJSON(ctx, "set_ip", payload, nil, true)
	ack := sendErr == nil
	checkCtx, cancel := context.WithTimeout(ctx, ipv4VerifyTimeout)
	defer cancel()
	actual, readErr := d.verifyManagementIPv4(checkCtx, verifyAddress)
	return switches.FinishManagementIPv4(before, after, actual, ack, readErr)
}

func (d *device) verifyManagementIPv4(ctx context.Context, address string) (switches.ManagementIPv4, error) {
	if address == "" || address == d.origin.Hostname() {
		return d.qualifiedManagementIPv4(ctx)
	}
	target := webmgmt.WithAddress(d.origin, address)
	// The switch can preserve the active admin token on the new IP while
	// rejecting a second concurrent login (errorCode 3). Attempt logout on
	// the new address first using our existing token before reconnecting.
	oldToken := d.token
	d.authenticated = false
	d.token = ""
	if oldToken != "" {
		if targetOrigin, err := webmgmt.Origin(target, d.origin.Scheme == "http"); err == nil {
			if client, err := webmgmt.Client(ctx, true); err == nil {
				lo := &device{origin: targetOrigin, client: client, token: oldToken}
				loCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				_ = lo.postJSON(loCtx, "logout", map[string]string{"token": oldToken}, nil, true)
				cancel()
				client.CloseIdleConnections()
			}
		}
	}
	var lastErr error
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		conn, err := Connect(attemptCtx, target, d.origin.Scheme == "http", d.credentials)
		cancel()
		if err == nil {
			defer conn.Close()
			fresh := conn.Session.(*device)
			if fresh.mac != d.mac || (d.serial != "" && fresh.serial != d.serial) {
				return switches.ManagementIPv4{}, fmt.Errorf("%w: Grandstream readback reached a different device", switches.ErrConflict)
			}
			return fresh.qualifiedManagementIPv4(ctx)
		}
		if errors.Is(err, switches.ErrNoMatch) || errors.Is(err, switches.ErrUnsupported) {
			return switches.ManagementIPv4{}, fmt.Errorf("%w: Grandstream readback reached a different profile", switches.ErrConflict)
		}
		lastErr = err
		select {
		case <-ctx.Done():
			if lastErr != nil {
				return switches.ManagementIPv4{}, lastErr
			}
			return switches.ManagementIPv4{}, ctx.Err()
		case <-time.After(ipv4VerifyPollInterval):
		}
	}
}
