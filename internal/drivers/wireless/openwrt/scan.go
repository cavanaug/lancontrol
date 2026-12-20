package openwrt

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/switchctl/internal/wireless"
)

const scanTopologyChanged = "wifictl-scan-topology"

func scanRadioMatches(id, band string) bool {
	return id == qualified2GHzRadio && band == "2g" || id == qualified5GHzRadio && band == "5g"
}

func scanInterfaces(snapshot wirelessSnapshot, runtime map[string]interfaceObservation, radioID string) ([]string, interfaceObservation, error) {
	var names []string
	var operating interfaceObservation
	for _, observer := range snapshot.observers(true, false) {
		if observer.radioID != radioID {
			continue
		}
		info := runtime[observer.ifname]
		if info.mode != "AP" || !phyNamePattern.MatchString(info.phy) || info.frequency == nil ||
			*info.frequency <= 0 || info.channel == nil || *info.channel <= 0 {
			return nil, operating, wireless.Unavailable("could not confirm the scan radio's operating AP channel")
		}
		if operating.phy != "" && (info.phy != operating.phy || *info.frequency != *operating.frequency || *info.channel != *operating.channel) {
			return nil, operating, wlanConflict("the scan interfaces do not share one operating channel")
		}
		names = append(names, observer.ifname)
		operating = info
	}
	if len(names) == 0 {
		return nil, operating, wireless.Unavailable("the scan radio has no active access point")
	}
	for name, info := range runtime {
		if info.phy == operating.phy && !slices.Contains(names, name) {
			return nil, operating, wlanConflict("the scan PHY has an interface outside the qualified AP set")
		}
	}
	return names, operating, nil
}

func scanFrequencies(channels []wireless.Channel) []int {
	var frequencies []int
	for _, channel := range channels {
		// A passive scan does not initiate radiation. DFS and no-IR
		// channels remain subject to the kernel's scan handling.
		if !channel.Disabled {
			frequencies = append(frequencies, channel.FrequencyMHz)
		}
	}
	slices.Sort(frequencies)
	return slices.Compact(frequencies)
}

// Scan triggers passive discovery on the current channel unless the operator
// supplies an explicit frequency list. It does not change radio configuration.
func (d *Device) Scan(ctx context.Context, radioID string, frequencies ...int) (wireless.Scan, error) {
	if d.identity.Board != qualifiedBoard || d.identity.Firmware != qualifiedFirmware {
		return wireless.Scan{}, wireless.Unsupported("this OpenWrt board and firmware are not qualified for triggered scans")
	}
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return wireless.Scan{}, err
	}
	if !scanRadioMatches(radioID, snapshot.radios[radioID].Band) {
		return wireless.Scan{}, wireless.Unsupported("triggered scans require the GL-MT6000 2.4 GHz radio0 or 5 GHz radio1")
	}
	runtime, err := d.interfaceInfo(ctx)
	if err != nil {
		return wireless.Scan{}, err
	}
	names, operating, err := scanInterfaces(snapshot, runtime, radioID)
	if err != nil {
		return wireless.Scan{}, err
	}
	requested := []int{*operating.frequency}
	if len(frequencies) != 0 {
		allowed := scanFrequencies(d.phyInfo(ctx, operating.phy).channels)
		if len(allowed) == 0 {
			return wireless.Scan{}, wireless.Unavailable("could not confirm the scan radio's enabled frequencies")
		}
		requested = slices.Clone(frequencies)
		slices.Sort(requested)
		for i, frequency := range requested {
			if i > 0 && frequency == requested[i-1] {
				return wireless.Scan{}, &wireless.Failure{Code: "invalid_request", Message: "scan frequencies must be distinct"}
			}
			if _, ok := slices.BinarySearch(allowed, frequency); !ok {
				return wireless.Scan{}, wireless.Unsupported(fmt.Sprintf("frequency %d MHz is not enabled on %s", frequency, radioID))
			}
		}
	}
	// All names came from readSnapshot's validated inventory, not user input.
	// Recheck the PHY's interface set, mode and channel at the trigger.
	// Use the remote clock to separate new observations from cached rows.
	freqArgs := make([]string, len(requested))
	for i, frequency := range requested {
		freqArgs[i] = strconv.Itoa(frequency)
	}
	command := `live=$(LC_ALL=C iw dev) || exit 1
printf '%s\n' "$live" | awk -v phy='phy#` + strings.TrimPrefix(operating.phy, "phy") + `' -v names='` + strings.Join(names, " ") + `' \
  -v channel='` + strconv.Itoa(*operating.channel) + `' -v frequency='(` + strconv.Itoa(*operating.frequency) + `' '
  BEGIN { n=split(names, want, " "); for (i=1; i<=n; i++) expected[want[i]]=1 }
  /^phy#/ { target=($1==phy); name="" }
  target && $1=="Unnamed/non-netdev" { invalid=1 }
  target && $1=="Interface" { name=$2; if (!expected[name] || seen[name]++) invalid=1 }
  target && $1=="type" && $2=="AP" { ap[name]=1 }
  target && $1=="channel" && $2==channel && $3==frequency { on_channel[name]=1 }
  END { for (name in expected) if (!seen[name] || !ap[name] || !on_channel[name]) invalid=1; exit invalid }
' || { printf '%s\n' '` + scanTopologyChanged + `'; exit 0; }
read -r uptime idle < /proc/uptime || exit 1
printf 'wifictl-scan-start %s\n' "$uptime"
LC_ALL=C iw dev ` + names[0] + ` scan freq ` + strings.Join(freqArgs, " ") + ` passive`
	scan := wireless.Scan{Observer: d.identity.Hostname, RadioID: radioID, Started: time.Now().UTC(),
		OperatingFrequencyMHz: operating.frequency, RequestedMHz: requested, Neighbors: []wireless.Neighbor{}}
	text, err := d.read(ctx, "triggered wireless scan", command)
	if err != nil {
		return wireless.Scan{}, err
	}
	if strings.TrimSpace(text) == scanTopologyChanged {
		return wireless.Scan{}, wlanConflict("the scan PHY or channel changed before the trigger")
	}
	header, dump, _ := strings.Cut(strings.TrimSpace(text), "\n")
	start, ok := strings.CutPrefix(header, "wifictl-scan-start ")
	started, err := strconv.ParseFloat(start, 64)
	if !ok || err != nil || !(started >= 0) {
		return wireless.Scan{}, wireless.Unavailable("OpenWrt did not report the triggered scan start")
	}
	scan.Finished = time.Now().UTC()
	if strings.HasPrefix(dump, "scan aborted!") {
		return scan, nil
	}
	// /proc/uptime truncates to centiseconds. Round the boundary up so
	// entries just before the trigger cannot be mistaken for fresh rows.
	started += 0.01
	observed := make(map[int]struct{})
	for _, neighbor := range parseNeighborDump(radioID, dump, &started) {
		if neighbor.FrequencyMHz != nil && slices.Contains(requested, *neighbor.FrequencyMHz) {
			scan.Neighbors = append(scan.Neighbors, neighbor)
			observed[*neighbor.FrequencyMHz] = struct{}{}
		}
	}
	scan.ObservedMHz = slices.Sorted(maps.Keys(observed))
	scan.Complete = true
	return scan, nil
}
