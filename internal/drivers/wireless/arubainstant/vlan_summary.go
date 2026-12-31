package arubainstant

import (
	"context"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	instantWiredDatapath    = "show datapath bridge | include ^[[:digit:]]+[[:space:]]+(bond0|eth[01])[[:space:]]"
	instantUplinkVLANConfig = "show running-config | include ^(version|enet-vlan|enet0-bridging|uplink-enforce-wired-port-vlan-setting)([[:space:]]|$)"
	instantUplinkBond       = "uplink bond"
)

func (ap *AP) VLANSummaries(ctx context.Context) ([]switches.VLANSummary, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	local, err := ap.localInventory(ctx)
	if err != nil {
		return nil, err
	}
	var replies [4]string
	for i, cmd := range [...]string{instantWiredDatapath, "show datapath vlan", "show vlan", instantWiredDatapath} {
		out, err := ap.command(ctx, "Read VLAN summary", cmd)
		if err != nil {
			return nil, err
		}
		replies[i] = out
	}
	rows, ok := parseInstantVLANSummaries(replies)
	if !ok {
		return nil, instantReadUnavailable("did not return consistent wired VLAN membership")
	}
	definitions, err := ap.readInstantVLANDefinitions(ctx)
	if err != nil {
		return nil, err
	}
	names, _ := instantVLANNamedRows(replies[2])
	if len(names) != len(definitions) {
		return nil, instantReadUnavailable("running VLAN names differ from the native VLAN table")
	}
	for _, definition := range definitions {
		if names[definition.ID].Name != definition.Name {
			return nil, instantReadUnavailable("running VLAN names differ from the native VLAN table")
		}
	}
	return ap.instantUplinkVLANSummary(ctx, local.address, replies[3], rows)
}

type instantVLANPort struct {
	name        string
	count, pvid int
}

func instantVLANPorts(raw string) (map[string]instantVLANPort, bool) {
	result := map[string]instantVLANPort{}
	names := map[string]bool{}
	for _, row := range instantLines(raw) {
		fields := strings.Fields(row)
		if len(fields) != 10 {
			return nil, false
		}
		id, name := fields[0], fields[1]
		if _, valid := instantVLANNumber(id, 0, 65535); !valid || names[name] || result["dev"+id].name != "" ||
			(name != "bond0" && name != "eth0" && name != "eth1") {
			return nil, false
		}
		count, ok := instantVLANNumber(fields[2], 0, 4094)
		pvid, pvidOK := instantVLANNumber(fields[3], 0, 4095)
		if !ok || !pvidOK {
			return nil, false
		}
		names[name] = true
		result["dev"+id] = instantVLANPort{name, count, pvid}
	}
	return result, true
}

func parseInstantVLANSummaries(replies [4]string) ([]switches.VLANSummary, bool) {
	ports, ok := instantVLANPorts(replies[0])
	after, okAfter := instantVLANPorts(replies[3])
	if !ok || !okAfter || !maps.Equal(ports, after) {
		return nil, false
	}
	vlans, ok := instantVLANNamedRows(replies[2])
	if !ok {
		return nil, false
	}
	lines := instantLines(replies[1])
	if len(lines) < 4 || lines[0] != "Datapath VLAN Table Entries" || !divider.MatchString(lines[1]) {
		return nil, false
	}
	i := 2
	for i < len(lines) && strings.Join(strings.Fields(lines[i]), " ") != "VLAN Flags Ports" {
		i++
	}
	if i+1 >= len(lines) || !divider.MatchString(lines[i+1]) {
		return nil, false
	}
	counts := map[string]int{}
	pairs := map[[2]string]bool{}
	for _, line := range lines[i+2:] {
		fields := strings.Fields(line)
		if len(fields) != 2 && len(fields) != 3 {
			return nil, false
		}
		id, ok := instantVLANNumber(fields[0], 1, 4094)
		dev, found := strings.CutPrefix(fields[len(fields)-1], "dev")
		if _, valid := instantVLANNumber(dev, 0, 65535); !ok || !found || !valid {
			return nil, false
		}
		key := [2]string{fields[0], dev}
		if pairs[key] {
			return nil, false
		}
		pairs[key] = true
		device := "dev" + dev
		port, wired := ports[device]
		row, named := vlans[id]
		if !wired && !named {
			// Not an Ethernet VLAN. Do not expose internal/WLAN devices.
			continue
		}
		if !named && len(fields) == 3 && strings.Contains(fields[1], "I") {
			// An unnamed Internet-SNAT service VLAN (e.g. the internal
			// guest VLAN) is not a configured Ethernet switch VLAN.
			if wired {
				counts[device]++
			}
			continue
		}
		row.ID, row.Status = id, "active"
		if wired {
			counts[device]++
			row.Ports = append(row.Ports, port.name)
		}
		vlans[id] = row
	}
	for dev, port := range ports {
		if counts[dev] != port.count {
			return nil, false
		}
	}
	rows := make([]switches.VLANSummary, 0, len(vlans))
	for _, row := range vlans {
		rows = append(rows, row)
	}
	return rows, true
}

// Correlate the logical WAN bond with the one active jack. Aruba's default
// uplink trunk permits configured client VLANs even when the VLAN hasn't
// appeared in the datapath. Do not infer forwarding or enumerate
// the entire allowed range, and don't apply this rule to overridden trunks.
func (ap *AP) instantUplinkVLANSummary(ctx context.Context, address netip.Addr, datapath string, rows []switches.VLANSummary) ([]switches.VLANSummary, error) {
	ports, _ := instantVLANPorts(datapath)
	var bond instantVLANPort
	for _, port := range ports {
		if port.name == "bond0" {
			bond = port
		}
	}
	if bond.name == "" {
		return rows, nil
	}
	status, err := ap.command(ctx, "Read uplink status", "show uplink status")
	jack, valid := instantActiveWire(status, address)
	if err != nil || !valid || jack == "" {
		return renameInstantBond(rows, instantUplinkBond), ctx.Err()
	}
	config, configErr := ap.command(ctx, "Read uplink VLAN config", instantUplinkVLANConfig)
	management, mgmtErr := ap.command(ctx, "Read uplink VLAN", "show uplink-vlan")
	cfg, cfgOK := instantVLANConfig(config, nil)
	current, _, mgmtOK := instantManagementVLAN(management)
	_, enforced := cfg["uplink-enforce-wired-port-vlan-setting"]
	_, bridging := cfg["enet0-bridging"]
	_, ethernetOverride := cfg["enet-vlan"]
	const native = 1
	if configErr != nil || mgmtErr != nil || !cfgOK || !mgmtOK || enforced || bridging || ethernetOverride || current != 0 || bond.pvid != native {
		return renameInstantBond(rows, jack), ctx.Err()
	}
	configured := ap.instantConfiguredWLANVLANs(ctx)
	after, err := ap.command(ctx, "Recheck uplink status", "show uplink status")
	active, valid := instantActiveWire(after, address)
	if err != nil || !valid || active != jack {
		return renameInstantBond(rows, instantUplinkBond), ctx.Err()
	}
	for i := range rows {
		row := &rows[i]
		seen := slices.Contains(row.Ports, bond.name)
		if !seen && !configured[row.ID] {
			continue
		}
		delete(configured, row.ID)
		if !seen {
			row.Ports = append(row.Ports, jack)
		}
		row.Tagging = instantUplinkTagging(jack, row.ID, native, seen)
	}
	for id := range configured {
		rows = append(rows, switches.VLANSummary{ID: id, Ports: []string{jack}, Tagging: instantUplinkTagging(jack, id, native, false)})
	}
	return renameInstantBond(rows, jack), ctx.Err()
}

func renameInstantBond(rows []switches.VLANSummary, jack string) []switches.VLANSummary {
	for i := range rows {
		for j, port := range rows[i].Ports {
			if port == "bond0" {
				rows[i].Ports[j] = jack
			}
		}
	}
	return rows
}

func instantUplinkTagging(jack string, id, native int, observed bool) string {
	treatment := "tagged"
	if id == native {
		treatment = "untagged"
	}
	if !observed {
		treatment += " (configured)"
	}
	return jack + " " + treatment
}

func (ap *AP) instantConfiguredWLANVLANs(ctx context.Context) map[int]bool {
	raw, err := ap.command(ctx, "List WLANs", showNetwork)
	if err != nil {
		return nil
	}
	cols, rows, err := table(raw, "Profile Name ")
	if err != nil || !slices.Equal(cols, instantRunningColumns) {
		return nil
	}
	stanzas, ok := ap.readInstantWLANVLANStanzas(ctx)
	if !ok {
		return nil
	}
	result := map[int]bool{}
	for _, row := range rows {
		fields := spacing.Split(row, -1)
		if len(fields) != len(cols) {
			return nil
		}
		profile, ssid := fields[0], fields[1]
		if !instantRunningProfileToken.MatchString(profile) || fields[8] != "Enabled" || fields[3] != "employee" {
			continue
		}
		if fields[7] == "Default VLAN" && fields[5] == "None" && fields[6] == "WPA2-AES" {
			_, destinations := instantMPSKDestinations(stanzas, profile, ssid)
			for _, destination := range destinations {
				result[destination.ID] = true
			}
		}
		if vid, ok := instantExplicitWLANVLAN(stanzas["wlan ssid-profile "+profile], ssid, fields[7]); ok {
			result[vid] = true
		}
	}
	return result
}

func instantVLANNamedRows(raw string) (map[int]switches.VLANSummary, bool) {
	lines := instantLines(raw)
	if len(lines) < 4 || lines[0] != "Vlan Mapping Table" || !divider.MatchString(lines[1]) ||
		strings.Join(strings.Fields(lines[2]), " ") != "VLAN Name VLAN ID" || !divider.MatchString(lines[3]) {
		return nil, false
	}
	result := map[int]switches.VLANSummary{}
	for _, line := range lines[4:] {
		fields := spacing.Split(line, -1)
		if len(fields) != 2 || fields[0] == "" || strings.ContainsFunc(fields[0], unicode.IsControl) {
			return nil, false
		}
		id, ok := instantVLANNumber(fields[1], 1, 4094)
		if !ok || result[id].ID != 0 {
			return nil, false
		}
		result[id] = switches.VLANSummary{ID: id, Name: fields[0]}
	}
	return result, true
}
