package openwrt

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/wireless"
)

var (
	phyNamePattern    = regexp.MustCompile(`^phy[0-9]+$`)
	phyChannelPattern = regexp.MustCompile(`^\s*\*\s+([0-9]+)(?:\.0+)? MHz \[([0-9]+)\]\s+(.*)$`)
	phyPowerPattern   = regexp.MustCompile(`\((-?[0-9]+(?:\.[0-9]+)?) dbm\)`)
)

type phyObservation struct {
	mac      string
	channels []wireless.Channel
}

func phyInfoCommand(phy string) string {
	return `if mac=$(cat /sys/class/ieee80211/` + phy + `/macaddress 2>/dev/null); then printf 'Permanent MAC: %s\n' "$mac"; fi
if info=$(LC_ALL=C iw phy ` + phy + ` info 2>/dev/null); then printf '%s\n' "$info"; fi`
}

func (d *Device) phyInfo(ctx context.Context, phy string) (observation phyObservation) {
	// The sysfs value is the permanent PHY address, not a virtual BSS MAC.
	if !phyNamePattern.MatchString(phy) {
		return observation
	}
	text, err := d.read(ctx, "wireless PHY details", phyInfoCommand(phy))
	if err != nil {
		return observation
	}
	first, _, _ := strings.Cut(text, "\n")
	if mac, ok := strings.CutPrefix(first, "Permanent MAC: "); ok {
		if address := macValue(mac); address != "00:00:00:00:00:00" {
			observation.mac = address
		}
	}
	observation.channels = parseChannelOptions(text)
	return observation
}

func parseChannelOptions(text string) []wireless.Channel {
	var channels []wireless.Channel
	for line := range strings.SplitSeq(text, "\n") {
		match := phyChannelPattern.FindStringSubmatch(line)
		if match == nil {
			if last := len(channels) - 1; last >= 0 && channels[last].DFS {
				if state, ok := strings.CutPrefix(strings.TrimSpace(line), "DFS state: "); ok {
					switch state = firstField(state); state {
					case "usable", "available", "unavailable":
						channels[last].DFSState = state
					}
				}
			}
			continue
		}
		frequency, freqErr := strconv.Atoi(match[1])
		number, numErr := strconv.Atoi(match[2])
		if freqErr != nil || numErr != nil || frequency <= 0 || number <= 0 {
			continue
		}
		flags := strings.ToLower(match[3])
		option := wireless.Channel{
			Number:       number,
			FrequencyMHz: frequency,
			Disabled:     strings.Contains(flags, "disabled"),
			NoIR:         strings.Contains(flags, "no ir"),
			DFS:          strings.Contains(flags, "radar detection"),
			NoHT40Plus:   strings.Contains(flags, "no ht40+"),
			NoHT40Minus:  strings.Contains(flags, "no ht40-"),
			No80MHz:      strings.Contains(flags, "no 80mhz") || strings.Contains(flags, "no 80 mhz"),
			No160MHz:     strings.Contains(flags, "no 160mhz") || strings.Contains(flags, "no 160 mhz"),
		}
		if power := phyPowerPattern.FindStringSubmatch(flags); power != nil && !option.Disabled {
			value, err := strconv.ParseFloat(power[1], 64)
			if err == nil {
				option.MaxTxPowerDBm = &value
			}
		}
		channels = append(channels, option)
	}
	return channels
}
