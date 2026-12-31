package arubainstant

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	instantSystemName = "show running-config | include ^name[[:space:]]"
	instantNTPPeers   = "show running-config | include ^ntp-server[[:space:]]"
	instantNTPStatus  = "show ntp status"
)

var instantUptime = regexp.MustCompile(`(?m)^AP uptime is (?:([0-9]{1,8}) days? )?(?:([0-9]{1,2}) hours? )?(?:([0-9]{1,2}) minutes? )?([0-9]{1,2}) seconds?$`)

func (ap *AP) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	local, err := ap.localInventory(ctx)
	if err != nil {
		return switches.SystemInfo{}, err
	}
	version, err := ap.command(ctx, "Read system version", showVersion)
	if err != nil || !versionRE.MatchString(version) || !buildRE.MatchString(version) {
		return switches.SystemInfo{}, instantReadUnavailable("did not verify running system version")
	}
	uptime := instantUptime.FindAllStringSubmatch(version, -1)
	if len(uptime) != 1 {
		return switches.SystemInfo{}, instantReadUnavailable("did not return an unambiguous AP uptime")
	}
	var seconds uint64
	for i, scale := range []uint64{86400, 3600, 60, 1} {
		n, _ := strconv.ParseUint(uptime[0][i+1], 10, 64)
		seconds += n * scale
	}
	raw, err := ap.command(ctx, "Read system name", instantSystemName)
	name, valid := parseInstantSystemName(raw)
	if err != nil || !valid {
		return switches.SystemInfo{}, instantReadUnavailable("did not verify the configured system name")
	}
	info := switches.SystemInfo{SerialNumber: local.serial, UptimeSeconds: &seconds}
	if name != "" {
		info.Settings = &switches.SystemSettings{Name: &name}
	}
	return info, nil
}

func parseInstantSystemName(raw string) (string, bool) {
	doc, ok := parseInstantConfig(raw)
	if !ok {
		return "", false
	}
	return decodeInstantSystemName(doc)
}

func decodeInstantSystemName(doc []instantConfigStatement) (string, bool) {
	if len(doc) == 0 {
		return "", true
	}
	if len(doc) != 1 || doc[0].command != "name" || len(doc[0].children) != 0 || doc[0].args == "" || strings.ContainsFunc(doc[0].args, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return "", false
	}
	return doc[0].args, true
}

func (ap *AP) NTP(ctx context.Context) (switches.NTPConfig, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if _, err := ap.localInventory(ctx); err != nil {
		return switches.NTPConfig{}, err
	}
	return ap.readNTP(ctx)
}

func (ap *AP) readNTP(ctx context.Context) (switches.NTPConfig, error) {
	bad := func() (switches.NTPConfig, error) {
		return switches.NTPConfig{}, instantReadUnavailable("did not return a consistent NTP configuration and status")
	}
	out, err := ap.command(ctx, "Read NTP", instantNTPPeers)
	if err != nil {
		return bad()
	}
	doc, valid := parseInstantConfig(out)
	if !valid {
		return bad()
	}
	ntp, valid := decodeInstantNTPPeers(doc)
	if !valid {
		return bad()
	}
	out, err = ap.command(ctx, "Read NTP status", instantNTPStatus)
	if err != nil {
		return bad()
	}
	status, err := parseInstantNTPStatus(out)
	if err != nil {
		return bad()
	}
	ntp.Status = status
	return ntp, nil
}

func decodeInstantNTPPeers(doc []instantConfigStatement) (switches.NTPConfig, bool) {
	ntp := switches.NTPConfig{Mode: "unicast", Servers: []switches.NTPServer{}}
	seen := map[string]bool{}
	for _, row := range doc {
		if row.command != "ntp-server" || len(row.children) != 0 || len(strings.Fields(row.args)) != 1 {
			return switches.NTPConfig{}, false
		}
		for _, host := range strings.Split(row.args, ",") {
			key := switches.NTPHostKey(host)
			if key == "" || seen[key] {
				return switches.NTPConfig{}, false
			}
			seen[key] = true
			ntp.Servers = append(ntp.Servers, switches.NTPServer{Host: host})
		}
	}
	return ntp, true
}

func parseInstantNTPStatus(raw string) (*switches.NTPStatus, error) {
	bad := fmt.Errorf("invalid Aruba Instant NTP status")
	lines := instantLines(raw)
	if len(lines) < 5 || lines[0] != "Ntp Status" || !divider.MatchString(lines[1]) ||
		strings.Join(strings.Fields(lines[2]), " ") != "remote refid st t when poll reach delay offset jitter" ||
		!divider.MatchString(lines[3]) || !strings.HasPrefix(lines[len(lines)-1], "* conductor synced, # conductor unsynced,") {
		return nil, bad
	}
	var status *switches.NTPStatus
	for _, row := range lines[4 : len(lines)-1] {
		fields := strings.Fields(row)
		if len(fields) != 10 {
			return nil, bad
		}
		mark := fields[0][0]
		host := strings.TrimLeft(fields[0], "*#+-x~")
		stratum, err := strconv.Atoi(fields[2])
		if _, addrErr := netip.ParseAddr(host); addrErr != nil || err != nil || stratum < 0 || stratum > 16 || fields[3] != "u" {
			return nil, bad
		}
		if mark == '*' {
			if status != nil || stratum == 0 || stratum == 16 {
				return nil, bad
			}
			status = &switches.NTPStatus{Server: host, Stratum: stratum}
		}
	}
	return status, nil
}
