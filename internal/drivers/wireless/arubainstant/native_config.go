package arubainstant

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	instantConfigVersion = "8.13.2.0-8.13.2"
	instantRunningVLANs  = `show running-config | include ^(version|vlan-name|vlan)([[:space:]]|$)`
	instantRunningWired  = `show running-config | include ^(version|name|ntp-server|syslog-server|vlan-name|vlan)([[:space:]]|$)`
)

// instantConfigStatement preserves Aruba's top-level/indented distinction. A
// child belongs to its enclosing statement, not to another stanza that happens
// to use the same keyword. Unknown statements are left to the typed decoder.
// Use this parser only on operation-specific native projections in production.
type instantConfigStatement struct {
	command, args string
	children      []instantConfigStatement
}

func parseInstantConfig(raw string) ([]instantConfigStatement, bool) {
	var document []instantConfigStatement
	var inStanza bool
	for line := range strings.SplitSeq(raw, "\n") {
		text := strings.Trim(line, " 	\r")
		if text == "" || text == "!" {
			inStanza = false
			continue
		}
		if strings.HasPrefix(text, "^") || strings.HasPrefix(text, "%") {
			return nil, false
		}
		command, args := text, ""
		if i := strings.IndexAny(text, " \t"); i >= 0 {
			command, args = text[:i], strings.TrimLeft(text[i:], " \t")
		}
		row := instantConfigStatement{command: command, args: args}
		if line[0] != ' ' && line[0] != '	' {
			document = append(document, row)
			inStanza = true
			continue
		}
		if !inStanza {
			return nil, false
		}
		parent := &document[len(document)-1]
		parent.children = append(parent.children, row)
	}
	return document, true
}

// Caller holds ap.mu and has checked the local AP identity.
func (ap *AP) readInstantVLANDefinitions(ctx context.Context) ([]switches.VLANDefinition, error) {
	raw, err := ap.command(ctx, "Read VLAN config", instantRunningVLANs)
	if err != nil {
		return nil, err
	}
	rows, ok := parseInstantVLANDefinitions(raw)
	if !ok {
		return nil, instantReadUnavailable("did not verify running VLAN name mappings")
	}
	return rows, nil
}

func parseInstantVLANDefinitions(raw string) ([]switches.VLANDefinition, bool) {
	doc, ok := parseInstantConfig(raw)
	if !ok || len(doc) == 0 || doc[0].command != "version" || doc[0].args != instantConfigVersion {
		return nil, false
	}
	return decodeInstantVLANDefinitions(doc)
}

func decodeInstantVLANDefinitions(doc []instantConfigStatement) ([]switches.VLANDefinition, bool) {
	declared, mapped := map[string]bool{}, map[string]bool{}
	ids := map[int]bool{}
	rows := []switches.VLANDefinition{}
	validName := func(name string) bool {
		return name != "" && !strings.ContainsAny(name, `"\`) && !strings.ContainsFunc(name, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		})
	}
	for _, row := range doc[1:] {
		if len(row.children) != 0 {
			return nil, false
		}
		switch row.command {
		case "vlan-name":
			key := strings.ToLower(row.args)
			if !validName(row.args) || declared[key] {
				return nil, false
			}
			declared[key] = true
		case "vlan":
			fields := strings.Fields(row.args)
			if len(fields) != 2 || !validName(fields[0]) {
				return nil, false
			}
			key := strings.ToLower(fields[0])
			id, ok := instantVLANNumber(fields[1], 1, 4094)
			if !ok || ids[id] || mapped[key] {
				return nil, false
			}
			mapped[key], ids[id] = true, true
			rows = append(rows, switches.VLANDefinition{ID: id, Name: fields[0]})
		default:
			return nil, false
		}
	}
	if len(doc[0].children) != 0 || len(declared) != len(mapped) {
		return nil, false
	}
	for name := range mapped {
		if !declared[name] {
			return nil, false
		}
	}
	slices.SortFunc(rows, func(a, b switches.VLANDefinition) int { return a.ID - b.ID })
	return rows, true
}

func (ap *AP) VLANDefinitions(ctx context.Context) ([]switches.VLANDefinition, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if _, err := ap.localInventory(ctx); err != nil {
		return nil, err
	}
	return ap.readInstantVLANDefinitions(ctx)
}

func (ap *AP) RunningConfigSettings(ctx context.Context) (switches.RunningConfigSettings, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if _, err := ap.displayMember(ctx); err != nil {
		return switches.RunningConfigSettings{}, err
	}
	raw, err := ap.command(ctx, "Read wired config", instantRunningWired)
	if err != nil {
		return switches.RunningConfigSettings{}, err
	}
	doc, ok := parseInstantConfig(raw)
	bad := instantReadUnavailable("did not verify running wired configuration")
	if !ok || len(doc) == 0 || doc[0].command != "version" || doc[0].args != instantConfigVersion || len(doc[0].children) != 0 {
		return switches.RunningConfigSettings{}, bad
	}
	var name, peers, collectors []instantConfigStatement
	vlans := []instantConfigStatement{doc[0]}
	for _, row := range doc[1:] {
		switch row.command {
		case "name":
			name = append(name, row)
		case "ntp-server":
			peers = append(peers, row)
		case "syslog-server":
			collectors = append(collectors, row)
		case "vlan-name", "vlan":
			vlans = append(vlans, row)
		default:
			return switches.RunningConfigSettings{}, bad
		}
	}
	hostname, nameOK := decodeInstantSystemName(name)
	ntp, ntpOK := decodeInstantNTPPeers(peers)
	syslog, logOK := decodeInstantSyslogCollectors(collectors)
	definitions, vlanOK := decodeInstantVLANDefinitions(vlans)
	if !nameOK || !ntpOK || !logOK || !vlanOK {
		return switches.RunningConfigSettings{}, bad
	}
	cfg := switches.RunningConfigSettings{NTP: ntp, Syslog: syslog, VLANs: definitions}
	if hostname != "" {
		cfg.System.Settings = &switches.SystemSettings{Name: &hostname}
	}
	return cfg, nil
}
