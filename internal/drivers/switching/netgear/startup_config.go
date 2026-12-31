package netgear

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

type startupConfig struct {
	vlans *startupVLANConfig
	dhcp  bool
}

type startupVLANConfig struct {
	names map[int]string
	ports map[string]*startupVLANPort
}

type startupVLANPort struct {
	pvid       int
	membership map[int]bool // true is tagged; false is untagged
}

var errUnknownStartupVLANGrammar = errors.New("unqualified NETGEAR startup VLAN syntax")
var errInvalidStartupConfig = errors.New("invalid NETGEAR startup configuration")

func decodeStartupConfig(data []byte, identity nativeSystemInfo) (startupConfig, error) {
	if !utf8.Valid(data) || (!bytes.HasSuffix(data, []byte("\n\n")) && !bytes.HasSuffix(data, []byte("\r\n\r\n"))) {
		return startupConfig{}, errInvalidStartupConfig
	}
	for _, char := range data {
		if char < ' ' && char != '\n' && char != '\r' && char != '\t' {
			return startupConfig{}, errInvalidStartupConfig
		}
	}
	header := map[string]string{}
	marker, body, ok := bytes.Cut(data, []byte("\n"))
	if !ok || string(bytes.TrimSuffix(marker, []byte("\r"))) != "SYSTEM CONFIG FILE ::= BEGIN" {
		return startupConfig{}, errInvalidStartupConfig
	}
	for len(body) != 0 {
		line, rest, _ := bytes.Cut(body, []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\r"))
		if string(line) == "!" {
			body = rest
			break
		}
		if !bytes.HasPrefix(line, []byte("! ")) {
			return startupConfig{}, errInvalidStartupConfig
		}
		key, value, ok := strings.Cut(string(line[2:]), ": ")
		if _, duplicate := header[key]; !ok || duplicate {
			return startupConfig{}, errInvalidStartupConfig
		}
		header[key] = value
		body = rest
	}
	mac := nativeSystemInfo{MAC: header["MAC Address"]}.baseMAC()
	firmware, _, _ := strings.Cut(header["Firmware Version"], " [")
	boot, _, _ := strings.Cut(header["Loader Version"], " [")
	if header["Model"] != identity.Model || firmware != identity.Firmware || boot != identity.Boot ||
		header["Serial Number"] != identity.Serial || mac == "" || mac != identity.baseMAC() {
		return startupConfig{}, errors.New("NETGEAR startup export does not match the authenticated chassis")
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return startupConfig{}, errInvalidStartupConfig
	}

	vlans, err := decodeStartupVLANs(body)
	if err != nil && !errors.Is(err, errUnknownStartupVLANGrammar) {
		return startupConfig{}, err
	}
	return startupConfig{vlans: vlans, dhcp: startupHasDHCP(body)}, nil
}

func startupHasDHCP(body []byte) bool {
	dhcp := false
	for raw := range bytes.SplitSeq(body, []byte("\n")) {
		line := string(bytes.TrimSuffix(raw, []byte("\r")))
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] == "!" {
			continue
		}
		switch {
		case line == "ip dhcp":
			if dhcp {
				return false
			}
			dhcp = true
		case len(fields) >= 3 && fields[0] == "ip" && fields[1] == "dhcp" && fields[2] == "snooping":
			// DHCP snooping does not select the management address mode.
		case fields[0] == "ip" && (fields[1] == "dhcp" || fields[1] == "address" || fields[1] == "bootp"),
			len(fields) >= 3 && fields[0] == "no" && fields[1] == "ip" &&
				(fields[2] == "dhcp" || fields[2] == "address" || fields[2] == "bootp"):
			return false
		}
	}
	return dhcp
}

func decodeStartupVLANs(body []byte) (*startupVLANConfig, error) {
	// The GS308T manual (VLAN Membership, Port PVID Settings, and
	// Table 66) defines these omissions in the stock text export.
	config := &startupVLANConfig{
		names: map[int]string{1: "Default", 2: "Auto-VoIP", 4089: "Auto-Video"},
		ports: make(map[string]*startupVLANPort, 8),
	}
	for i := 1; i <= 8; i++ {
		config.ports["g"+strconv.Itoa(i)] = &startupVLANPort{pvid: 1, membership: map[int]bool{1: false}}
	}
	seenVLAN, seenName := map[int]bool{}, map[int]bool{}
	seenPort := map[string]bool{}
	var vid int
	var port *startupVLANPort
	for raw := range bytes.SplitSeq(body, []byte("\n")) {
		line := string(bytes.TrimSuffix(raw, []byte("\r")))
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if line == "!" {
			vid, port = 0, nil
			continue
		}
		if fields[0] == "!" {
			continue
		}
		indented := line[0] == ' ' || line[0] == '\t'
		switch fields[0] {
		case "vlan":
			if indented || len(fields) != 2 {
				return nil, errUnknownStartupVLANGrammar
			}
			id, err := strconv.Atoi(fields[1])
			if err != nil || !validVID(id) || seenVLAN[id] {
				return nil, errInvalidStartupConfig
			}
			vid, port = id, nil
			seenVLAN[vid] = true
		case "interface":
			if indented || len(fields) != 2 || config.ports[fields[1]] == nil {
				return nil, errUnknownStartupVLANGrammar
			}
			if seenPort[fields[1]] {
				return nil, errInvalidStartupConfig
			}
			vid, port = 0, config.ports[fields[1]]
			seenPort[fields[1]] = true
		case "name":
			if vid == 0 {
				continue // The stock exporter also names unrelated objects.
			}
			_, quoted, _ := strings.Cut(strings.TrimSpace(line), "name")
			quoted = strings.TrimSpace(quoted)
			if !indented || seenName[vid] || len(quoted) < 2 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' {
				return nil, errInvalidStartupConfig
			}
			name := quoted[1 : len(quoted)-1]
			if len(name) > 32 || strings.ContainsAny(name, "\"\\\r\t") {
				return nil, errUnknownStartupVLANGrammar
			}
			config.names[vid], seenName[vid] = startupVLANName(vid, name), true
		case "switchport":
			if !indented || port == nil {
				return nil, errUnknownStartupVLANGrammar
			}
			if err := port.applyStartupSwitchport(fields); err != nil {
				return nil, err
			}
		default:
			if (indented && vid != 0) || startupMayAffectVLAN(fields, indented && port != nil) {
				return nil, errUnknownStartupVLANGrammar
			}
			if !indented {
				vid, port = 0, nil
			}
		}
	}
	// Stock emits all eight physical interface blocks, even where settings
	// within the block use defaults. Never infer defaults from missing blocks.
	if len(seenPort) != len(config.ports) {
		return nil, errInvalidStartupConfig
	}
	for vid := range seenVLAN {
		if _, exists := config.names[vid]; !exists {
			// A user VLAN with no named representation has an unknown default.
			return nil, errUnknownStartupVLANGrammar
		}
	}
	for _, port := range config.ports {
		if _, exists := config.names[port.pvid]; !exists {
			return nil, errInvalidStartupConfig
		}
		for vid := range port.membership {
			if _, exists := config.names[vid]; !exists {
				return nil, errInvalidStartupConfig
			}
		}
	}
	return config, nil
}

func startupVLANName(vid int, name string) string {
	// The authenticated UI uses a different case for the immutable VLAN 1
	// name, while the startup exporter omits the factory label.
	if vid == 1 && strings.EqualFold(name, "Default") {
		return "Default"
	}
	return name
}

func startupMayAffectVLAN(fields []string, inPort bool) bool {
	if (strings.EqualFold(fields[0], "no") || strings.EqualFold(fields[0], "default")) && len(fields) > 1 {
		fields = fields[1:]
	}
	switch strings.ToLower(fields[0]) {
	case "switchport", "vlan", "channel-group", "port-channel", "trunk", "interface":
		return true
	case "description", "shutdown", "speed", "duplex", "flowcontrol", "spanning-tree":
		return false
	default:
		return inPort
	}
}

func (port *startupVLANPort) applyStartupSwitchport(fields []string) error {
	if len(fields) == 4 && fields[1] == "hybrid" && fields[2] == "pvid" {
		vid, err := strconv.Atoi(fields[3])
		if err != nil || !validVID(vid) {
			return errInvalidStartupConfig
		}
		port.pvid = vid
		return nil
	}
	if len(fields) < 6 || fields[1] != "hybrid" || fields[2] != "allowed" || fields[3] != "vlan" {
		return errUnknownStartupVLANGrammar
	}
	vids, err := vlanIDs(fields[5])
	if err != nil {
		return errInvalidStartupConfig
	}
	switch {
	case len(fields) == 6 && fields[4] == "remove":
		for _, vid := range vids {
			delete(port.membership, vid)
		}
	case len(fields) == 7 && fields[4] == "add" && (fields[6] == "tagged" || fields[6] == "untagged"):
		for _, vid := range vids {
			port.membership[vid] = fields[6] == "tagged"
		}
	default:
		return errUnknownStartupVLANGrammar
	}
	return nil
}

func (d *device) readRunningStartupVLANs(ctx context.Context) (*startupVLANConfig, error) {
	vlans, ports, native, err := d.loadVLANViews(ctx)
	if err != nil {
		return nil, err
	}
	config := &startupVLANConfig{
		names: make(map[int]string, len(vlans)),
		ports: make(map[string]*startupVLANPort, d.profile.ports),
	}
	for i, port := range ports[:d.profile.ports] {
		row := native[i]
		if row.Dynamic == nil || row.Forbidden == nil || *row.Dynamic != "" || *row.Forbidden != "" {
			return nil, errors.New("NETGEAR physical port membership is missing or includes dynamic or forbidden VLANs")
		}
		config.ports[port.Port] = &startupVLANPort{pvid: port.PVID, membership: map[int]bool{}}
	}
	for _, vlan := range vlans {
		config.names[vlan.ID] = startupVLANName(vlan.ID, vlan.Name)
		for _, label := range vlan.Tagged {
			if port := config.ports[label]; port != nil {
				port.membership[vlan.ID] = true
			}
		}
		for _, label := range vlan.Untagged {
			if port := config.ports[label]; port != nil {
				port.membership[vlan.ID] = false
			}
		}
	}
	return config, nil
}
