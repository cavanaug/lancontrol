package arubainstant

import (
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

var (
	spacing    = regexp.MustCompile(`\s{2,}`)
	divider    = regexp.MustCompile(`^[-\t ]+$`)
	apCount    = regexp.MustCompile(`(?m)^([0-9]+) Access Points?\s*$`)
	bssCount   = regexp.MustCompile(`(?m)^Num APs:\s*([0-9]+)\s*$`)
	chPattern  = regexp.MustCompile(`^([0-9]{1,3})(?:[A-Za-z+\-]+)?(?:\*)?$`)
	phyPattern = regexp.MustCompile(`^(2\.4|5)GHz/([A-Z0-9]+)/([0-9]{2,3})MHz$`)
	bssPattern = regexp.MustCompile(`^([0-9a-fA-F:]+)\s+(.*?)\s+(\S+/\S+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(ap)\s+(\d+)\s+(\S+)\s+\S+\s+\S+(?:\s+\S+)?\s*$`)
)

func badInventory() error {
	return wireless.OperationFailed("Aruba Instant returned incomplete or inconsistent inventory")
}

// table reads the contiguous tabular rows between the stock heading/underline
// and the first blank line. Column boundaries in show network are two or more
// spaces; ambiguous rows (including ambiguous spaces in a name) fail closed.
func table(raw, header string) (columns []string, rows []string, err error) {
	lines := strings.Split(raw, "\n")
	for i := range lines {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), header) {
			continue
		}
		if i+1 >= len(lines) || !divider.MatchString(strings.TrimSpace(lines[i+1])) {
			break
		}
		for _, line := range lines[i+2:] {
			if line = strings.TrimSpace(line); line == "" {
				break
			}
			rows = append(rows, line)
		}
		return spacing.Split(strings.TrimSpace(lines[i]), -1), rows, nil
	}
	return nil, nil, badInventory()
}

func uniqueCount(re *regexp.Regexp, raw string) int {
	matches := re.FindAllStringSubmatch(raw, -1)
	if len(matches) != 1 {
		return -1
	}
	n, err := strconv.Atoi(matches[0][1])
	if err != nil {
		return -1
	}
	return n
}

type localAP struct {
	name     string
	serial   string
	address  netip.Addr
	channels [2]*int
}

func parseLocalAP(raw string) (localAP, error) {
	cols, rows, err := table(raw, "Name ")
	if err != nil || uniqueCount(apCount, raw) != 1 || len(rows) != 1 {
		return localAP{}, badInventory()
	}
	fields := spacing.Split(rows[0], -1)
	if len(fields) != len(cols) {
		return localAP{}, badInventory()
	}
	var member localAP
	for i, col := range cols {
		switch col {
		case "Name":
			member.name = fields[i]
		case "Serial #":
			if token := fields[i]; token != "-" && token != "N/A" && len(strings.Fields(token)) == 1 {
				member.serial = token
			}
		case "IP Address":
			if !strings.HasSuffix(fields[i], "*") {
				return localAP{}, badInventory()
			}
			member.address, _ = netip.ParseAddr(strings.TrimSuffix(fields[i], "*"))
		case "Type":
			if fields[i] != "515(indoor)" && fields[i] != "515" {
				return localAP{}, badInventory()
			}
		case "radio0 Channel", "radio1 Channel":
			n := int(col[5] - '0')
			if fields[i] != "-" {
				ch, err := channel(fields[i], radioBand(n))
				if err != nil {
					return localAP{}, err
				}
				member.channels[n] = &ch
			}
		}
	}
	if !member.address.IsValid() || member.name == "" || !slices.Contains(cols, "Type") || !slices.Contains(cols, "radio0 Channel") || !slices.Contains(cols, "radio1 Channel") {
		return localAP{}, badInventory()
	}
	return member, nil
}

func radioBand(n int) wireless.Band {
	if n == 0 {
		return wireless.Band5GHz
	}
	return wireless.Band2GHz
}

func radioID(band wireless.Band) string {
	if band == wireless.Band5GHz {
		return "radio0"
	}
	return "radio1"
}

func channel(raw string, band wireless.Band) (int, error) {
	m := chPattern.FindStringSubmatch(raw)
	if len(m) != 0 {
		n, _ := strconv.Atoi(m[1])
		if band == wireless.Band2GHz && n >= 1 && n <= 14 || band == wireless.Band5GHz && n >= 32 && n <= 177 {
			return n, nil
		}
	}
	return 0, badInventory()
}

func frequency(ch int, band wireless.Band) int {
	if band == wireless.Band2GHz {
		if ch == 14 {
			return 2484
		}
		return 2407 + 5*ch
	}
	return 5000 + 5*ch
}

type activeBSS struct {
	ssid, mac, phy string
	band           wireless.Band
	channel, width int
}

func parseBSS(raw string, member localAP) ([]activeBSS, error) {
	_, rows, err := table(raw, "bss ")
	if err != nil {
		return nil, err
	}
	result := make([]activeBSS, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		// On an empty table the footer can immediately follow the header.
		if strings.HasPrefix(row, "Num APs:") && len(result) == 0 && uniqueCount(bssCount, raw) == 0 {
			break
		}
		m := bssPattern.FindStringSubmatch(row)
		if len(m) == 0 || m[9] != member.name || m[4] != member.address.String() {
			return nil, badInventory()
		}
		mac, err := net.ParseMAC(m[1])
		if err != nil || len(mac) != 6 || seen[mac.String()] || m[2] == "" {
			return nil, badInventory()
		}
		shape := phyPattern.FindStringSubmatch(m[5])
		if len(shape) == 0 {
			return nil, badInventory()
		}
		band := wireless.Band(shape[1] + "ghz")
		width, _ := strconv.Atoi(shape[3])
		ch, err := channel(strings.SplitN(m[6], "/", 2)[0], band)
		if err != nil || !slices.Contains([]int{20, 40, 80, 160}, width) || band == wireless.Band2GHz && width > 40 {
			return nil, badInventory()
		}
		seen[mac.String()] = true
		result = append(result, activeBSS{ssid: m[2], mac: mac.String(), band: band, phy: shape[2], channel: ch, width: width})
	}
	if len(result) != uniqueCount(bssCount, raw) {
		return nil, badInventory()
	}
	return result, nil
}

func (member localAP) radios(bsses []activeBSS) ([]wireless.Radio, error) {
	out := make([]wireless.Radio, 0, 2)
	for i, ch := range member.channels {
		band := radioBand(i)
		r := wireless.Radio{ID: radioID(band), Band: band}
		if ch != nil {
			r.Channel = new(*ch)
			mhz := frequency(*ch, band)
			r.FrequencyMHz = &mhz
		}
		for _, b := range bsses {
			if b.band != band {
				continue
			}
			if ch == nil || b.channel != *ch || r.WidthMHz != nil && (*r.WidthMHz != b.width || r.PHY != b.phy) {
				return nil, badInventory()
			}
			up := true
			r.Up, r.WidthMHz, r.PHY = &up, &b.width, b.phy
		}
		out = append(out, r)
	}
	return out, nil
}

func parseNetworks(raw string, bsses []activeBSS) ([]wireless.WLANState, error) {
	cols, rows, err := table(raw, "Profile Name ")
	if err != nil || len(cols) < 12 || !slices.Equal(cols[:12], []string{"Profile Name", "ESSID", "Clients", "Type", "Band", "Authentication Method", "Key Management", "IP Assignment", "Status", "Zone", "Coding", "Active"}) {
		return nil, badInventory()
	}
	out := make([]wireless.WLANState, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		fields := spacing.Split(row, -1)
		if len(fields) != len(cols) || seen[fields[1]] || fields[1] == "" {
			return nil, badInventory()
		}
		w := wireless.WLANState{SSID: fields[1], Instances: []wireless.Instance{}}
		for _, band := range strings.Split(fields[4], ",") {
			b := wireless.Band(band)
			if b != wireless.Band2GHz && b != wireless.Band5GHz || slices.Contains(w.Bands, b) {
				return nil, badInventory()
			}
			w.Bands = append(w.Bands, b)
		}
		if fields[5] == "None" && fields[6] == "WPA2-AES" {
			w.Security = wireless.WPA2
		} else {
			w.NativeSecurity = fields[5] + " / " + fields[6]
		}
		for _, b := range bsses {
			if b.ssid != w.SSID {
				continue
			}
			if fields[8] != "Enabled" || fields[11] != "Yes" || !slices.Contains(w.Bands, b.band) {
				return nil, badInventory()
			}
			mhz, width := frequency(b.channel, b.band), b.width
			w.Instances = append(w.Instances, wireless.Instance{RadioID: radioID(b.band), Band: b.band, BSSID: b.mac, FrequencyMHz: &mhz, WidthMHz: &width, Networks: []string{}})
		}
		seen[w.SSID] = true
		out = append(out, w)
	}
	for _, b := range bsses {
		if !seen[b.ssid] {
			return nil, badInventory()
		}
	}
	return out, nil
}
