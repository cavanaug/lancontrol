package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/cavanaug/switchctl/internal/switches"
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

func (d *device) ManagementIPv4(ctx context.Context) (switches.ManagementIPv4, error) {
	var reply struct {
		Interface struct {
			VLAN    int     `json:"vlanID"`
			Mode    string  `json:"configuration"`
			Address string  `json:"IP"`
			Mask    string  `json:"submask"`
			Gateway *string `json:"defaultGateway"`
			DNS1    *string `json:"dns1IP"`
			DNS2    *string `json:"dns2IP"`
		} `json:"mgmtInterface"`
	}
	if err := d.get(ctx, managementIPv4Path, &reply); err != nil {
		return switches.ManagementIPv4{}, err
	}
	fields := reply.Interface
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
