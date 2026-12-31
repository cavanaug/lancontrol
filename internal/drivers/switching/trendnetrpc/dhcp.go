package trendnetrpc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const dhcpBindingChunk = `"chunk-c1d0d938":"aa73532c"`

func (c *Client) DHCPSnoopingBindings(ctx context.Context) ([]switches.DHCPSnoopingBinding, error) {
	return readQualified(ctx, c, func(s *session) ([]switches.DHCPSnoopingBinding, error) {
		if err := s.qualifyLayer2Chunk(ctx, dhcpBindingChunk); err != nil {
			return nil, err
		}
		bindings := []switches.DHCPSnoopingBinding{}
		seen := make(map[switches.DHCPSnoopingBinding]bool)
		const maxBindings = 32768 // Bound paging independently of the device's count.
		err := s.readCountedRows(ctx, "dhcpSnpDbBindingEntry", maxBindings, func(row map[string]json.RawMessage) error {
			var kind, status number
			if json.Unmarshal(row["dhcpSnpDbType"], &kind) != nil || kind < 1 || kind > 3 ||
				json.Unmarshal(row["dhcpSnpDbRowStatus"], &status) != nil || status < 1 || status > 3 {
				return errors.New("invalid TRENDnet DHCP binding type or row status")
			}
			// The native types are Static (1), Learning (2), and Dynamic (3).
			// The typed resource lists only established dynamic IPv4 bindings.
			if kind != 3 || status != 1 {
				return nil
			}
			var vlan, index number
			var address, hardware string
			if json.Unmarshal(row["dhcpSnpDbVlanId"], &vlan) != nil || !validVID(int(vlan)) ||
				json.Unmarshal(row["dhcpSnpDbPort"], &index) != nil || index < 1 || int(index) > s.profile.ports+s.profile.lags ||
				json.Unmarshal(row["dhcpSnpDbIPAddr"], &address) != nil || json.Unmarshal(row["dhcpSnpDbMacAddr"], &hardware) != nil {
				return errors.New("invalid TRENDnet DHCP binding row")
			}
			if len(address) == 47 && validIPv6BindingOctets(address) {
				return nil
			}
			ip := decodeIPv4HexAddress(address)
			mac, err := net.ParseMAC(hardware)
			if !ip.IsValid() || ip.IsUnspecified() || err != nil || len(mac) != 6 || mac[0]&1 != 0 {
				return errors.New("invalid TRENDnet DHCP binding IP or MAC address")
			}
			port := strconv.Itoa(int(index))
			if int(index) > s.profile.ports {
				port = "po" + strconv.Itoa(int(index)-s.profile.ports)
			}
			binding := switches.DHCPSnoopingBinding{VLAN: int(vlan), Port: port, MAC: mac.String(), IP: ip.String()}
			if seen[binding] {
				return errors.New("duplicate TRENDnet DHCP binding")
			}
			seen[binding] = true
			bindings = append(bindings, binding)
			return nil
		})
		if err != nil {
			return nil, err
		}
		return bindings, nil
	})
}

func validIPv6BindingOctets(value string) bool {
	parts := strings.Split(value, ":")
	if len(parts) != 16 {
		return false
	}
	for _, part := range parts {
		if len(part) != 2 {
			return false
		}
	}
	_, err := hex.DecodeString(strings.Join(parts, ""))
	return err == nil
}
