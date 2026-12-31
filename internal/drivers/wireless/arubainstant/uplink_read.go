package arubainstant

import (
	"context"
	"net/netip"
	"strings"
)

func (ap *AP) ManagementUplink(ctx context.Context) (string, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	local, err := ap.displayMember(ctx)
	if err != nil {
		return "", err
	}
	out, err := ap.command(ctx, "Read uplink status", "show uplink status")
	if err != nil {
		return "", err
	}
	port, ok := instantActiveWire(out, local.address)
	if !ok {
		return "", instantReadUnavailable("did not verify the active management uplink")
	}
	return port, nil
}

func instantActiveWire(raw string, local netip.Addr) (string, bool) {
	lines := instantLines(raw)
	uplink := instantUplinkTable(lines, "Uplink Table", "Type VLAN State Reach State Prio In Use Interface IP Mask GW Sent Lost Cont lost")
	ports := instantUplinkTable(lines, "Wired Port Table", "Port State Type Bonding(Admin/Oper/Active)")
	if len(uplink) == 0 || len(ports) != 2 {
		return "", false
	}
	selected, ethernet := 0, false
	for _, row := range uplink {
		if len(row) != 13 || row[5] != "Yes" && row[5] != "No" {
			return "", false
		}
		if row[5] == "Yes" {
			selected++
			if row[0] == "Ethernet" {
				ethernet = true
				address, err := netip.ParseAddr(row[7])
				if err != nil || address != local || row[2] != "UP" || row[6] != "br0" {
					return "", false
				}
			}
		}
	}
	if selected > 1 {
		return "", false
	}
	seen := map[string]bool{}
	var active []string
	for _, row := range ports {
		if len(row) != 4 || row[0] != "eth0" && row[0] != "eth1" || seen[row[0]] || row[1] != "UP" && row[1] != "DOWN" {
			return "", false
		}
		seen[row[0]] = true
		bond := strings.Split(row[3], "/")
		if len(bond) != 3 {
			return "", false
		}
		for _, value := range bond {
			if value != "Yes" && value != "No" {
				return "", false
			}
		}
		if bond[2] == "Yes" {
			if row[1] != "UP" || row[2] != "WAN" || bond[0] != "Yes" || bond[1] != "Yes" {
				return "", false
			}
			active = append(active, row[0])
		}
	}
	if ethernet && len(active) == 1 {
		return active[0], true
	}
	return "", true
}

func instantUplinkTable(lines []string, title, header string) [][]string {
	var rows [][]string
	found := false
	for i, line := range lines {
		if line != title {
			continue
		}
		if found || i+3 >= len(lines) || !divider.MatchString(lines[i+1]) || !divider.MatchString(lines[i+3]) || strings.Join(strings.Fields(lines[i+2]), " ") != header {
			return nil
		}
		found = true
		for _, row := range lines[i+4:] {
			if row == "Wired Port Table" {
				break
			}
			rows = append(rows, strings.Fields(row))
		}
	}
	return rows
}
