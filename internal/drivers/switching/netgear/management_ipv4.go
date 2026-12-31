package netgear

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	current, _, err := d.readManagementIPv4(ctx)
	return current, err
}

func (d *device) readManagementIPv4(ctx context.Context) (switches.ManagementIPv4, int, error) {
	var ip struct {
		Mode   *int
		VLAN   int     `json:"mgmtVid"`
		IP     string  `json:"ip"`
		Subnet string  `json:"subnet"`
		GW     *string `json:"gw"`
	}
	if err := d.get(ctx, "sys_ip", &ip); err != nil {
		return switches.ManagementIPv4{}, 0, err
	}
	if !enumValue(ip.Mode, 3) || ip.VLAN < 1 || ip.VLAN > 4093 || ip.GW == nil {
		return switches.ManagementIPv4{}, 0, errors.New("invalid NETGEAR management IPv4 settings")
	}
	mode := [...]string{switches.IPv4Static, "bootp", switches.IPv4DHCP}[*ip.Mode]
	current := switches.ManagementIPv4{Mode: mode, Interface: fmt.Sprintf("Vlan%d", ip.VLAN)}
	address, addrErr := netip.ParseAddr(ip.IP)
	mask, maskErr := netip.ParseAddr(ip.Subnet)
	if addrErr != nil || !address.Is4() || maskErr != nil || !mask.Is4() {
		return switches.ManagementIPv4{}, 0, errors.New("invalid NETGEAR management IPv4 address or subnet mask")
	}
	v4mask := mask.As4()
	ones, bits := net.IPMask(v4mask[:]).Size()
	if bits != 32 || (*ip.GW != "0.0.0.0" && !switches.IPv4Host(*ip.GW)) {
		return switches.ManagementIPv4{}, 0, errors.New("invalid NETGEAR management IPv4 subnet mask or gateway")
	}
	if !address.IsUnspecified() {
		if !switches.IPv4Host(ip.IP) {
			return switches.ManagementIPv4{}, 0, errors.New("invalid NETGEAR management IPv4 host address")
		}
		current.Effective = &switches.IPv4Network{Address: netip.PrefixFrom(address, ones).String()}
		if *ip.GW != "0.0.0.0" {
			current.Effective.Gateway = *ip.GW
		}
	} else if mode == switches.IPv4Static || *ip.GW != "0.0.0.0" {
		return switches.ManagementIPv4{}, 0, errors.New("incomplete NETGEAR management IPv4 address")
	}
	if mode == switches.IPv4Static {
		configured := *current.Effective
		current.Configured = &configured
	}

	var dns struct {
		State  *int
		MaxLen int
		DNSS   *[]struct{ IP string }
	}
	if err := d.get(ctx, "sys_dnsConf", &dns); err != nil {
		return switches.ManagementIPv4{}, 0, err
	}
	if !enumValue(dns.State, 2) || dns.DNSS == nil || dns.MaxLen < 1 || len(*dns.DNSS) > dns.MaxLen {
		return switches.ManagementIPv4{}, 0, errors.New("invalid NETGEAR DNS settings")
	}
	current.DNSEnabled = *dns.State == 1
	current.NameServers = []string{}
	available := dns.MaxLen
	seen := make(map[netip.Addr]bool)
	for _, row := range *dns.DNSS {
		addr, err := netip.ParseAddr(row.IP)
		if err != nil || addr.Is4In6() || addr.Zone() != "" || seen[addr] {
			return switches.ManagementIPv4{}, 0, errors.New("invalid NETGEAR DNS server table")
		}
		seen[addr] = true
		if addr.Is4() {
			if !switches.IPv4Host(row.IP) {
				return switches.ManagementIPv4{}, 0, errors.New("invalid NETGEAR IPv4 DNS server")
			}
			current.NameServers = append(current.NameServers, addr.String())
		} else {
			available--
		}
	}
	return current, available, nil
}

func (d *device) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	return d.planManagementIPv4(ctx, intent, false)
}

func (d *device) planManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	verifiedOnly := d.verifiedOnly || webmgmt.VerifiedOnly(ctx)
	if verifiedOnly {
		if !verifiedManagementIPv4Profile(d.Identity()) || intent.NameServers != nil {
			return switches.Result{}, switches.ErrUnsupported
		}
		identity, err := d.readIdentity(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if !verifiedManagementIPv4Profile(identity) {
			return switches.Result{}, switches.ErrUnsupported
		}
	}
	var home homeInfo
	if err := d.get(ctx, "home_home", &home); err != nil {
		return switches.Result{}, err
	}
	if d.serial == "" || home.Serial != d.serial || home.Model != d.profile.identity.Model {
		return switches.Result{}, fmt.Errorf("%w: could not verify the original NETGEAR identity", switches.ErrConflict)
	}
	before, capacity, err := d.readManagementIPv4(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && !before.SameConfiguration(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: staged management IPv4 settings changed; abort and restage", switches.ErrConflict)
	}
	after := intent.Candidate(before)
	if after.Mode == switches.IPv4Static {
		if err := validateNETGEARStaticIPv4(*after.Configured); err != nil {
			return switches.Result{}, err
		}
	} else if intent.Address != nil || intent.Gateway != nil {
		return switches.Result{}, fmt.Errorf("%w: select static mode to set an address or gateway", switches.ErrInvalidRequest)
	}
	if len(after.NameServers) > capacity {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR has room for %d IPv4 DNS servers", switches.ErrInvalidRequest, capacity)
	}
	changed := !before.SameConfiguration(after)
	if verifiedOnly && changed {
		if err := qualifyManagementIPv4Transition(before, after, intent.VerifyAddress, apply); err != nil {
			return switches.Result{}, err
		}
	}
	return switches.Result{Changed: changed, Before: before, After: after}, nil
}

func verifiedManagementIPv4Profile(id switches.Identity) bool {
	return id.Model == "GS308T" && id.Firmware == "1.0.5.12" && id.Boot == "1.0.0.1"
}

func qualifyManagementIPv4Transition(before, after switches.ManagementIPv4, verifyAddress string, apply bool) error {
	if before.Mode != switches.IPv4DHCP && before.Mode != switches.IPv4Static || before.Mode == after.Mode {
		return fmt.Errorf("%w: NETGEAR management IPv4 only qualifies DHCP/static mode transitions", switches.ErrUnsupported)
	}
	if before.Effective == nil {
		return fmt.Errorf("%w: NETGEAR did not report an effective address", switches.ErrConflict)
	}
	original := netip.MustParsePrefix(before.Effective.Address)
	if after.Mode == switches.IPv4Static {
		candidate := netip.MustParsePrefix(after.Configured.Address)
		if candidate.Masked() != original.Masked() || candidate.Addr() == original.Addr() ||
			after.Configured.Gateway != before.Effective.Gateway {
			return fmt.Errorf("%w: NETGEAR static mode requires a different address in the current subnet with the same prefix and gateway", switches.ErrUnsupported)
		}
		return nil
	}
	if verifyAddress == "" {
		if apply {
			return fmt.Errorf("%w: NETGEAR DHCP apply requires an explicit verification address", switches.ErrInvalidRequest)
		}
		return nil
	}
	destination := netip.MustParseAddr(verifyAddress)
	network := switches.IPv4Network{
		Address: netip.PrefixFrom(destination, original.Bits()).String(),
		Gateway: before.Effective.Gateway,
	}
	if !original.Contains(destination) || destination == original.Addr() || validateNETGEARStaticIPv4(network) != nil {
		return fmt.Errorf("%w: NETGEAR DHCP verification requires a different usable address in the current management subnet", switches.ErrUnsupported)
	}
	return nil
}

func validateNETGEARStaticIPv4(config switches.IPv4Network) error {
	prefix, err := netip.ParsePrefix(config.Address)
	if err != nil || !switches.IPv4Host(prefix.Addr().String()) || prefix.Bits() < 1 || prefix.Bits() > 30 {
		return fmt.Errorf("%w: NETGEAR static mode requires a host address with a /1 to /30 prefix", switches.ErrInvalidRequest)
	}
	network := prefix.Masked().Addr().As4()
	for i, bits := 0, prefix.Bits(); i < len(network); i++ {
		switch {
		case bits >= 8:
			bits -= 8
		default:
			network[i] |= byte(0xff >> bits)
			bits = 0
		}
	}
	broadcast := netip.AddrFrom4(network)
	if prefix.Addr() == prefix.Masked().Addr() || prefix.Addr() == broadcast {
		return fmt.Errorf("%w: static IPv4 address is the network or broadcast address", switches.ErrInvalidRequest)
	}
	if config.Gateway != "" {
		gateway, err := netip.ParseAddr(config.Gateway)
		if err != nil || !prefix.Contains(gateway) || gateway == prefix.Addr() ||
			gateway == prefix.Masked().Addr() || gateway == broadcast {
			return fmt.Errorf("%w: gateway must be a different usable host on the management subnet", switches.ErrInvalidRequest)
		}
	}
	return nil
}
