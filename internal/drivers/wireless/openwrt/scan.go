package openwrt

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cavanaug/switchctl/internal/wireless"
)

const scanBusy = "wifictl-scan-busy"
const scanTopologyChanged = "wifictl-scan-topology"

// Scan is an explicitly triggered passive scan on the running channel of the
// one radio qualified on hardware. It never initiates an off-channel scan.
func (d *Device) Scan(ctx context.Context, radioID string) (wireless.Scan, error) {
	if d.identity.Board != qualifiedBoard || d.identity.Firmware != qualifiedFirmware || radioID != qualified5GHzRadio {
		return wireless.Scan{}, wireless.Unsupported("a triggered scan is qualified only on radio1 of the tested GL-MT6000")
	}
	const frequency = 5180
	snapshot, err := d.readSnapshot(ctx)
	if err != nil {
		return wireless.Scan{}, err
	}
	runtime, err := d.interfaceInfo(ctx)
	if err != nil {
		return wireless.Scan{}, err
	}
	var names []string
	var phy string
	for _, observer := range snapshot.observers(true, false) {
		if observer.radioID != radioID {
			continue
		}
		info := runtime[observer.ifname]
		if info.mode != "AP" || !phyNamePattern.MatchString(info.phy) || phy != "" && phy != info.phy ||
			info.frequency == nil || *info.frequency != frequency {
			return wireless.Scan{}, wireless.Unsupported("triggered scan requires the qualified 5180 MHz AP channel")
		}
		names = append(names, observer.ifname)
		phy = info.phy
	}
	if len(names) == 0 {
		return wireless.Scan{}, wireless.Unavailable("the scan radio has no active access point")
	}
	for name, info := range runtime {
		if info.phy == phy && !slices.Contains(names, name) {
			return wireless.Scan{}, wlanConflict("the scan PHY has an interface outside the qualified AP set")
		}
	}
	// All names came from readSnapshot's validated inventory, not user input.
	// Recheck the PHY's interface set, mode, channel and stations at the
	// remote trigger. Use the remote clock to recognize fresher BSS rows.
	command := `live=$(LC_ALL=C iw dev) || exit 1
printf '%s\n' "$live" | awk -v phy='phy#` + strings.TrimPrefix(phy, "phy") + `' -v names='` + strings.Join(names, " ") + `' '
  BEGIN { n=split(names, want, " "); for (i=1; i<=n; i++) expected[want[i]]=1 }
  /^phy#/ { target=($1==phy); name="" }
  target && $1=="Unnamed/non-netdev" { invalid=1 }
  target && $1=="Interface" { name=$2; if (!expected[name] || seen[name]++) invalid=1 }
  target && $1=="type" && $2=="AP" { ap[name]=1 }
  target && $1=="channel" && $2==36 && $3=="(5180" { channel[name]=1 }
  END { for (name in expected) if (!seen[name] || !ap[name] || !channel[name]) invalid=1; exit invalid }
' || { printf '%s\n' '` + scanTopologyChanged + `'; exit 0; }
for name in ` + strings.Join(names, " ") + `; do
  stations=$(LC_ALL=C iw dev "$name" station dump) || exit 1
  if [ -n "$stations" ]; then printf '%s\n' '` + scanBusy + `'; exit 0; fi
done
read -r uptime idle < /proc/uptime || exit 1
printf 'wifictl-scan-start %s\n' "$uptime"
LC_ALL=C iw dev ` + names[0] + ` scan freq 5180 passive`
	scan := wireless.Scan{Observer: d.identity.Hostname, RadioID: radioID, Started: time.Now().UTC(), RequestedMHz: []int{frequency}, Neighbors: []wireless.Neighbor{}}
	text, err := d.read(ctx, "triggered wireless scan", command)
	if err != nil {
		return wireless.Scan{}, err
	}
	if strings.TrimSpace(text) == scanBusy {
		return wireless.Scan{}, &wireless.Failure{Code: "conflict", Message: "scan radio has associated stations"}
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
	for _, neighbor := range parseNeighborDump(radioID, dump, &started) {
		if neighbor.FrequencyMHz != nil && *neighbor.FrequencyMHz == frequency {
			scan.Neighbors = append(scan.Neighbors, neighbor)
		}
	}
	if len(scan.Neighbors) != 0 {
		scan.ObservedMHz = []int{frequency}
	}
	scan.Complete = true
	return scan, nil
}
