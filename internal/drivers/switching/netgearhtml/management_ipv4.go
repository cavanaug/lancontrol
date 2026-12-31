package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const ipConfigurationPath = "/ipConfiguration.html"
const dnsConfigurationPath = "/dnsConfiguration.html"

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	state, _, err := d.managementIPv4(ctx)
	return state, err
}

func (d *device) managementIPv4(ctx context.Context) (switches.ManagementIPv4, *goquery.Selection, error) {
	page, err := d.page(ctx, "Read management IPv4", ipConfigurationPath, loginPath, nil)
	if err != nil {
		return switches.ManagementIPv4{}, nil, err
	}
	if !xuiAck(page, ipConfigurationPath) {
		return switches.ManagementIPv4{}, nil, errors.New("invalid NETGEAR management IPv4 page")
	}
	form := page.Find(`form[action="/ipConfiguration.html/a1"]`)
	state, err := decodeManagementIPv4(form)
	if err != nil {
		return switches.ManagementIPv4{}, nil, err
	}
	page, err = d.page(ctx, "Read DNS", dnsConfigurationPath, loginPath, nil)
	if err != nil {
		return switches.ManagementIPv4{}, nil, err
	}
	if !xuiAck(page, dnsConfigurationPath) {
		return switches.ManagementIPv4{}, nil, errors.New("invalid NETGEAR DNS configuration page")
	}
	state, err = decodeIPv4DNS(page.Find(`form[action="/dnsConfiguration.html/a1"]`), state)
	return state, form, err
}

func decodeManagementIPv4(form *goquery.Selection) (switches.ManagementIPv4, error) {
	protocol, protocolOK := xuiInput(form, "v_1_4_1") // Current Network Configuration Protocol
	if !protocolOK {
		return switches.ManagementIPv4{}, errors.New("invalid NETGEAR management IPv4 protocol")
	}
	var mode string
	switch protocol {
	case "None":
		mode = switches.IPv4Static
	case "DHCP":
		mode = switches.IPv4DHCP
	case "Bootp":
		mode = "bootp"
	default:
		return switches.ManagementIPv4{}, errors.New("invalid NETGEAR management IPv4 protocol")
	}
	vlanText, vlanOK := xuiInput(form, "v_2_1_1") // Management VLAN ID
	vlan, err := strconv.Atoi(vlanText)
	if !vlanOK || err != nil || vlan < 1 || vlan > 4093 {
		return switches.ManagementIPv4{}, errors.New("invalid NETGEAR management VLAN ID")
	}
	addrText, addrOK := xuiInput(form, "v_1_1_1")
	maskText, maskOK := xuiInput(form, "v_1_2_1")
	gateway, gatewayOK := xuiInput(form, "v_1_3_1")
	address, addrErr := netip.ParseAddr(addrText)
	mask, maskErr := netip.ParseAddr(maskText)
	if !addrOK || !maskOK || !gatewayOK || addrErr != nil || !address.Is4() || maskErr != nil || !mask.Is4() {
		return switches.ManagementIPv4{}, errors.New("invalid NETGEAR management IPv4 address, mask, or gateway")
	}
	prefix, bits := net.IPMask(mask.AsSlice()).Size()
	if gateway == "0.0.0.0" {
		gateway = ""
	}
	if bits != 32 || (gateway != "" && !switches.IPv4Host(gateway)) {
		return switches.ManagementIPv4{}, errors.New("invalid NETGEAR management IPv4 netmask or gateway")
	}
	state := switches.ManagementIPv4{Interface: fmt.Sprintf("Vlan%d", vlan), Mode: mode}
	if address.IsUnspecified() && mode != switches.IPv4Static && gateway == "" {
		return state, nil
	}
	if !switches.IPv4Host(addrText) {
		return switches.ManagementIPv4{}, errors.New("invalid NETGEAR management IPv4 host address")
	}
	state.Effective = &switches.IPv4Network{Address: netip.PrefixFrom(address, prefix).String(), Gateway: gateway}
	if mode == switches.IPv4Static {
		configured := *state.Effective
		state.Configured = &configured
	}
	return state, nil
}

func decodeIPv4DNS(form *goquery.Selection, state switches.ManagementIPv4) (switches.ManagementIPv4, error) {
	mode, ok := xuiInput(form, "v_1_1_1") // DNS resolver administrative mode
	if !ok || (mode != "Enable" && mode != "Disable") {
		return switches.ManagementIPv4{}, errors.New("invalid NETGEAR DNS mode")
	}
	cells := form.Find(`td[id="3_3_2"]`)
	fields := form.Find(`input[type="hidden"][name$=".v_3_3_2"]`)
	if strings.TrimSpace(cells.First().Text()) != "DNS Server" || cells.Length() != fields.Length()+1 {
		return switches.ManagementIPv4{}, errors.New("missing or incomplete NETGEAR DNS server table")
	}
	state.DNSEnabled = mode == "Enable"
	state.NameServers = []string{}
	seenRows := make(map[string]bool)
	for i, cell := range cells.EachIter() {
		if i == 0 {
			continue
		}
		input := cell.Find(`input[type="hidden"]`)
		name, _ := input.Attr("name")
		prefix, valid := strings.CutSuffix(name, "v_3_3_2")
		value, _ := input.Attr("value")
		address, err := netip.ParseAddr(value)
		if input.Length() != 1 || !valid || !xuiRowPrefix.MatchString(prefix) || seenRows[prefix] ||
			err != nil || address.Is4In6() || address.Zone() != "" {
			return switches.ManagementIPv4{}, errors.New("invalid NETGEAR DNS server table row")
		}
		seenRows[prefix] = true
		if address.Is4() {
			if !switches.IPv4Host(value) || slices.Contains(state.NameServers, value) {
				return switches.ManagementIPv4{}, errors.New("invalid or duplicate NETGEAR IPv4 DNS server")
			}
			state.NameServers = append(state.NameServers, value)
		}
	}
	return state, nil
}
