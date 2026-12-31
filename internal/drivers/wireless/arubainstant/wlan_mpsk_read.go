package arubainstant

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Include native WLAN stanza boundaries. This is the ordinary, opaque view,
// never the private no-encrypt projection used by mutation verification.
const instantMPSKInventory = `show running-config | include ^(wlan[[:blank:]]|[[:blank:]]+(essid|opmode|mpsk-local|mpsk-local-passphrase|vlan)[[:blank:]])`

var instantMPSKMask = regexp.MustCompile(`^(?:[0-9a-fA-F]{48}|[0-9a-fA-F]{64})$`)

// Caller holds ap.mu. An incomplete optional policy read leaves the operational
// WLAN inventory intact, without guessing a WLAN VLAN or a PPSK count.
func (ap *AP) appendWLANVLANInventory(ctx context.Context, summary string, wlans []wireless.WLANState) {
	if !slices.ContainsFunc(wlans, func(w wireless.WLANState) bool { return w.Security == wireless.WPA2 }) {
		return
	}
	cols, rows, err := table(summary, "Profile Name ")
	if err != nil || !slices.Equal(cols, instantRunningColumns) || len(rows) != len(wlans) {
		return
	}
	stanzas, ok := ap.readInstantWLANVLANStanzas(ctx)
	if !ok {
		return
	}
	for i := range wlans {
		w := &wlans[i]
		if w.Security != wireless.WPA2 {
			continue
		}
		fields := spacing.Split(rows[i], -1)
		profile := fields[0]
		if fields[1] != w.SSID || !instantRunningProfileToken.MatchString(profile) {
			continue
		}
		if vid, ok := instantExplicitWLANVLAN(stanzas["wlan ssid-profile "+profile], w.SSID, fields[7]); ok {
			w.VLAN = &vid
			for j := range w.Instances {
				w.Instances[j].VLAN = &vid
			}
			continue
		}
		count, destinations := instantMPSKDestinations(stanzas, profile, w.SSID)
		if count == 0 {
			continue
		}
		w.CredentialCount = &count
		for j := range w.Instances {
			w.Instances[j].CredentialCount = &count
			w.Instances[j].VLANDestinations = destinations
		}
	}
}

func (ap *AP) readInstantWLANVLANStanzas(ctx context.Context) (map[string][]string, bool) {
	raw, err := ap.command(ctx, "Read MPSK inventory", instantMPSKInventory)
	if err != nil {
		return nil, false
	}
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "mpsk-local-passphrase" && (len(fields) != 4 || !instantMPSKMask.MatchString(fields[2])) {
			return nil, false
		}
	}
	return parseInstantMPSKStructure(raw)
}

func instantExplicitWLANVLAN(stanza []string, ssid, assignment string) (int, bool) {
	view, explicit := strings.CutPrefix(assignment, "VLAN ")
	vid, valid := instantVLANNumber(view, 1, 4094)
	name, nameOK := instantMPSKInventoryValue(stanza, "essid ")
	configured, vlanOK := instantMPSKInventoryValue(stanza, "vlan ")
	return vid, explicit && valid && nameOK && name == ssid && vlanOK && configured == view
}

func instantMPSKDestinations(stanzas map[string][]string, profile, ssid string) (int, []wireless.VLANDestination) {
	fields := stanzas["wlan ssid-profile "+profile]
	essid, ssidOK := instantMPSKInventoryValue(fields, "essid ")
	mode, modeOK := instantMPSKInventoryValue(fields, "opmode ")
	group, groupOK := instantMPSKInventoryValue(fields, "mpsk-local ")
	if !ssidOK || essid != ssid || !modeOK || mode != "mpsk-local" || !groupOK || !instantRunningProfileToken.MatchString(group) {
		return 0, nil
	}
	rows := stanzas["wlan mpsk-local "+group]
	if len(rows) == 0 {
		return 0, nil
	}
	keys := make(map[string]bool, len(rows))
	vlans := make(map[int]bool, len(rows))
	for _, row := range rows {
		parts := strings.Fields(row)
		if len(parts) != 4 || parts[0] != "mpsk-local-passphrase" || parts[2] != "<key>" || !instantRunningProfileToken.MatchString(parts[1]) || !instantRunningProfileToken.MatchString(parts[3]) || keys[strings.ToLower(parts[1])] {
			return 0, nil
		}
		id, ok := instantMPSKInventoryValue(stanzas["wlan access-rule "+parts[3]], "vlan ")
		vid, err := strconv.Atoi(id)
		if !ok || err != nil || vid < 1 || vid > 4094 || strconv.Itoa(vid) != id {
			return 0, nil
		}
		keys[strings.ToLower(parts[1])], vlans[vid] = true, true
	}
	destinations := make([]wireless.VLANDestination, 0, len(vlans))
	for vid := range vlans {
		destinations = append(destinations, wireless.VLANDestination{ID: vid})
	}
	slices.SortFunc(destinations, func(a, b wireless.VLANDestination) int { return a.ID - b.ID })
	return len(keys), destinations
}

func instantMPSKInventoryValue(lines []string, prefix string) (string, bool) {
	var value string
	for _, line := range lines {
		if v, ok := strings.CutPrefix(line, prefix); ok {
			if v == "" || value != "" {
				return "", false
			}
			value = v
		}
	}
	return value, value != ""
}
