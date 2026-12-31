package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const managementIPv4Path = "/api/system/settings/mgmtinterface"

func (d *device) ManagementUplink(ctx context.Context) (string, error) {
	var reply struct {
		Interface struct {
			Uplink string `json:"uplinkPort"`
		} `json:"mgmtInterface"`
	}
	if err := d.get(ctx, managementIPv4Path, &reply); err != nil {
		return "", err
	}
	port := reply.Interface.Uplink
	number := d.profile.portNumber(port)
	if number == 0 || number > d.profile.physicalPorts {
		return "", nil
	}
	return port, nil
}

type nativeManagementIPv4 struct {
	VLAN       int     `json:"vlanID"`
	Mode       string  `json:"configuration"`
	Address    string  `json:"IP"`
	Mask       string  `json:"submask"`
	Gateway    *string `json:"defaultGateway"`
	DNS1       *string `json:"dns1IP"`
	DNS2       *string `json:"dns2IP"`
	Uplink     string  `json:"uplinkPort"`
	DNSSuffix  string  `json:"dnsSuffix"`
	DHCPOption string  `json:"dhcpOption43"`
}

func (d *device) readManagementIPv4(ctx context.Context) (nativeManagementIPv4, error) {
	var reply struct {
		Interface nativeManagementIPv4 `json:"mgmtInterface"`
	}
	if err := d.get(ctx, managementIPv4Path, &reply); err != nil {
		return nativeManagementIPv4{}, err
	}
	return reply.Interface, nil
}

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	fields, err := d.readManagementIPv4(ctx)
	if err != nil {
		return switches.ManagementIPv4{}, err
	}
	return fields.decode()
}

func (fields nativeManagementIPv4) decode() (switches.ManagementIPv4, error) {
	if !validVLAN(fields.VLAN) || (fields.Mode != switches.IPv4Static && fields.Mode != switches.IPv4DHCP) {
		return switches.ManagementIPv4{}, errors.New("TRENDnet returned invalid management IPv4 settings")
	}
	out := switches.ManagementIPv4{Interface: fmt.Sprintf("Vlan%d", fields.VLAN), Mode: fields.Mode, NameServers: []string{}}
	if fields.Mode == switches.IPv4DHCP {
		// The UI shows the same, disabled fields in DHCP mode. The response
		// does not distinguish retained static settings from a current lease.
		return out, nil
	}
	if fields.Gateway == nil || fields.DNS1 == nil || fields.DNS2 == nil {
		return switches.ManagementIPv4{}, errors.New("TRENDnet returned incomplete management IPv4 settings")
	}
	mask, err := netip.ParseAddr(fields.Mask)
	if err != nil || !mask.Is4() || !switches.IPv4Host(fields.Address) {
		return switches.ManagementIPv4{}, errors.New("TRENDnet returned an invalid management IPv4 address or subnet mask")
	}
	octets := mask.As4()
	prefix, bits := net.IPMask(octets[:]).Size()
	if bits != 32 {
		return switches.ManagementIPv4{}, errors.New("TRENDnet returned an invalid management IPv4 subnet mask")
	}
	network := switches.IPv4Network{Address: fmt.Sprintf("%s/%d", fields.Address, prefix)}
	if !emptyIPv4(*fields.Gateway) {
		if !switches.IPv4Host(*fields.Gateway) {
			return switches.ManagementIPv4{}, errors.New("TRENDnet returned an invalid management IPv4 gateway")
		}
		network.Gateway = *fields.Gateway
	}
	for _, address := range []string{*fields.DNS1, *fields.DNS2} {
		if emptyIPv4(address) {
			continue
		}
		if !switches.IPv4Host(address) {
			return switches.ManagementIPv4{}, errors.New("TRENDnet returned an invalid management IPv4 name server")
		}
		out.NameServers = append(out.NameServers, address)
	}
	effective := network
	out.Configured, out.Effective = &network, &effective
	out.DNSEnabled = len(out.NameServers) != 0
	return out, nil
}

func emptyIPv4(value string) bool {
	return value == "" || value == "0.0.0.0"
}

func (d *device) PlanManagementIPv4(ctx context.Context, intent switches.ManagementIPv4Intent) (switches.Result, error) {
	if !d.hasStockLayer2Reads() {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, err
	}
	before, err := d.ManagementIPv4(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	return planManagementIPv4(intent, before)
}

func planManagementIPv4(intent switches.ManagementIPv4Intent, before switches.ManagementIPv4) (switches.Result, error) {
	if intent.Expected != nil && !before.SameConfiguration(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: staged management IPv4 settings changed; abort and restage", switches.ErrConflict)
	}
	after := intent.Candidate(before)
	if after.Mode == switches.IPv4DHCP {
		// The stock form retains raw fields and disables their editors
		// in DHCP mode. Those values are not effective lease settings.
		if intent.Address != nil || intent.Gateway != nil || intent.NameServers != nil {
			return switches.Result{}, fmt.Errorf("%w: TRENDnet DHCP mode does not accept a static address, gateway, or DNS", switches.ErrInvalidRequest)
		}
		after.NameServers, after.DNSEnabled = []string{}, false
	} else {
		if before.Mode == switches.IPv4DHCP && (intent.Address == nil || intent.Gateway == nil || intent.NameServers == nil) {
			return switches.Result{}, fmt.Errorf("%w: switching to static mode requires an explicit address, gateway, and DNS list; use an empty gateway or list to clear it", switches.ErrInvalidRequest)
		}
		if len(after.NameServers) > 2 {
			return switches.Result{}, fmt.Errorf("%w: TRENDnet has room for two IPv4 DNS servers", switches.ErrInvalidRequest)
		}
		for _, server := range after.NameServers {
			address, err := netip.ParseAddr(server)
			if err != nil || !address.Is4() || address.As4()[0] == 0 {
				return switches.Result{}, fmt.Errorf("%w: TRENDnet IPv4 DNS servers cannot start with zero", switches.ErrInvalidRequest)
			}
		}
		if err := validateStaticManagementIPv4(*after.Configured); err != nil {
			return switches.Result{}, err
		}
		after.DNSEnabled = len(after.NameServers) != 0
	}
	return switches.Result{Changed: !before.SameConfiguration(after), Before: before, After: after}, nil
}

func validateStaticManagementIPv4(network switches.IPv4Network) error {
	prefix, err := netip.ParsePrefix(network.Address)
	if err != nil || !switches.IPv4Host(prefix.Addr().String()) || prefix.Bits() < 1 || prefix.Bits() > 30 {
		return fmt.Errorf("%w: TRENDnet preview requires a static IPv4 host with a /1 to /30 prefix", switches.ErrInvalidRequest)
	}
	first := prefix.Masked().Addr()
	mask := net.CIDRMask(prefix.Bits(), 32)
	broadcast := first.As4()
	for i := range broadcast {
		broadcast[i] |= ^mask[i]
	}
	last := netip.AddrFrom4(broadcast)
	if prefix.Addr() == first || prefix.Addr() == last {
		return fmt.Errorf("%w: static IPv4 address is the network or broadcast address", switches.ErrInvalidRequest)
	}
	if network.Gateway != "" {
		gateway, err := netip.ParseAddr(network.Gateway)
		if err != nil || !prefix.Contains(gateway) || gateway == prefix.Addr() || gateway == first || gateway == last {
			return fmt.Errorf("%w: gateway must be a different usable host on the management subnet", switches.ErrInvalidRequest)
		}
	}
	return nil
}
