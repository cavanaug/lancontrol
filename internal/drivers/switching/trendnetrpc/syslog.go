package trendnetrpc

import (
	"context"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const syslogSettingsChunk = `"chunk-3ca86e54":"cd264916"`

func (c *Client) Syslog(ctx context.Context) (switches.SyslogConfig, error) {
	return readQualified(ctx, c, func(s *session) (switches.SyslogConfig, error) {
		if !s.dualBoot {
			return switches.SyslogConfig{}, ErrUnsupportedProfile
		}
		if err := s.qualifyLayer2Chunk(ctx, syslogSettingsChunk); err != nil {
			return switches.SyslogConfig{}, err
		}
		var row struct {
			Status  *number `json:"syslogLogSrvStatus"`
			Family  *number `json:"syslogLogSrvIpType"`
			Address string  `json:"syslogLogSrvIpAddr"`
			Level   *number `json:"syslogLogSrvLevel"`
		}
		if err := s.get(ctx, "syslogLogSrv", &row); err != nil {
			return switches.SyslogConfig{}, err
		}
		// Native Alert, Critical, Warning and Info map to syslog severity codes.
		severities := [...]int{1, 2, 4, 6}
		if row.Status == nil || (*row.Status != 1 && *row.Status != 2) ||
			row.Family == nil || (*row.Family != 1 && *row.Family != 2) ||
			row.Level == nil || *row.Level < 0 || int(*row.Level) >= len(severities) {
			return switches.SyslogConfig{}, errors.New("invalid or incomplete TRENDnet remote syslog settings")
		}
		host, err := syslogAddress(row.Address, *row.Family == 1)
		if err != nil {
			return switches.SyslogConfig{}, err
		}
		config := switches.SyslogConfig{Enabled: new(*row.Status == 1), Destinations: []switches.SyslogDestination{}}
		if !host.IsUnspecified() {
			// The server row does not report a destination port or transport.
			config.Destinations = append(config.Destinations, switches.SyslogDestination{
				Host: host.String(), Severity: new(severities[*row.Level]),
			})
		}
		return config, nil
	})
}

func syslogAddress(value string, ipv4 bool) (netip.Addr, error) {
	invalid := errors.New("invalid TRENDnet remote syslog address")
	octets := strings.Split(value, ":")
	width := 16
	if ipv4 {
		width = 4
	}
	if len(octets) != width {
		return netip.Addr{}, invalid
	}
	for _, octet := range octets {
		if len(octet) != 2 {
			return netip.Addr{}, invalid
		}
	}
	raw, err := hex.DecodeString(strings.Join(octets, ""))
	if err != nil {
		return netip.Addr{}, invalid
	}
	address, ok := netip.AddrFromSlice(raw)
	if !ok {
		return netip.Addr{}, invalid
	}
	return address, nil
}
