package openwrt

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

var interfaceName = regexp.MustCompile(`^[[:alnum:]_][[:alnum:]_.-]{0,14}$`)

type dsaPort struct {
	bridge, carrier string
	speedMbps       int
	duplex          string
	isolated        *bool
	enabled         *bool
}

func (p dsaPort) linkUp() *bool {
	if p.carrier != "0" && p.carrier != "1" {
		return nil
	}
	up := p.carrier == "1"
	return &up
}

// DSA ports have a lower link to a DSA conduit. Keep the script on short
// lines to fit the BusyBox interactive shell's line editor.
const dsaPortScan = `for n in /sys/class/net/*; do
  for lower in "$n"/lower_*; do
    [ -r "$lower/dsa/tagging" ] || continue
    master=$(readlink "$n/master"); b=${master##*/}
    [ "$(cat "/sys/class/net/$b/bridge/vlan_filtering" 2>/dev/null)" = 1 ] || b=-
    link=$(cat "$n/carrier" 2>/dev/null) || link=-
`

const dsaPortLinkScan = dsaPortScan + `    speed=-; duplex=-
    if [ "$link" = 1 ]; then
      speed=$(cat "$n/speed" 2>/dev/null) || speed=-
      duplex=$(cat "$n/duplex" 2>/dev/null) || duplex=-
    fi
`

const dsaPortScanEnd = `    break
  done
done`

// Include detached ports so stale UCI membership cannot be mistaken for
// membership of a non-DSA port.
const topologyCommand = dsaPortLinkScan + `    printf '%s %s %s %s %s\n' "${n##*/}" "$b" "$link" "$speed" "$duplex"
` + dsaPortScanEnd

// ErrNoDSA marks a successful observation that found no qualifying bridge.
// An explicit invalid bridge selector and native read failures are not misses.
var ErrNoDSA = fmt.Errorf("%w: no VLAN-filtering OpenWrt bridge with DSA ports", switches.ErrUnsupported)

func selectBridge(text, requested string) (string, map[string]dsaPort, error) {
	ports := make(map[string]dsaPort)
	bridges := make(map[string]bool)
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if (len(fields) != 5 && len(fields) != 7) || !interfaceName.MatchString(fields[0]) ||
			(fields[1] != "-" && !interfaceName.MatchString(fields[1])) ||
			!slices.Contains([]string{"0", "1", "-"}, fields[2]) {
			return "", nil, errors.New("invalid OpenWrt DSA topology")
		}
		port, bridge, link := fields[0], fields[1], fields[2]
		if _, exists := ports[port]; exists {
			return "", nil, errors.New("duplicate OpenWrt DSA port")
		}
		speed, err := strconv.ParseInt(fields[3], 10, 32)
		if err != nil || speed < 1 || link != "1" {
			speed = 0
		}
		info := dsaPort{bridge: bridge, carrier: link, speedMbps: int(speed)}
		if speed > 0 && (fields[4] == "full" || fields[4] == "half") {
			info.duplex = fields[4]
		}
		if len(fields) == 7 {
			if fields[5] != "-" {
				if bridge == "-" || (fields[5] != "0" && fields[5] != "1") {
					return "", nil, errors.New("invalid OpenWrt bridge port isolation")
				}
				isolated := fields[5] == "1"
				info.isolated = &isolated
			}
			if fields[6] != "-" {
				hex, ok := strings.CutPrefix(fields[6], "0x")
				flags, err := strconv.ParseUint(hex, 16, 32)
				if !ok || err != nil || bridge == "-" {
					return "", nil, errors.New("invalid OpenWrt DSA netdevice flags")
				}
				const iffUp = 1 // IFF_UP is the administrative flag, independent of carrier.
				enabled := flags&iffUp != 0
				info.enabled = &enabled
			}
		}
		ports[port] = info
		if bridge != "-" {
			bridges[bridge] = true
		}
	}
	if requested == "" {
		names := slices.Sorted(maps.Keys(bridges))
		switch len(names) {
		case 0:
			return "", nil, ErrNoDSA
		case 1:
			requested = names[0]
		default:
			return "", nil, fmt.Errorf("%w: multiple OpenWrt DSA bridges (%s); select one with ssh://HOST/BRIDGE",
				switches.ErrInvalidRequest, strings.Join(names, ", "))
		}
	}
	if !bridges[requested] {
		return "", nil, fmt.Errorf("%w: %s is not a VLAN-filtering bridge with DSA ports", switches.ErrUnsupported, requested)
	}
	return requested, ports, nil
}

// Only return the relevant UCI fields; other network sections may include
// secrets. UCI -X reports stable section IDs for anonymous sections.
const uciCommand = `config=$(uci -q -X show network) && printf '%s\n' "$config" | awk ` +
	`'/^network\.[^.]+=/ {section = ($0 ~ /=bridge-vlan$/); if (section) print; next} ` +
	`section && /^network\.[^.]+\.(device|vlan|ports|local|alias)=/ {print}'`

// Use the Linux AF_BRIDGE link dump with RTEXT_FILTER_BRVLAN (2) to get the
// kernel's VLAN table. Netifd's bridge-vlans status describes its own port
// configuration, which may differ from the VLANs installed in the kernel.
func kernelVLANCommand(bridge string) string {
	return `ucode -e 'import * as r from "rtnl"; ` +
		`let rows = r.request(r.const.RTM_GETLINK, r.const.NLM_F_DUMP, { family: r.const.AF_BRIDGE, ext_mask: 2 }); ` +
		`if (type(rows) != "array") exit(1); let out = []; ` +
		`for (let x in rows) if (x.ifname == "` + bridge + `" || x.master == "` + bridge + `") { ` +
		`let v = x.af_spec?.bridge?.bridge_vlan_info; ` +
		`push(out, [x.ifname, v == null ? [] : map(v, t => [t.vid, t.flags, t.vid_end])]); } ` +
		`print(sprintf("%J", out));'`
}

type vlanFlags struct {
	tagged, pvid bool
}

type configuredVLAN struct {
	local bool
	ports []string
	name  string
}

func decodeInventory(bridge string, ports map[string]dsaPort, config, status string) (switches.Inventory, error) {
	configured, err := parseUCI(bridge, config)
	if err != nil {
		return switches.Inventory{}, err
	}
	kernel, err := parseKernelVLANs(bridge, ports, status)
	if err != nil {
		return switches.Inventory{}, err
	}
	out := switches.Inventory{
		VLANs: []switches.VLAN{}, Interfaces: []switches.Interface{}, LAGs: []switches.Aggregate{},
	}
	pvids := make(map[string]int)
	for _, id := range slices.Sorted(maps.Keys(configured)) {
		row := configured[id]
		if _, local := kernel[bridge][id]; local != row.local {
			return switches.Inventory{}, fmt.Errorf("OpenWrt VLAN %d bridge membership differs between UCI and the kernel", id)
		}
		expected, err := configuredMembers(bridge, ports, row.ports)
		if err != nil {
			return switches.Inventory{}, err
		}
		vlan := switches.VLAN{ID: id, Name: row.name, Tagged: []string{}, Untagged: []string{}}
		for _, port := range slices.Sorted(maps.Keys(expected)) {
			flags := expected[port]
			live, ok := kernel[port][id]
			if !ok || flags.tagged != live.tagged || (flags.pvid && !live.pvid) {
				return switches.Inventory{}, fmt.Errorf("OpenWrt VLAN %d on %s differs between UCI and the kernel", id, port)
			}
			if live.pvid {
				if pvids[port] != 0 {
					return switches.Inventory{}, errors.New("OpenWrt DSA port has multiple kernel PVIDs")
				}
				pvids[port] = id
			}
			if live.tagged {
				vlan.Tagged = append(vlan.Tagged, port)
			} else {
				vlan.Untagged = append(vlan.Untagged, port)
			}
			delete(kernel[port], id)
		}
		out.VLANs = append(out.VLANs, vlan)
		delete(kernel[bridge], id)
	}
	for name, vlans := range kernel {
		if len(vlans) != 0 {
			return switches.Inventory{}, fmt.Errorf("OpenWrt kernel reports VLANs on %s absent from UCI", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(ports)) {
		port := ports[name]
		if port.bridge != bridge {
			continue
		}
		item := switches.Interface{Port: name, Isolated: port.isolated, Enabled: port.enabled}
		if pvid, ok := pvids[name]; ok {
			item.PVID = &pvid
		}
		item.LinkUp = port.linkUp()
		out.Interfaces = append(out.Interfaces, item)
	}
	return out, nil
}

func decodePortStatus(interfaces []switches.Interface, topology map[string]dsaPort) []switches.PortStatus {
	ports := make([]switches.PortStatus, 0, len(interfaces))
	for _, iface := range interfaces {
		port := topology[iface.Port]
		row := switches.PortStatus{Port: iface.Port, Enabled: iface.Enabled, LinkUp: port.linkUp()}
		if iface.Enabled != nil {
			row.Admin = "down"
			if *iface.Enabled {
				row.Admin = "up"
			}
		}
		if port.speedMbps > 0 {
			row.Negotiated = strconv.Itoa(port.speedMbps) + " Mbps"
			if port.duplex != "" {
				row.Negotiated += " " + port.duplex
			}
		}
		ports = append(ports, row)
	}
	return ports
}

func parseKernelVLANs(bridge string, ports map[string]dsaPort, text string) (map[string]map[int]vlanFlags, error) {
	const (
		pvidFlag     = 1 << 1
		untaggedFlag = 1 << 2
	)
	var rows [][]json.RawMessage
	if err := json.Unmarshal([]byte(text), &rows); err != nil || rows == nil {
		return nil, errors.New("invalid OpenWrt kernel bridge VLAN response")
	}
	out := make(map[string]map[int]vlanFlags)
	for _, row := range rows {
		var name string
		if len(row) != 2 || json.Unmarshal(row[0], &name) != nil || !interfaceName.MatchString(name) {
			return nil, errors.New("invalid OpenWrt kernel bridge VLAN device")
		}
		if name != bridge && ports[name].bridge != bridge {
			continue
		}
		var entries [][]*int
		if json.Unmarshal(row[1], &entries) != nil || entries == nil || out[name] != nil {
			return nil, errors.New("invalid or duplicate OpenWrt kernel bridge VLAN table")
		}
		vlans := make(map[int]vlanFlags)
		for _, entry := range entries {
			if len(entry) != 3 || entry[0] == nil || entry[1] == nil || entry[2] != nil {
				return nil, errors.New("invalid or compressed OpenWrt kernel VLAN entry")
			}
			id, flags := *entry[0], *entry[1]
			if _, duplicate := vlans[id]; id < 1 || id > 4094 || duplicate || flags & ^(pvidFlag|untaggedFlag) != 0 {
				return nil, errors.New("invalid or duplicate OpenWrt kernel VLAN entry")
			}
			vlans[id] = vlanFlags{tagged: flags&untaggedFlag == 0, pvid: flags&pvidFlag != 0}
		}
		out[name] = vlans
	}
	if out[bridge] == nil {
		return nil, errors.New("kernel did not return the selected OpenWrt bridge")
	}
	for name, port := range ports {
		if port.bridge == bridge && out[name] == nil {
			return nil, fmt.Errorf("kernel did not return OpenWrt DSA port %s", name)
		}
	}
	return out, nil
}

func configuredMembers(bridge string, ports map[string]dsaPort, members []string) (map[string]vlanFlags, error) {
	out := make(map[string]vlanFlags)
	for _, member := range members {
		port, suffix, hasSuffix := strings.Cut(member, ":")
		if !interfaceName.MatchString(port) || (hasSuffix &&
			!slices.Contains([]string{"t", "u", "*", "t*", "u*", "*t", "*u"}, suffix)) {
			return nil, errors.New("invalid OpenWrt UCI bridge VLAN member")
		}
		dsa, ok := ports[port]
		if !ok {
			continue
		}
		if dsa.bridge != bridge {
			return nil, fmt.Errorf("OpenWrt UCI refers to DSA port %s outside bridge %s", port, bridge)
		}
		if _, duplicate := out[port]; duplicate {
			return nil, errors.New("duplicate OpenWrt DSA VLAN member")
		}
		out[port] = vlanFlags{tagged: strings.Contains(suffix, "t"), pvid: strings.Contains(suffix, "*")}
	}
	return out, nil
}

func parseUCI(bridge, text string) (map[int]configuredVLAN, error) {
	sections := make(map[string]map[string][]string)
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("%w: OpenWrt did not report UCI bridge VLANs", switches.ErrUnsupported)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		key, value, ok := strings.Cut(line, "=")
		key, network := strings.CutPrefix(key, "network.")
		section, option, hasOption := strings.Cut(key, ".")
		if !ok || !network || section == "" {
			return nil, errors.New("invalid OpenWrt UCI bridge VLAN entry")
		}
		if !hasOption && value == "bridge-vlan" && sections[section] == nil {
			sections[section] = make(map[string][]string)
			continue
		}
		if !hasOption || sections[section] == nil || sections[section][option] != nil {
			return nil, errors.New("invalid or duplicate OpenWrt UCI bridge VLAN option")
		}
		fields, err := uciFields(value)
		if err != nil || (option != "ports" && option != "alias" && len(fields) != 1) {
			return nil, errors.New("invalid OpenWrt UCI bridge VLAN value")
		}
		sections[section][option] = fields
	}
	out := make(map[int]configuredVLAN)
	for _, options := range sections {
		if len(options["device"]) != 1 || len(options["vlan"]) != 1 {
			return nil, errors.New("incomplete OpenWrt UCI bridge VLAN section")
		}
		if options["device"][0] != bridge {
			continue
		}
		value := options["vlan"][0]
		id, err := strconv.ParseUint(value, 0, 16)
		if _, duplicate := out[int(id)]; err != nil || strings.Contains(value, "_") || id < 1 || id > 4094 || duplicate {
			return nil, errors.New("invalid or duplicate OpenWrt UCI VLAN ID")
		}
		local := true
		if value := options["local"]; len(value) != 0 {
			switch value[0] {
			case "1", "true":
			case "0", "false":
				local = false
			default:
				return nil, errors.New("invalid OpenWrt UCI bridge local setting")
			}
		}
		members := options["ports"]
		if len(members) == 1 {
			// UCI also accepts a scalar ports option; netifd treats its
			// space-delimited contents as a list.
			members = strings.Fields(members[0])
		}
		row := configuredVLAN{local: local, ports: members}
		for _, alias := range options["alias"] {
			if alias != "" {
				row.name = alias
				break
			}
		}
		out[int(id)] = row
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: selected OpenWrt bridge has no UCI VLANs", switches.ErrUnsupported)
	}
	return out, nil
}

func uciFields(value string) ([]string, error) {
	var fields []string
	for value != "" {
		var field strings.Builder
		for {
			afterQuote, ok := strings.CutPrefix(value, "'")
			part, rest, closed := strings.Cut(afterQuote, "'")
			if !ok || !closed {
				return nil, errors.New("invalid OpenWrt UCI quoting")
			}
			field.WriteString(part)
			// UCI prints an apostrophe as '\'' between quoted pieces.
			if continuation, escaped := strings.CutPrefix(rest, `\'`); escaped {
				field.WriteByte('\'')
				value = continuation
				continue
			}
			if rest != "" && rest[0] != ' ' {
				return nil, errors.New("invalid OpenWrt UCI quoting")
			}
			value = strings.TrimLeft(rest, " ")
			break
		}
		fields = append(fields, field.String())
	}
	return fields, nil
}
