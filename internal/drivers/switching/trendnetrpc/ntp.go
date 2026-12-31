package trendnetrpc

import (
	"context"
	"encoding/hex"
	"errors"
	"net/netip"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type nativeNTPGeneral struct {
	Mode         number `json:"sntpStatus"`
	PollInterval number `json:"sntpPollInterval"` // minutes
}

type nativeNTPServer struct {
	Role     number `json:"sntpServerType"`
	AddrType number `json:"sntpServerAddrType"`
	Address  string `json:"sntpServerAddr"`
}

func (c *Client) NTP(ctx context.Context) (switches.NTPConfig, error) {
	return readQualified(ctx, c, func(s *session) (switches.NTPConfig, error) {
		if !s.dualBoot {
			if err := s.qualifyNTPUI(ctx); err != nil {
				return switches.NTPConfig{}, err
			}
		}
		return s.readNTP(ctx)
	})
}

func (s *session) readNTP(ctx context.Context) (switches.NTPConfig, error) {
	state, _, err := s.readNTPState(ctx)
	return state, err
}

func (s *session) readNTPState(ctx context.Context) (switches.NTPConfig, []nativeNTPServer, error) {
	var general nativeNTPGeneral
	if err := s.get(ctx, "sntpGeneralGroup", &general); err != nil {
		return switches.NTPConfig{}, nil, err
	}
	var rows []nativeNTPServer
	if err := s.get(ctx, "sntpServerEntry", &rows); err != nil {
		return switches.NTPConfig{}, nil, err
	}
	state, err := decodeNTP(general, rows)
	return state, rows, err
}

func decodeNTP(general nativeNTPGeneral, rows []nativeNTPServer) (switches.NTPConfig, error) {
	state := switches.NTPConfig{Servers: make([]switches.NTPServer, 0, len(rows))}
	switch general.Mode {
	case 1:
		state.Mode = "unicast"
	case 2:
		state.Mode = "local"
	case 3:
		state.Mode = "cloud"
	default:
		return switches.NTPConfig{}, errors.New("unknown TRENDnet clock mode")
	}
	if general.PollInterval >= 1 && general.PollInterval <= 60 {
		state.PollIntervalSeconds = int(general.PollInterval) * 60
	} else if state.Mode == "unicast" {
		return switches.NTPConfig{}, errors.New("invalid TRENDnet SNTP polling interval")
	}
	if rows == nil || len(rows) > 2 {
		return switches.NTPConfig{}, errors.New("invalid TRENDnet SNTP server table")
	}
	roles, hosts := make(map[string]bool), make(map[string]bool)
	for _, row := range rows {
		var role string
		switch row.Role {
		case 1:
			role = "primary"
		case 2:
			role = "secondary"
		default:
			return switches.NTPConfig{}, errors.New("unknown TRENDnet SNTP server role")
		}
		host := row.host()
		key := switches.NTPHostKey(host)
		if key == "" || roles[role] || hosts[key] {
			return switches.NTPConfig{}, errors.New("invalid TRENDnet SNTP server row")
		}
		roles[role], hosts[key] = true, true
		state.Servers = append(state.Servers, switches.NTPServer{Host: host, Role: role})
	}
	slices.SortFunc(state.Servers, func(a, b switches.NTPServer) int { return strings.Compare(a.Role, b.Role) })
	return state, nil
}

func (row nativeNTPServer) host() string {
	data, err := hex.DecodeString(strings.ReplaceAll(row.Address, ":", ""))
	if err != nil {
		return ""
	}
	switch row.AddrType {
	case 1, 2:
		addr, ok := netip.AddrFromSlice(data)
		if ok && (row.AddrType == 1 && addr.Is4() || row.AddrType == 2 && addr.Is6()) {
			return addr.String()
		}
	case 3:
		host := string(data)
		if switches.NTPHostKey(host) != "" {
			return host
		}
	}
	return ""
}
