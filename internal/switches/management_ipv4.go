package switches

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
)

const (
	IPv4Static = "static"
	IPv4DHCP   = "dhcp"
)

type IPv4Network struct {
	Address string `json:"address,omitempty"`
	Gateway string `json:"gateway,omitempty"`
}

// PlanManagementAddress validates the common static/DHCP form used by switches
// with a single management interface and no writable resolver settings.
func PlanManagementAddress(intent ManagementIPv4Intent, before ManagementIPv4) (ManagementIPv4, error) {
	if err := intent.Validate(); err != nil {
		return ManagementIPv4{}, err
	}
	if intent.NameServers != nil {
		return ManagementIPv4{}, ErrUnsupported
	}
	if intent.Expected != nil && !before.SameConfiguration(*intent.Expected) {
		return ManagementIPv4{}, fmt.Errorf("%w: management IPv4 settings changed", ErrConflict)
	}
	after := intent.Candidate(before)
	switch after.Mode {
	case IPv4DHCP:
		if intent.Address != nil || intent.Gateway != nil {
			return ManagementIPv4{}, fmt.Errorf("%w: select static mode to set the address or gateway", ErrInvalidRequest)
		}
	case IPv4Static:
		prefix, err := netip.ParsePrefix(after.Configured.Address)
		if err != nil || prefix.Bits() < 1 || prefix.Bits() > 30 || !IPv4Host(prefix.Addr().String()) {
			return ManagementIPv4{}, fmt.Errorf("%w: static mode requires a usable IPv4 address with a /1 to /30 prefix", ErrInvalidRequest)
		}
		mask := net.CIDRMask(prefix.Bits(), 32)
		network := prefix.Masked().Addr().As4()
		for i := range network {
			network[i] |= ^mask[i]
		}
		broadcast := netip.AddrFrom4(network)
		if prefix.Addr() == prefix.Masked().Addr() || prefix.Addr() == broadcast {
			return ManagementIPv4{}, fmt.Errorf("%w: static address is the network or broadcast address", ErrInvalidRequest)
		}
		if after.Configured.Gateway != "" {
			gateway, err := netip.ParseAddr(after.Configured.Gateway)
			if err != nil || !prefix.Contains(gateway) || gateway == prefix.Addr() ||
				gateway == prefix.Masked().Addr() || gateway == broadcast {
				return ManagementIPv4{}, fmt.Errorf("%w: gateway must be a different usable host on the management subnet", ErrInvalidRequest)
			}
		}
	default:
		return ManagementIPv4{}, ErrUnsupported
	}
	return after, nil
}

// FinishManagementIPv4 reports the evidence after a write attempt. A driver
// must report a positively identified wrong device or affected native settings
// as a conflict so an acknowledgment cannot hide contradictory readback.
func FinishManagementIPv4(before, desired, actual ManagementIPv4, acknowledged bool, readErr error) (Result, error) {
	switch {
	case readErr == nil && actual.SameConfiguration(desired):
		return Result{Changed: true, Before: before, After: actual, Verification: IPv4Verified}, nil
	case readErr == nil || errors.Is(readErr, ErrConflict):
		return Result{}, fmt.Errorf("%w: management IPv4 readback contradicted the change", ErrApplyUncertain)
	case acknowledged:
		return Result{Changed: true, Before: before, Verification: IPv4Acknowledged}, nil
	default:
		return Result{}, fmt.Errorf("%w: management IPv4 write was neither acknowledged nor verified", ErrApplyUncertain)
	}
}

// ManagementIPv4Destination derives the readback target and native IPv4 form
// values after PlanManagementAddress validated the candidate. An empty
// destination means to check the current connection.
func ManagementIPv4Destination(intent ManagementIPv4Intent, before, after ManagementIPv4) (destination, address, mask, gateway string) {
	if after.Configured == nil {
		return intent.VerifyAddress, "", "", ""
	}
	prefix := netip.MustParsePrefix(after.Configured.Address)
	address = prefix.Addr().String()
	destination = address
	if before.Configured != nil && netip.MustParsePrefix(before.Configured.Address).Addr() == prefix.Addr() {
		destination = ""
	}
	gateway = after.Configured.Gateway
	if gateway == "" {
		gateway = "0.0.0.0"
	}
	return destination, address, net.IP(net.CIDRMask(prefix.Bits(), 32)).String(), gateway
}

type ManagementIPv4 struct {
	Interface   string       `json:"interface"`
	Mode        string       `json:"mode"`
	Configured  *IPv4Network `json:"configured,omitempty"`
	Effective   *IPv4Network `json:"effective,omitempty"`
	NameServers []string     `json:"name_servers"`
	DNSEnabled  bool         `json:"dns_enabled"`
	VLAN        int          `json:"-"` // Native VLAN binding when reported separately from Interface.
}

type ManagementIPv4Reader interface {
	ManagementIPv4(context.Context) (ManagementIPv4, error)
}

// ManagementIPv4Planner validates a change without writing to the switch.
type ManagementIPv4Planner interface {
	PlanManagementIPv4(context.Context, ManagementIPv4Intent) (Result, error)
}

type ManagementIPv4Writer interface {
	ApplyManagementIPv4(context.Context, ManagementIPv4Intent) (Result, error)
}

const (
	IPv4Verified     = "verified"
	IPv4Acknowledged = "acknowledged"
)

type ManagementIPv4Intent struct {
	Mode          *string         `json:"mode,omitempty"`
	Address       *string         `json:"address,omitempty"`
	Gateway       *string         `json:"gateway,omitempty"`
	NameServers   *[]string       `json:"name_servers,omitempty"`
	Expected      *ManagementIPv4 `json:"-"`
	VerifyAddress string          `json:"-"`
}

func IPv4Host(text string) bool {
	addr, err := netip.ParseAddr(text)
	return err == nil && addr.Is4() && addr.IsGlobalUnicast()
}

func (intent ManagementIPv4Intent) Validate() error {
	if intent.VerifyAddress != "" && (!IPv4Host(intent.VerifyAddress) || intent.Mode == nil || *intent.Mode != IPv4DHCP) {
		return fmt.Errorf("%w: a verification address must be an IPv4 host used with DHCP mode", ErrInvalidRequest)
	}
	if intent.Mode == nil && intent.Address == nil && intent.Gateway == nil && intent.NameServers == nil {
		return fmt.Errorf("%w: specify a management IPv4 setting", ErrInvalidRequest)
	}
	if intent.Mode != nil {
		switch *intent.Mode {
		case IPv4Static:
		case IPv4DHCP:
			if intent.Address != nil || intent.Gateway != nil {
				return fmt.Errorf("%w: DHCP cannot be combined with a static address or gateway", ErrInvalidRequest)
			}
		default:
			return fmt.Errorf("%w: expected static or dhcp mode", ErrInvalidRequest)
		}
	}
	if intent.Address != nil {
		prefix, err := netip.ParsePrefix(*intent.Address)
		if err != nil || !IPv4Host(prefix.Addr().String()) {
			return fmt.Errorf("%w: expected an IPv4 host address with a prefix length", ErrInvalidRequest)
		}
	}
	if intent.Gateway != nil && *intent.Gateway != "" && !IPv4Host(*intent.Gateway) {
		return fmt.Errorf("%w: expected an IPv4 gateway or an empty string to clear it", ErrInvalidRequest)
	}
	if intent.NameServers != nil {
		seen := make(map[string]bool)
		for _, address := range *intent.NameServers {
			if !IPv4Host(address) || seen[address] {
				return fmt.Errorf("%w: expected distinct IPv4 name servers", ErrInvalidRequest)
			}
			seen[address] = true
		}
	}
	return nil
}

// SameConfiguration ignores effective addresses, which can change on DHCP renewal.
func (m ManagementIPv4) SameConfiguration(other ManagementIPv4) bool {
	return m.sameInterfaceConfig(other) && m.DNSEnabled == other.DNSEnabled &&
		slices.Equal(m.NameServers, other.NameServers)
}

func (m ManagementIPv4) sameInterfaceConfig(other ManagementIPv4) bool {
	if m.Interface != other.Interface || m.Mode != other.Mode {
		return false
	}
	if m.Configured == nil || other.Configured == nil {
		return m.Configured == other.Configured
	}
	return *m.Configured == *other.Configured
}

// Candidate overlays the draft without assuming any future effective address.
func (intent ManagementIPv4Intent) Candidate(before ManagementIPv4) ManagementIPv4 {
	after := before
	if intent.Mode != nil {
		after.Mode = *intent.Mode
	}
	if after.Mode == IPv4Static {
		var network IPv4Network
		if before.Configured != nil {
			network = *before.Configured
		}
		if intent.Address != nil {
			network.Address = *intent.Address
		}
		if intent.Gateway != nil {
			network.Gateway = *intent.Gateway
		}
		after.Configured = &network
	} else {
		after.Configured = nil
	}
	if !after.sameInterfaceConfig(before) {
		after.Effective = nil
	}
	if intent.NameServers != nil {
		after.NameServers = append([]string{}, (*intent.NameServers)...)
	}
	return after
}
