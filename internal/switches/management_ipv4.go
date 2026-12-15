package switches

import (
	"context"
	"fmt"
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

type ManagementIPv4 struct {
	Interface   string       `json:"interface"`
	Mode        string       `json:"mode"`
	Configured  *IPv4Network `json:"configured,omitempty"`
	Effective   *IPv4Network `json:"effective,omitempty"`
	NameServers []string     `json:"name_servers"`
	DNSEnabled  bool         `json:"dns_enabled"`
}

type ManagementIPv4Reader interface {
	ManagementIPv4(context.Context) (ManagementIPv4, error)
}

// ManagementIPv4Planner validates a change without writing to the switch.
type ManagementIPv4Planner interface {
	PlanManagementIPv4(context.Context, ManagementIPv4Intent) (Result, error)
}

type ManagementIPv4Intent struct {
	Mode        *string         `json:"mode,omitempty"`
	Address     *string         `json:"address,omitempty"`
	Gateway     *string         `json:"gateway,omitempty"`
	NameServers *[]string       `json:"name_servers,omitempty"`
	Expected    *ManagementIPv4 `json:"-"`
}

func IPv4Host(text string) bool {
	addr, err := netip.ParseAddr(text)
	return err == nil && addr.Is4() && addr.IsGlobalUnicast()
}

func (intent ManagementIPv4Intent) Validate() error {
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
