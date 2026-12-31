package trendnetrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const igmpSettingsChunk = `"chunk-2d229457":"5ca63897"`

func (c *Client) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	return readQualified(ctx, c, func(s *session) ([]switches.MulticastGroup, error) {
		if err := s.qualifyLayer2Chunk(ctx, igmpSettingsChunk); err != nil {
			return nil, err
		}
		return s.multicastGroups(ctx, false)
	})
}

func (c *Client) MLDGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	return readQualified(ctx, c, func(s *session) ([]switches.MulticastGroup, error) {
		if err := s.qualifyLayer2Chunk(ctx, mldSettingsChunk); err != nil {
			return nil, err
		}
		return s.multicastGroups(ctx, true)
	})
}

func (s *session) multicastGroups(ctx context.Context, ipv6 bool) ([]switches.MulticastGroup, error) {
	template, prefix := "igsVlanMcastMacFwdEntry", "vlanMcastMacFwd"
	if ipv6 {
		template, prefix = "mldVlanMcastMacFwdEntry", "mldVlanMcastMacFwd"
	}
	type groupKey struct {
		vlan    int
		address string
	}
	groups := []switches.MulticastGroup{}
	seen := make(map[groupKey]bool)
	// The native settings table shares 256 entries with static multicast.
	err := s.readCountedRows(ctx, template, 256, func(row map[string]json.RawMessage) error {
		var vlan number
		var address, bitmap string
		if json.Unmarshal(row[prefix+"VlanId"], &vlan) != nil || !validVID(int(vlan)) ||
			json.Unmarshal(row[prefix+"GroupAddress"], &address) != nil ||
			json.Unmarshal(row[prefix+"PortList"], &bitmap) != nil {
			return errors.New("invalid TRENDnet multicast group row")
		}
		address, ok := multicastAddress(address, ipv6)
		ports, err := decodePorts(bitmap, s.profile.ports, s.profile.vlanBitmapBytes)
		key := groupKey{int(vlan), address}
		if !ok || err != nil || seen[key] {
			return errors.New("invalid TRENDnet multicast group address or member ports")
		}
		seen[key] = true
		for _, port := range ports {
			groups = append(groups, switches.MulticastGroup{VLAN: int(vlan), Address: address, Port: strconv.Itoa(port)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return groups, nil
}

func (s *session) readCountedRows(ctx context.Context, template string, limit int, accept func(map[string]json.RawMessage) error) error {
	const pageSize = 20
	total := 1
	for first := 1; first <= total; first += pageSize {
		var raw json.RawMessage
		if err := s.get(ctx, template, &raw, first, first+pageSize-1); err != nil {
			return err
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rows); err != nil {
			var empty struct{ Count *number }
			if first == 1 && json.Unmarshal(raw, &empty) == nil && empty.Count != nil && *empty.Count == 0 {
				return nil
			}
			return fmt.Errorf("invalid TRENDnet %s table", template)
		}
		if first == 1 && len(rows) == 0 {
			return nil
		}
		var count number
		if len(rows) == 0 || json.Unmarshal(rows[0]["Count"], &count) != nil || count < 1 || int(count) > limit {
			return fmt.Errorf("invalid TRENDnet %s row count", template)
		}
		if first == 1 {
			total = int(count)
		}
		if int(count) != total || len(rows) != min(pageSize, total-first+1) {
			return fmt.Errorf("TRENDnet %s table changed or returned an incomplete page", template)
		}
		for _, row := range rows {
			if err := accept(row); err != nil {
				return err
			}
		}
	}
	return nil
}

func multicastAddress(value string, ipv6 bool) (string, bool) {
	if ip, err := netip.ParseAddr(value); err == nil {
		return ip.String(), ip.IsMulticast() && ip.Is4() != ipv6 && ip.Zone() == ""
	}
	mac, err := net.ParseMAC(value)
	if err != nil || len(mac) != 6 {
		return "", false
	}
	if ipv6 {
		return mac.String(), mac[0] == 0x33 && mac[1] == 0x33
	}
	return mac.String(), mac[0] == 0x01 && mac[1] == 0x00 && mac[2] == 0x5e && mac[3] < 0x80
}
