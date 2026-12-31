package hrui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"time"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const managementIPv4Path = "/ip.cgi"

func (d *Device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	return d.readManagementIPv4(ctx, false)
}

func (d *Device) readManagementIPv4(ctx context.Context, forWrite bool) (switches.ManagementIPv4, error) {
	page, err := d.readPage(ctx, managementIPv4Path)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	form := page.Find(`form[method="post"][action="ip.cgi"], form[method="post"][action="/ip.cgi"]`)
	if form.Length() != 1 || form.Find(`input[type="hidden"][name="cmd"][value="ip"]`).Length() != 1 {
		return switches.ManagementIPv4{}, errors.New("invalid SODOLA management IPv4 form")
	}
	if forWrite {
		handler, _ := form.Attr("onsubmit")
		if handler != "return ConfirmBox(this.form)" || form.Find(`input[name], select[name], button[name], textarea[name]`).Length() != 5 ||
			form.Find(`input[type=text][name=ip]`).Length() != 1 || form.Find(`input[type=text][name=netmask]`).Length() != 1 ||
			form.Find(`input[type=text][name=gateway]`).Length() != 1 {
			return switches.ManagementIPv4{}, fmt.Errorf("%w: unqualified SODOLA IPv4 submission form", switches.ErrConflict)
		}
	}
	mode := form.Find(`select[name="dhcp_state"]`)
	selected := mode.Find(`option[selected]`)
	value, _ := selected.Attr("value")
	if mode.Length() != 1 || selected.Length() != 1 || (value != "0" && value != "1") {
		return switches.ManagementIPv4{}, errors.New("invalid SODOLA management IPv4 mode")
	}
	result := switches.ManagementIPv4{Interface: "management", Mode: switches.IPv4DHCP, NameServers: []string{}}
	if value == "1" {
		// DHCP mode disables these fields. They are not evidence of an active lease.
		return result, nil
	}

	settings := make(map[string]string)
	for _, name := range []string{"ip", "netmask", "gateway"} {
		field := form.Find(`input[type="text"][name="` + name + `"]:not([disabled])`)
		value, present := field.Attr("value")
		if field.Length() != 1 || !present {
			return switches.ManagementIPv4{}, errors.New("incomplete SODOLA static management IPv4 form")
		}
		settings[name] = value
	}
	address, addrErr := netip.ParseAddr(settings["ip"])
	mask, maskErr := netip.ParseAddr(settings["netmask"])
	if addrErr != nil || !switches.IPv4Host(settings["ip"]) || maskErr != nil || !mask.Is4() {
		return switches.ManagementIPv4{}, errors.New("invalid SODOLA management IPv4 address or netmask")
	}
	prefix, bits := net.IPMask(mask.AsSlice()).Size()
	gateway := settings["gateway"]
	if gateway == "0.0.0.0" {
		gateway = ""
	}
	if bits != 32 || (gateway != "" && !switches.IPv4Host(gateway)) {
		return switches.ManagementIPv4{}, errors.New("invalid SODOLA management IPv4 netmask or gateway")
	}
	result.Mode = switches.IPv4Static
	result.Configured = &switches.IPv4Network{Address: netip.PrefixFrom(address, prefix).String(), Gateway: gateway}
	return result, nil
}

func (d *Device) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	if d.identity != profiles[0].identity || d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, err
	}
	before, err := d.readManagementIPv4(ctx, true)
	if err != nil {
		return switches.Result{}, err
	}
	after, err := switches.PlanManagementAddress(intent, before)
	if err != nil {
		return switches.Result{}, err
	}
	return switches.Result{Changed: !before.SameConfiguration(after), Before: before, After: after}, nil
}

func (d *Device) ApplyManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	lockDir, err := switches.ApplyLockDir()
	if err != nil {
		return switches.Result{}, err
	}
	lock, err := d.lockApply(lockDir)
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
	form := url.Values{"cmd": {"ip"}, "dhcp_state": {"1"}}
	target, address, mask, gateway := switches.ManagementIPv4Destination(intent, before, after)
	if after.Configured != nil {
		form.Set("dhcp_state", "0")
		form.Set("ip", address)
		form.Set("netmask", mask)
		form.Set("gateway", gateway)
	}
	// A plain HTTP response is not a qualified success acknowledgment on
	// this profile. Native state at the verified device is authoritative.
	_, _ = d.request(ctx, managementIPv4Path, form.Encode())
	check, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	actual, readErr := d.verifyManagementIPv4(check, target)
	return switches.FinishManagementIPv4(before, after, actual, false, readErr)
}

func (d *Device) verifyManagementIPv4(ctx context.Context, address string) (switches.ManagementIPv4, error) {
	if address == "" || address == d.origin.Hostname() {
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.ManagementIPv4{}, err
		}
		return d.ManagementIPv4(ctx)
	}
	fresh, err := open(ctx, webmgmt.WithAddress(d.origin, address), d.origin.Scheme == "http", d.credentials)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	defer fresh.Close()
	if fresh.identity != d.identity || fresh.mac != d.mac {
		return switches.ManagementIPv4{}, fmt.Errorf("%w: SODOLA readback reached a different device", switches.ErrConflict)
	}
	return fresh.ManagementIPv4(ctx)
}
