package openwrt

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func nativeVLANID(text string) int {
	vid, err := strconv.Atoi(text)
	if err != nil || vid < 1 || vid > 4094 || strconv.Itoa(vid) != text {
		return 0
	}
	return vid
}

func credentialVLANName(vid int) string { return "v" + strconv.Itoa(vid) }

func credentialVLANSection(bss string, vid int) string { return bss + "_" + credentialVLANName(vid) }

func managedCredentialVLANs(config map[string]mutationOptions, bss string) (map[int]string, error) {
	var networks map[int]string
	for name, row := range config {
		owned := strings.HasPrefix(name, bss+"_v")
		if row.value(".type") != "wifi-vlan" {
			if owned {
				return nil, wlanConflict("a managed wireless VLAN section name is occupied")
			}
			continue
		}
		ifaces, valid := stationValues(row["iface"])
		if !owned && valid && len(ifaces) != 0 && !slices.Contains(ifaces, bss) {
			continue
		}
		vid := nativeVLANID(row.value("vid"))
		attachments, ok := stationValues(row["network"])
		if !owned || !valid || !slices.Equal(ifaces, []string{bss}) || row[".anonymous"] != false ||
			vid == 0 || name != credentialVLANSection(bss, vid) || row.value("name") != credentialVLANName(vid) ||
			!ok || len(attachments) != 1 || !mutationSectionName.MatchString(attachments[0]) {
			return nil, wlanConflict("the WLAN has ambiguous or unsupported wireless VLAN attachments")
		}
		for option := range row {
			switch option {
			case ".name", ".type", ".anonymous", ".index", "iface", "name", "vid", "network":
			default:
				return nil, wlanConflict("the managed wireless VLAN contains options outside the qualified write scope")
			}
		}
		if networks == nil {
			networks = make(map[int]string)
		}
		networks[vid] = attachments[0]
	}
	return networks, nil
}

func credentialVLANsMatch(keys []stationCredential, networks map[int]string) bool {
	used := make(map[int]bool)
	for _, credential := range keys {
		if len(networks) == 0 {
			if credential.vid != 0 {
				return false
			}
		} else if networks[credential.vid] == "" {
			return false
		}
		used[credential.vid] = true
	}
	return len(networks) == 0 || len(networks) >= 2 && len(networks) == len(used)
}

func (d *Device) planCredentialVLANs(ctx context.Context, candidate *wlanCandidate, w wireless.WLAN, existing bool) (map[int]string, error) {
	networks := make(map[int]string)
	for _, credential := range w.Credentials {
		vid := *w.EffectiveVLAN(credential)
		if networks[vid] != "" {
			continue
		}
		if existing && vid == primaryVLAN {
			networks[vid] = primaryNetwork // Already validated as the existing BSS attachment.
			continue
		}
		attachment, err := d.resolveVLAN(ctx, candidate.config.Network, "", vid)
		if err != nil {
			return nil, err
		}
		networks[vid] = attachment.network
		candidate.attachments[attachment.network] = attachment
	}
	return networks, nil
}

func (c *wlanCandidate) planCredentialVLANEdits(current, desired wlanInstance) {
	for _, vid := range slices.Sorted(maps.Keys(desired.vlans)) {
		name := credentialVLANSection(desired.section, vid)
		if current.vlans[vid] == "" {
			c.edits = append(c.edits,
				wlanEdit{Section: name, Value: "wifi-vlan"},
				wlanEdit{Section: name, Option: "iface", Value: desired.section},
				wlanEdit{Section: name, Option: "name", Value: credentialVLANName(vid)},
				wlanEdit{Section: name, Option: "vid", Value: strconv.Itoa(vid)},
			)
		}
		if current.vlans[vid] != desired.vlans[vid] {
			c.edits = append(c.edits, wlanEdit{Section: name, Option: "network", Value: desired.vlans[vid]})
		}
	}
	for _, vid := range slices.Sorted(maps.Keys(current.vlans)) {
		if desired.vlans[vid] == "" {
			c.edits = append(c.edits, wlanEdit{Section: credentialVLANSection(current.section, vid), Delete: true})
		}
	}
	if !maps.Equal(current.vlans, desired.vlans) {
		c.change.Steps = append(c.change.Steps, "Reconcile the WLAN's per-credential VLAN attachments")
	}
}
