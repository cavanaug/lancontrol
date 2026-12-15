package hrui

import (
	"context"
	"errors"
	"net"
	"net/netip"

	"github.com/cavanaug/switchctl/internal/switches"
)

func (d *Device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	page, err := d.readPage(ctx, "/ip.cgi")
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	form := page.Find(`form[method="post"][action="ip.cgi"], form[method="post"][action="/ip.cgi"]`)
	if form.Length() != 1 || form.Find(`input[type="hidden"][name="cmd"][value="ip"]`).Length() != 1 {
		return switches.ManagementIPv4{}, errors.New("invalid SODOLA management IPv4 form")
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
