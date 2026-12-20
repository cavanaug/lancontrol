package openwrt

import (
	"context"
	"maps"
	"math"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/switchctl/internal/wireless"
)

type interfaceObservation struct {
	phy, mac, mode, nativeWidth                string
	channel, frequency, width, center, txPower *int
}

// Different contexts may be active on one radio. Keep a radio-level
// observation only when the interfaces agree.
func (o *interfaceObservation) agreeWith(other interfaceObservation) {
	if o.phy != other.phy {
		o.phy = ""
	}
	if o.nativeWidth != other.nativeWidth {
		o.nativeWidth = ""
	}
	o.channel = agreedValue(o.channel, other.channel)
	o.frequency = agreedValue(o.frequency, other.frequency)
	o.width = agreedValue(o.width, other.width)
	o.center = agreedValue(o.center, other.center)
	o.txPower = agreedValue(o.txPower, other.txPower)
}

func agreedValue(first, second *int) *int {
	if first != nil && second != nil && *first == *second {
		return first
	}
	return nil
}

var iwChannelPattern = regexp.MustCompile(`^channel ([0-9]+) \(([0-9]+) MHz\), width: ([0-9+]+) MHz(?:, center1: ([0-9]+) MHz)?`)

func (d *Device) interfaceInfo(ctx context.Context) (map[string]interfaceObservation, error) {
	text, err := d.read(ctx, "wireless interface state", "LC_ALL=C iw dev")
	if err != nil {
		return nil, err
	}
	interfaces := make(map[string]interfaceObservation)
	var phy, ifname string
	var info interfaceObservation
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "phy#"):
			if ifname != "" {
				interfaces[ifname] = info
			}
			phy, ifname = "", ""
			if id := intValue(strings.TrimPrefix(line, "phy#")); id != nil && *id >= 0 {
				phy = "phy" + strconv.Itoa(*id)
			}
		case strings.HasPrefix(line, "Interface "):
			if ifname != "" {
				interfaces[ifname] = info
			}
			ifname = strings.TrimPrefix(line, "Interface ")
			info = interfaceObservation{phy: phy}
		case line == "Unnamed/non-netdev interface":
			if ifname != "" {
				interfaces[ifname] = info
			}
			ifname, info = "", interfaceObservation{}
		case strings.HasPrefix(line, "addr "):
			info.mac = macValue(strings.TrimPrefix(line, "addr "))
		case strings.HasPrefix(line, "type "):
			info.mode = strings.TrimPrefix(line, "type ")
		case strings.HasPrefix(line, "channel "):
			if fields := iwChannelPattern.FindStringSubmatch(line); fields != nil {
				info.channel, info.frequency = intValue(fields[1]), intValue(fields[2])
				info.nativeWidth, info.width = fields[3]+" MHz", intValue(fields[3])
				info.center = intValue(fields[4])
			}
		case strings.HasPrefix(line, "txpower "):
			info.txPower = roundedValue(firstField(strings.TrimPrefix(line, "txpower ")))
		}
	}
	if ifname != "" {
		interfaces[ifname] = info
	}
	return interfaces, nil
}

type rfObserver struct {
	radioID string
	ifname  string
}

func (s wirelessSnapshot) observers(apOnly, onePerRadio bool) []rfObserver {
	var observers []rfObserver
	for _, id := range slices.Sorted(maps.Keys(s.radios)) {
		radio := s.status[id]
		if radio.Up != nil && !*radio.Up {
			continue
		}
		var names []string
		for _, iface := range radio.Interfaces {
			if iface.Name != "" && (!apOnly || s.interfaces[iface.Section].Mode == "ap") {
				names = append(names, iface.Name)
			}
		}
		slices.Sort(names)
		for _, name := range slices.Compact(names) {
			observers = append(observers, rfObserver{id, name})
			if onePerRadio {
				break
			}
		}
	}
	return observers
}

func (d *Device) Clients(ctx context.Context) ([]wireless.Client, error) {
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	clients := []wireless.Client{}
	for _, observer := range snapshot.observers(true, false) {
		text, err := d.read(ctx, "connected wireless clients", "LC_ALL=C iw dev "+observer.ifname+" station dump")
		if err != nil {
			return nil, err
		}
		var current *wireless.Client
		for line := range strings.SplitSeq(text, "\n") {
			if address, ok := strings.CutPrefix(line, "Station "); ok {
				current = nil
				if mac := macValue(firstField(address)); mac != "" {
					clients = append(clients, wireless.Client{
						MAC: mac, RadioID: observer.radioID, Interface: observer.ifname,
					})
					current = &clients[len(clients)-1]
				}
			} else if value, ok := strings.CutPrefix(strings.TrimSpace(line), "signal:"); ok && current != nil {
				current.SignalDBm = intValue(firstField(value))
			}
		}
	}
	return clients, nil
}

func (d *Device) Survey(ctx context.Context) ([]wireless.Survey, error) {
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	survey := []wireless.Survey{}
	for _, observer := range snapshot.observers(false, true) {
		text, err := d.read(ctx, "wireless survey", "LC_ALL=C iw dev "+observer.ifname+" survey dump")
		if err != nil {
			return nil, err
		}
		var row wireless.Survey
		appendRow := func() {
			if row.FrequencyMHz <= 0 {
				return
			}
			// Native times are cumulative counters. This is the ratio over
			// that counter window, not an instantaneous sample.
			if row.ActiveMS != nil && row.BusyMS != nil && *row.ActiveMS > 0 && *row.BusyMS <= *row.ActiveMS {
				ratio := 100 * float64(*row.BusyMS) / float64(*row.ActiveMS)
				row.Utilization = &ratio
			}
			survey = append(survey, row)
		}
		for line := range strings.SplitSeq(text, "\n") {
			if strings.HasPrefix(line, "Survey data ") {
				appendRow()
				row = wireless.Survey{RadioID: observer.radioID}
				continue
			}
			key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
			valueField := firstField(value)
			switch key {
			case "frequency":
				row.FrequencyMHz, _ = strconv.Atoi(valueField)
				row.InUse = strings.HasSuffix(value, "[in use]")
			case "noise":
				row.NoiseDBm = intValue(valueField)
			case "channel active time":
				row.ActiveMS = uintValue(valueField)
			case "channel busy time":
				row.BusyMS = uintValue(valueField)
			case "channel receive time":
				row.RxMS = uintValue(valueField)
			case "channel transmit time":
				row.TxMS = uintValue(valueField)
			}
		}
		appendRow()
	}
	return survey, nil
}

func (d *Device) Neighbors(ctx context.Context) (wireless.Scan, error) {
	scan := wireless.Scan{
		Observer: d.identity.Hostname, Started: time.Now().UTC(), Cached: true, Neighbors: []wireless.Neighbor{},
	}
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return wireless.Scan{}, err
	}
	frequencies := make(map[int]bool)
	for _, observer := range snapshot.observers(false, true) {
		// The dump command reads cfg80211's existing cache without triggering
		// a scan. Cached BSS entries do not establish full-channel coverage.
		text, err := d.read(ctx, "cached wireless neighbors", "LC_ALL=C iw dev "+observer.ifname+" scan dump")
		if err != nil {
			return wireless.Scan{}, err
		}
		neighbors := parseNeighbors(observer.radioID, text)
		for _, neighbor := range neighbors {
			if neighbor.FrequencyMHz != nil {
				frequencies[*neighbor.FrequencyMHz] = true
			}
		}
		scan.Neighbors = append(scan.Neighbors, neighbors...)
	}
	scan.ObservedMHz = slices.Sorted(maps.Keys(frequencies))
	scan.Finished = time.Now().UTC()
	return scan, nil
}

func parseNeighbors(radioID, text string) []wireless.Neighbor {
	return parseNeighborDump(radioID, text, nil)
}

func parseNeighborDump(radioID, text string, seenSince *float64) []wireless.Neighbor {
	var neighbors []wireless.Neighbor
	var row wireless.Neighbor
	var widths neighborWidths
	var operation string
	var operationInfo bool
	var bootTime float64
	appendRow := func() {
		if row.BSSID != "" && (seenSince == nil || bootTime > *seenSince) {
			row.WidthMHz = widths.reportedWidth(row.FrequencyMHz)
			neighbors = append(neighbors, row)
		}
	}
	for line := range strings.SplitSeq(text, "\n") {
		if address, ok := strings.CutPrefix(line, "BSS "); ok {
			appendRow()
			mac, _, _ := strings.Cut(address, "(")
			row = wireless.Neighbor{BSSID: macValue(strings.TrimSpace(mac)), RadioID: radioID}
			widths = neighborWidths{}
			operation, operationInfo = "", false
			bootTime = 0
			continue
		}
		key, value, _ := strings.Cut(strings.TrimLeft(line, " \t"), ":")
		if strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "\t\t") {
			operation, operationInfo = key, false
		}
		switch key {
		case "SSID":
			if ssid := decodeIWSSID(strings.TrimPrefix(value, " ")); ssid != "" {
				row.SSID = &ssid
			}
		case "freq":
			row.FrequencyMHz = frequencyValue(firstField(value))
			if row.FrequencyMHz != nil {
				row.Channel = channelForFrequency(*row.FrequencyMHz)
			}
		case "signal":
			row.SignalDBm = roundedValue(firstField(value))
		case "last seen":
			if seconds, ok := strings.CutSuffix(strings.TrimSpace(value), "s [boottime]"); ok {
				if reported, err := strconv.ParseFloat(seconds, 64); err == nil && reported > 0 && !math.IsInf(reported, 0) {
					bootTime = reported
				}
			}
		case "* secondary channel offset":
			widths.htOffset = strings.TrimSpace(value)
		case "* STA channel width":
			widths.htChannelWidth = strings.TrimSpace(value)
		case "* channel width":
			widths.vhtWidth = intValue(firstField(value))
		case "* center freq segment 1":
			widths.vhtSegment1 = intValue(firstField(value))
		case "* center freq segment 2":
			widths.vhtSegment2 = intValue(firstField(value))
		case "EHT Operation":
			widths.eht = true
		case "6 GHz Operation Information":
			operationInfo = operation == "HE Operation"
		case "EHT Operation Info":
			operationInfo = operation == "EHT Operation" && strings.HasPrefix(strings.TrimSpace(value), "0x")
		case "Channel Width":
			if operationInfo && strings.HasPrefix(line, "\t\t\t") {
				width := explicitNeighborWidth(strings.TrimSpace(value))
				if operation == "EHT Operation" {
					widths.ehtWidth = width
				} else {
					widths.heWidth = width
				}
			}
		}
	}
	appendRow()
	return neighbors
}

type neighborWidths struct {
	htOffset, htChannelWidth string
	vhtWidth                 *int
	vhtSegment1, vhtSegment2 *int
	heWidth, ehtWidth        *int
	eht                      bool
}

func explicitNeighborWidth(native string) *int {
	switch native {
	case "20 MHz", "40 MHz", "80 MHz", "160 MHz", "320 MHz":
		return intValue(firstField(native))
	default:
		return nil
	}
}

func (w neighborWidths) reportedWidth(frequency *int) *int {
	if frequency == nil {
		return nil
	}
	sixGHz := *frequency >= 5925 && *frequency <= 7125
	// Operation elements take precedence over older channel information.
	if w.eht {
		if !sixGHz && w.ehtWidth != nil && *w.ehtWidth == 320 {
			return nil
		}
		return w.ehtWidth
	}
	if sixGHz {
		return w.heWidth
	}
	if *frequency >= 5925 {
		return nil
	}
	if w.vhtWidth != nil && *w.vhtWidth != 0 {
		switch *w.vhtWidth {
		case 1:
			if w.vhtSegment2 != nil && *w.vhtSegment2 == 0 {
				return new(80)
			}
			// Revised 160 MHz signaling uses the primary 80 MHz center
			// and the overall 160 MHz center, eight channels apart.
			if w.vhtSegment1 != nil && *w.vhtSegment1 > 0 && w.vhtSegment2 != nil && *w.vhtSegment2 > 0 {
				delta := *w.vhtSegment2 - *w.vhtSegment1
				if delta == 8 || delta == -8 {
					return new(160)
				}
			}
		case 2:
			return new(160)
		}
		return nil
	}
	if w.htOffset == "no secondary" || w.htChannelWidth == "20 MHz" {
		return new(20)
	}
	if w.htChannelWidth == "any" && (w.htOffset == "above" || w.htOffset == "below") {
		return new(40)
	}
	return nil
}

func decodeIWSSID(text string) string {
	var ssid strings.Builder
	for i := 0; i < len(text); i++ {
		if i+4 <= len(text) && text[i:i+2] == `\x` {
			if value, err := strconv.ParseUint(text[i+2:i+4], 16, 8); err == nil {
				ssid.WriteByte(byte(value))
				i += 3
				continue
			}
		}
		ssid.WriteByte(text[i])
	}
	return ssid.String()
}

func channelForFrequency(frequency int) *int {
	switch {
	case frequency == 2484:
		return new(14)
	case frequency >= 2412 && frequency <= 2472 && (frequency-2407)%5 == 0:
		return new((frequency - 2407) / 5)
	case frequency >= 4910 && frequency <= 4980 && frequency%5 == 0:
		return new((frequency - 4000) / 5)
	case frequency >= 5005 && frequency <= 5895 && frequency%5 == 0:
		return new((frequency - 5000) / 5)
	case frequency == 5935:
		return new(2)
	case frequency >= 5955 && frequency <= 7115 && (frequency-5950)%5 == 0:
		return new((frequency - 5950) / 5)
	default:
		return nil
	}
}

func frequencyValue(text string) *int {
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || !(number > 0 && number <= 100000 && math.Trunc(number) == number) {
		return nil
	}
	return new(int(number))
}

func roundedValue(text string) *int {
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || !(number >= -1000 && number <= 1000) {
		return nil
	}
	return new(int(math.Round(number)))
}

func uintValue(text string) *uint64 {
	if value, err := strconv.ParseUint(text, 10, 64); err == nil {
		return &value
	}
	return nil
}

func firstField(text string) string {
	for field := range strings.FieldsSeq(text) {
		return field
	}
	return ""
}

func macValue(text string) string {
	if mac, err := net.ParseMAC(text); err == nil && len(mac) == 6 {
		return mac.String()
	}
	return ""
}
