package arubainstant

import (
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const (
	showAllowedChannels = "show ap allowed-channels"
	showAPMonitor       = "show ap monitor ap-list"
	showClients         = "show clients"
)

var (
	decimalChannel = regexp.MustCompile(`^[0-9]{1,3}$`)
	monitorStart   = regexp.MustCompile(`(?m)^Start:[ \t]*([0-9]+)[ \t\r]*$`)
	monitorLength  = regexp.MustCompile(`(?m)^Length:[ \t]*([0-9]+)[ \t\r]*$`)
	monitorTotal   = regexp.MustCompile(`(?m)^Total:[ \t]*([0-9]+)[ \t\r]*$`)
	monitorBSSID   = regexp.MustCompile(`^([0-9A-Fa-f]{2}(?::[0-9A-Fa-f]{2}){5})(?: ?\(([+*])\))?$`)
	monitorShape   = regexp.MustCompile(`^(2\.4|5)GHz/([^/]+)/(20|40|80|160)MHz/[^/\s]+$`)
	monitorColumns = []string{"bssid", "essid", "band/chan/ch-width/ht-type", "ap-type", "transition-type", "confirmed", "dos", "dt/mt", "ut/it", "encr", "nstas", "avg-snr", "curr-snr", "avg-rssi", "curr-rssi", "wmacs", "ibss", "cl-delay", "bss-color", "partial bss color", "bss color disabled", "FTM support", "snr/rssi-age", "snr/rssi-report-age"}
	clientCount    = regexp.MustCompile(`(?m)^Number of Clients[ 	]*:[ 	]*([0-9]+)[ 	\r]*$`)
	clientColumns  = []string{"Name", "IP Address", "MAC Address", "OS", "ESSID", "Access Point", "Channel", "Type", "Role", "IPv6 Address", "Signal", "Speed (mbps)"}
)

// parseRegulatory reads the effective country only. The allowed-channel table
// does not report saved configuration or separately identify PHY countries.
func parseRegulatory(raw string) (wireless.Regulatory, error) {
	const heading = "Allowed Channels for AP Type "
	const profile = "515 Country Code "
	country := ""
	for line := range strings.SplitSeq(raw, "\n") {
		rest, found := strings.CutPrefix(strings.TrimSpace(line), heading)
		if !found {
			continue
		}
		code, ok := strings.CutPrefix(rest, profile)
		if country != "" || !ok || !wireless.ValidCountry(code) {
			return wireless.Regulatory{}, badInventory()
		}
		country = code
	}
	cols, rows, err := table(raw, "PHY Type ")
	if country == "" || err != nil || !slices.Equal(cols, []string{"PHY Type", "Allowed Channels"}) {
		return wireless.Regulatory{}, badInventory()
	}
	bands := map[string]wireless.Band{"2.4GHz (indoor)": wireless.Band2GHz, "5GHz (indoor)": wireless.Band5GHz}
	seen := map[string]bool{}
	for _, row := range rows {
		fields := spacing.Split(row, -1)
		if len(fields) != 2 || seen[fields[0]] {
			return wireless.Regulatory{}, badInventory()
		}
		seen[fields[0]] = true
		if band, ok := bands[fields[0]]; ok {
			channels := map[int]bool{}
			for _, value := range strings.Fields(fields[1]) {
				n, err := channel(value, band)
				if err != nil || !decimalChannel.MatchString(value) || channels[n] {
					return wireless.Regulatory{}, badInventory()
				}
				channels[n] = true
			}
			if len(channels) == 0 {
				return wireless.Regulatory{}, badInventory()
			}
		}
	}
	if !seen["2.4GHz (indoor)"] || !seen["5GHz (indoor)"] {
		return wireless.Regulatory{}, badInventory()
	}
	return wireless.Regulatory{EffectiveCountry: country, ConfiguredCountries: map[string]string{}}, nil
}

// rfTable uses the native column starts instead of splitting rows on runs of
// spaces: SSIDs and client names can contain spaces, and cells can be empty.
func rfTable(raw, title string, footer *regexp.Regexp, expected []string) (starts []int, rows []string, err error) {
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != title {
			continue
		}
		if i+3 >= len(lines) || !divider.MatchString(strings.TrimSpace(lines[i+1])) || !divider.MatchString(strings.TrimSpace(lines[i+3])) {
			break
		}
		header := strings.TrimRight(lines[i+2], " 	\r")
		if !slices.Equal(spacing.Split(header, -1), expected) {
			break
		}
		starts = []int{0}
		for _, pos := range spacing.FindAllStringIndex(header, -1) {
			starts = append(starts, pos[1])
		}
		for _, row := range lines[i+4:] {
			if footer.MatchString(row) {
				return starts, rows, nil
			}
			if strings.TrimSpace(row) != "" {
				rows = append(rows, strings.TrimSuffix(row, "\r"))
			}
		}
		break
	}
	return nil, nil, badInventory()
}

func splitRFRow(row string, starts []int) ([]string, error) {
	if len(row) < starts[len(starts)-1] {
		return nil, badInventory()
	}
	out := make([]string, len(starts))
	for i, start := range starts {
		end := len(row)
		if i+1 < len(starts) {
			end = starts[i+1]
			if row[end-2:end] != "  " {
				return nil, badInventory()
			}
		}
		out[i] = strings.TrimSpace(row[start:end])
	}
	return out, nil
}

// parseNeighbors projects the existing monitor cache. (+) is an own VAP,
// while (*) is a non-transmitted BSSID and still represents a neighbor.
// The positive RSSI values in this output are not qualified dBm samples.
func parseNeighbors(raw string) ([]wireless.Neighbor, error) {
	starts, rows, err := rfTable(raw, "Monitored AP Table", monitorStart, monitorColumns)
	if err != nil || uniqueCount(monitorStart, raw) != 0 || uniqueCount(monitorLength, raw) != len(rows) || uniqueCount(monitorTotal, raw) != len(rows) {
		return nil, badInventory()
	}
	out := make([]wireless.Neighbor, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		fields, err := splitRFRow(row, starts)
		if err != nil {
			return nil, err
		}
		address, shape := monitorBSSID.FindStringSubmatch(fields[0]), monitorShape.FindStringSubmatch(fields[2])
		if address == nil || shape == nil || fields[len(fields)-1] == "" {
			return nil, badInventory()
		}
		mac := strings.ToLower(address[1])
		band := wireless.Band(shape[1] + "ghz")
		ch, err := channel(shape[2], band)
		width, _ := strconv.Atoi(shape[3]) // constrained by monitorShape
		if err != nil || band == wireless.Band2GHz && width > 40 || seen[mac] {
			return nil, badInventory()
		}
		seen[mac] = true
		if address[2] != "+" {
			ssid, mhz := fields[1], frequency(ch, band)
			out = append(out, wireless.Neighbor{SSID: &ssid, BSSID: mac, RadioID: radioID(band), FrequencyMHz: &mhz, Channel: &ch, WidthMHz: &width})
		}
	}
	return out, nil
}

// parseClients attributes a client only when the native AP, ESSID, and
// channel identify exactly one active local BSS. This table has no interface
// name or direction for the link speed, and does not provide dBm signal.
func parseClients(raw string, member localAP, bsses []activeBSS) ([]wireless.Client, error) {
	starts, rows, err := rfTable(raw, "Client List", clientCount, clientColumns)
	if err != nil || uniqueCount(clientCount, raw) != len(rows) {
		return nil, badInventory()
	}
	out := make([]wireless.Client, 0, len(rows))
	seen := map[string]bool{}
	for _, row := range rows {
		fields, err := splitRFRow(row, starts)
		if err != nil {
			return nil, err
		}
		address := monitorBSSID.FindStringSubmatch(fields[2])
		if address == nil || address[2] != "" || member.name == "" || fields[5] != member.name || fields[4] == "" {
			return nil, badInventory()
		}
		mac := strings.ToLower(address[1])
		if seen[mac] {
			return nil, badInventory()
		}
		seen[mac] = true
		station := wireless.Client{MAC: mac, SSID: fields[4]}
		for _, bss := range bsses {
			if bss.ssid != station.SSID || (bss.band != wireless.Band2GHz && bss.band != wireless.Band5GHz) {
				continue
			}
			if ch, err := channel(fields[6], bss.band); err == nil && ch == bss.channel {
				if station.RadioID != "" {
					return nil, badInventory()
				}
				station.RadioID = radioID(bss.band)
			}
		}
		if station.RadioID == "" {
			return nil, badInventory()
		}
		for i, hint := range []string{fields[1], fields[9]} {
			if hint == "" || hint == "-" || hint == "--" {
				continue
			}
			ip, err := netip.ParseAddr(hint)
			if err != nil || ip.Is4() != (i == 0) {
				return nil, badInventory()
			}
			if !ip.IsUnspecified() {
				station.IPAddresses = append(station.IPAddresses, ip.String())
			}
		}
		out = append(out, station)
	}
	return out, nil
}
