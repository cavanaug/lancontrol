package arubainstant

import (
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

var errWiredStatus = errors.New("Aruba Instant returned incomplete or inconsistent wired port status")

// parseWiredPortStatus joins show port status to show port status details by
// the AP-515's native ethN and IF Index N. Use only after exact Standalone
// profile admission. Neither port media type nor a wired profile is a source
// of configured speed, effective VLAN membership, or management port identity.
func parseWiredPortStatus(status, details string) ([]switches.PortStatus, error) {
	layout := [...]struct {
		id, media string
		maxMbps   int
	}{{"eth0", "2.5GE", 2500}, {"eth1", "GE", 1000}, {"eth2", "USB", 0}}
	statusRows := wiredStatusRows(status, "Port Status", "Port Type Admin-State Oper-State STP-State Dot3az Loop-Protect Storm-Control Loop-Detection-TX Loop-Detection-RX")
	detailRows := wiredStatusRows(details, "Swarm Port Stats", "Mac Address AP IF Index Frames [in] Frames [out] Bytes [in] Bytes [out] Speed Duplex Link")
	if len(statusRows) != len(layout) || len(detailRows) != len(layout) {
		return nil, errWiredStatus
	}

	var basic [len(layout)][]string
	for _, row := range statusRows {
		if len(row) != 10 {
			return nil, errWiredStatus
		}
		for i, port := range layout {
			if row[0] == port.id {
				if basic[i] != nil || row[1] != port.media {
					return nil, errWiredStatus
				}
				basic[i] = row
				break
			}
		}
	}

	var detail [len(layout)][]string
	var apID string
	for _, row := range detailRows {
		if len(row) != 10 {
			return nil, errWiredStatus
		}
		i, err := strconv.Atoi(row[2])
		if err != nil || i < 0 || i >= len(layout) || row[2] != strconv.Itoa(i) || detail[i] != nil {
			return nil, errWiredStatus
		}
		mac, err := net.ParseMAC(row[0])
		if err != nil || len(mac) != 6 {
			return nil, errWiredStatus
		}
		if apID == "" {
			apID = row[1]
		} else if apID != row[1] {
			return nil, errWiredStatus
		}
		detail[i] = row
	}

	ports := make([]switches.PortStatus, 0, 2)
	for i, port := range layout {
		if basic[i] == nil || detail[i] == nil {
			return nil, errWiredStatus
		}
		if port.media == "USB" {
			continue
		}
		admin, link := basic[i][2], basic[i][3]
		if (admin != "up" && admin != "down") || (link != "up" && link != "down") || link != detail[i][9] {
			return nil, errWiredStatus
		}
		row := switches.PortStatus{Port: port.id, Admin: admin, Enabled: new(admin == "up"), LinkUp: new(link == "up")}
		if *row.LinkUp {
			speed, ok := strings.CutSuffix(detail[i][7], "Mbps")
			mbps, err := strconv.Atoi(speed)
			if !ok || err != nil || mbps <= 0 || mbps > port.maxMbps || speed != strconv.Itoa(mbps) {
				return nil, errWiredStatus
			}
			switch detail[i][8] {
			case "full":
				row.Negotiated = speed + " Mbps Full"
			case "half":
				row.Negotiated = speed + " Mbps Half"
			default:
				return nil, errWiredStatus
			}
		}
		ports = append(ports, row)
	}
	return ports, nil
}

// wiredStatusRows accepts the complete, echo/prompt-free command body with
// the qualified stock columns. Do not silently skip trailing or extra rows.
func wiredStatusRows(raw, title, header string) [][]string {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) < 4 || strings.TrimSpace(lines[0]) != title ||
		strings.Join(strings.Fields(lines[2]), " ") != header {
		return nil
	}
	for _, i := range []int{1, 3} {
		if line := strings.Join(strings.Fields(lines[i]), ""); line == "" || strings.Trim(line, "-") != "" {
			return nil
		}
	}
	rows := make([][]string, 0, len(lines)-4)
	for _, line := range lines[4:] {
		rows = append(rows, strings.Fields(line))
	}
	return rows
}
