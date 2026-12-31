package arubainstant

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (ap *AP) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if _, err := ap.localInventory(ctx); err != nil {
		return nil, err
	}
	neighbors := []switches.Neighbor{}
	for _, port := range []string{"eth0", "eth1"} {
		raw, err := ap.command(ctx, "Read LLDP neighbors", "show ap debug lldp neighbor interface "+port+" detail")
		if err != nil {
			return nil, err
		}
		rows, ok := parseInstantLLDPDetails(raw, port)
		if !ok {
			return nil, instantReadUnavailable("did not return consistent LLDP neighbor details")
		}
		neighbors = append(neighbors, rows...)
	}
	return neighbors, nil
}

func parseInstantLLDPDetails(raw, port string) ([]switches.Neighbor, bool) {
	lines := instantLines(raw)
	if len(lines) == 0 {
		return nil, false
	}
	count, ok := strings.CutPrefix(lines[0], "Interface: "+port+", Number of neighbors: ")
	n, err := strconv.Atoi(count)
	if !ok || err != nil || n < 0 || strconv.Itoa(n) != count || n > len(lines)-1 {
		return nil, false
	}
	rows := make([]switches.Neighbor, 0, n)
	seen := map[[2]string]bool{}
	for i := 1; i < len(lines); {
		if !divider.MatchString(lines[i]) {
			return nil, false
		}
		start := i + 1
		i = start
		for i < len(lines) && !divider.MatchString(lines[i]) {
			i++
		}
		peer, ok := parseInstantLLDPPeer(lines[start:i], port)
		key := [2]string{peer.ChassisID, peer.RemotePort}
		if !ok || seen[key] {
			return nil, false
		}
		seen[key] = true
		rows = append(rows, peer)
	}
	return rows, len(rows) == n
}

func parseInstantLLDPPeer(lines []string, port string) (peer switches.Neighbor, ok bool) {
	peer.LocalPort = port
	var fixed uint16
	const required = (1 << 9) - 1
	for i := 0; i < len(lines); i++ {
		label, value, hasColon := strings.Cut(lines[i], ":")
		if strings.ContainsFunc(lines[i], unicode.IsControl) {
			return peer, false
		}
		if !hasColon {
			if lines[i] == "802.3 Power via MDI not advertised" || lines[i] == "802.3az EEE not advertised" {
				continue
			}
			return peer, false
		}
		value = strings.TrimSpace(value)
		var bit uint16
		switch strings.TrimSpace(label) {
		case "Chassis id":
			bit = 1
			id, addr, found := strings.Cut(value, ", Management address: ")
			peer.ChassisID = strings.TrimSpace(id)
			if peer.ChassisID == "" || !found {
				return peer, false
			}
			if !lldpNotAdvertised(addr) {
				ip, err := netip.ParseAddr(addr)
				if err != nil || ip.Zone() != "" || ip.IsUnspecified() {
					return peer, false
				}
				peer.ManagementAddresses = []string{ip.String()}
			}
		case "Interface description":
			bit = 2
			const marker = ", ID: "
			// Split at the final ID marker, not a substring of the peer's description.
			at := strings.LastIndex(value, marker)
			if at < 0 {
				return peer, false
			}
			id := value[at+len(marker):]
			id, _, _ = strings.Cut(id, ", MTU: ")
			peer.RemotePort = strings.TrimSpace(id)
			if peer.RemotePort == "" {
				return peer, false
			}
		case "Last Update":
			bit = 4
		case "Time to live":
			bit = 8
		case "System capabilities":
			bit = 16
			peer.SupportedCapabilities = instantLLDPCapabilities(value)
		case "Enabled capabilities":
			bit = 32
			peer.EnabledCapabilities = instantLLDPCapabilities(value)
		case "System name":
			bit = 64
			if !lldpNotAdvertised(value) {
				peer.SystemName = value
			}
		case "System description":
			bit = 128
			if value == "" && i+1 < len(lines) && !strings.HasPrefix(lines[i+1], "Link aggregation id:") {
				i++
				value = lines[i]
			}
			if strings.ContainsFunc(value, unicode.IsControl) {
				return peer, false
			}
			if !lldpNotAdvertised(value) {
				peer.SystemDescription = value
			}
		case "Link aggregation id":
			bit = 256
		case "Auto negotiation", "Autoneg capability", "Media attached unit type", "VLAN":
		default:
			// Optional MAC/PHY and power TLVs are not projected to this resource.
			if !strings.HasPrefix(label, "802.3") && !strings.HasPrefix(label, "10Base-") && !strings.HasPrefix(label, "100Base-") && !strings.HasPrefix(label, "1000Base-") {
				return peer, false
			}
		}
		if bit != 0 && fixed&bit != 0 {
			return peer, false
		}
		fixed |= bit
	}
	return peer, fixed == required
}

func lldpNotAdvertised(value string) bool {
	return value == "" || value == "-" || strings.EqualFold(value, "not advertised")
}

func instantLLDPCapabilities(value string) []string {
	if lldpNotAdvertised(value) {
		return nil
	}
	fields := strings.Split(value, ",")
	for i := range fields {
		fields[i] = strings.TrimSpace(fields[i])
	}
	return fields
}
