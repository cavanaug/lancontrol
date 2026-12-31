package trendnetrpc

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// ManagementIPv4 reads the identified management VLAN interface on the
// qualified TRENDnet Multi-Gig UI. Only configured routes are reported by this UI.
func (c *Client) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	return readQualified(ctx, c, func(s *session) (switches.ManagementIPv4, error) {
		var result switches.ManagementIPv4
		if !s.profile.managementIPv4 {
			return result, ErrUnsupportedProfile
		}
		if err := s.qualifyWebUI(ctx); err != nil {
			return result, err
		}
		iface, err := s.managementInterface(ctx)
		if err != nil {
			return result, err
		}
		var routes []managementRoute
		if iface.method == 1 {
			err = s.get(ctx, "multiRouteConfigEntry", &routes)
			if err != nil {
				return result, err
			}
		}
		var dns managementDNS
		if err := s.get(ctx, "dnsGlobal", &dns); err != nil {
			return result, err
		}
		return iface.configuration(routes, dns)
	})
}

func (iface managementInterface) configuration(routes []managementRoute, dns managementDNS) (switches.ManagementIPv4, error) {
	var result switches.ManagementIPv4
	mask, err := netip.ParseAddr(iface.mask)
	if err != nil || !mask.Is4() {
		return result, errors.New("invalid TRENDnet management IPv4 subnet mask")
	}
	prefix, size := net.IPMask(mask.AsSlice()).Size()
	if size != 32 {
		return result, errors.New("invalid TRENDnet management IPv4 subnet mask")
	}
	address := netip.PrefixFrom(iface.address, prefix).String()
	result.Interface = iface.name
	result.Effective = &switches.IPv4Network{Address: address}
	switch iface.method {
	case 1:
		gateway, err := configuredGateway(routes, iface.index)
		if err != nil {
			return switches.ManagementIPv4{}, err
		}
		result.Mode = switches.IPv4Static
		result.Configured = &switches.IPv4Network{Address: address, Gateway: gateway}
	case 2:
		result.Mode = switches.IPv4DHCP
	default:
		return switches.ManagementIPv4{}, errors.New("unrecognized TRENDnet IPv4 allocation method")
	}
	v4 := decodeIPv4HexAddress(dns.IPv4)
	if !v4.IsValid() {
		return switches.ManagementIPv4{}, errors.New("invalid TRENDnet DNS server configuration")
	}
	result.NameServers = make([]string, 0, 1)
	if !v4.IsUnspecified() {
		result.NameServers = append(result.NameServers, v4.String())
		result.DNSEnabled = true
	}
	return result, nil
}

type managementInterface struct {
	index, method number
	vlan          int
	name, mask    string
	address       netip.Addr
}

// The read-only resource does not require the VLAN binding, so keep empty or
// unrecognized values for the writer to reject when it selects an interface.
type managementVLAN string

func (v *managementVLAN) UnmarshalJSON(raw []byte) error {
	*v = managementVLAN(strings.Trim(string(raw), `"`))
	return nil
}

type managementLink struct {
	Index       number         `json:"multiIfMainIndex"`
	VLAN        managementVLAN `json:"multiIfIpBindVlanId"`
	Name        string         `json:"multiL3VlanIfName"`
	RowStatus   number         `json:"multiIfMainRowStatus"`
	AdminStatus number         `json:"multiIfMainAdminStatus"`
	OperStatus  number         `json:"multiIfMainOperStatus"`
}

type managementAddress struct {
	Index   number `json:"multiIfIpIndex"`
	Method  number `json:"multiIfIpAddrAllocMethod"`
	Address string `json:"multiIfIpAddr"`
	Mask    string `json:"multiIfIpSubnetMask"`
}

type managementInterfaces struct {
	links     []managementLink
	addresses []managementAddress
}

func (s *session) managementInterface(ctx context.Context) (managementInterface, error) {
	tables, err := s.managementInterfaces(ctx)
	if err != nil {
		return managementInterface{}, err
	}
	target, _ := netip.ParseAddr(s.client.origin.Hostname())
	return tables.selectInterface(target, false)
}

func (s *session) managementInterfaces(ctx context.Context) (managementInterfaces, error) {
	var tables managementInterfaces
	if err := s.get(ctx, "multiIfMainEntry", &tables.links); err != nil {
		return managementInterfaces{}, err
	}
	if err := s.get(ctx, "multiIfIpEntry", &tables.addresses); err != nil {
		return managementInterfaces{}, err
	}
	return tables, nil
}

func (tables managementInterfaces) selectInterface(target netip.Addr, requireOrigin bool) (managementInterface, error) {
	links := make(map[number]managementLink, len(tables.links))
	linkIndexes := make(map[number]bool, len(tables.links))
	for _, link := range tables.links {
		if requireOrigin && (link.Index < 1 || linkIndexes[link.Index]) {
			return managementInterface{}, errors.New("invalid TRENDnet management interface index")
		}
		linkIndexes[link.Index] = true
		if link.RowStatus != 1 || link.AdminStatus != 1 || link.OperStatus != 1 {
			continue
		}
		if link.Index < 1 || link.Name == "" || links[link.Index].Name != "" {
			return managementInterface{}, errors.New("invalid TRENDnet management interface row")
		}
		links[link.Index] = link
	}
	var candidates, exact []managementInterface
	seen := make(map[number]bool, len(links))
	for _, row := range tables.addresses {
		link, active := links[row.Index]
		if !active {
			continue
		}
		ip, err := netip.ParseAddr(row.Address)
		if err != nil || !ip.Is4() || seen[row.Index] {
			return managementInterface{}, errors.New("invalid TRENDnet IPv4 interface address row")
		}
		seen[row.Index] = true
		if ip.IsUnspecified() {
			continue
		}
		if !ip.IsGlobalUnicast() {
			return managementInterface{}, errors.New("invalid TRENDnet management IPv4 address")
		}
		vlan, _ := strconv.Atoi(string(link.VLAN))
		candidate := managementInterface{index: row.Index, method: row.Method, vlan: vlan, name: link.Name, mask: row.Mask, address: ip}
		candidates = append(candidates, candidate)
		if ip == target.Unmap() {
			exact = append(exact, candidate)
		}
	}
	if len(seen) != len(links) {
		return managementInterface{}, errors.New("incomplete TRENDnet IPv4 interface table")
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if !requireOrigin && len(candidates) == 1 {
		return candidates[0], nil
	}
	return managementInterface{}, errors.New("could not identify one TRENDnet management IPv4 interface")
}

type managementRoute struct {
	Interface number `json:"multiRouteConfigIfIndex"`
	Kind      number `json:"multiRouteConfigBackupState"`
	Status    number `json:"multiRouteConfigStatus"`
	Network   string `json:"multiRouteConfigDest"`
	Mask      string `json:"multiRouteConfigMask"`
	NextHop   string `json:"multiRouteConfigNextHop"`
}

func configuredGateway(routes []managementRoute, iface number) (string, error) {
	var gateway string
	for _, route := range routes {
		if route.Interface != iface || route.Network != "0.0.0.0" || route.Mask != "0.0.0.0" || route.Status != 1 || route.Kind == 2 {
			continue
		}
		if route.Kind != 1 || !switches.IPv4Host(route.NextHop) || gateway != "" {
			return "", errors.New("ambiguous TRENDnet configured IPv4 default route")
		}
		gateway = route.NextHop
	}
	return gateway, nil
}

type managementDNS struct {
	IPv4 string `json:"dnsNameServerIPv4Addr"`
	IPv6 string `json:"dnsNameServerIPv6Addr"`
}

func decodeIPv4HexAddress(value string) netip.Addr {
	parts := strings.Split(value, ":")
	if len(parts) != 4 {
		return netip.Addr{}
	}
	for _, part := range parts {
		if len(part) != 2 {
			return netip.Addr{}
		}
	}
	raw, err := hex.DecodeString(strings.Join(parts, ""))
	if err != nil {
		return netip.Addr{}
	}
	ip, _ := netip.AddrFromSlice(raw)
	if !ip.IsUnspecified() && !ip.IsGlobalUnicast() {
		return netip.Addr{}
	}
	return ip
}
