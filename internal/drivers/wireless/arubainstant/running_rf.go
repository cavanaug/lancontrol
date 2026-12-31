package arubainstant

import (
	"context"
	"net"
	"regexp"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const instantRFAudit = `show amp-audit | include ^[[:space:]]*(per-ap-settings|(a|g)-channel|wifi[01]-mode|swarm-mode)[[:space:]]`

var instantAuditPower = regexp.MustCompile(`^-?[0-9]{1,2}(\.[0-9])?$`)

// runningAutoChannels reads only the local override policy. ARM channel
// eligibility, operational channel/width, and EIRP are not radio settings.
// Currently only the default tuple is qualified; omit unknown or manual
// settings rather than inferring Auto from an active BSS or a missing row.
func (ap *AP) runningAutoChannels(ctx context.Context, member localAP) map[wireless.Band]bool {
	out, err := ap.command(ctx, "Read radio config", instantRFAudit)
	rows := instantLines(out)
	if err != nil || len(rows) != 6 {
		return nil
	}
	header := strings.Fields(rows[0])
	if len(header) != 2 || header[0] != "per-ap-settings" {
		return nil
	}
	mac, err := net.ParseMAC(header[1])
	if err != nil || len(mac) != 6 || !strings.EqualFold(mac.String(), member.name) {
		return nil
	}
	values := make(map[string][]string, 5)
	for _, row := range rows[1:] {
		fields := strings.Fields(row)
		if len(fields) < 2 || values[fields[0]] != nil {
			return nil
		}
		switch fields[0] {
		case "swarm-mode", "wifi0-mode", "wifi1-mode":
			if len(fields) != 2 {
				return nil
			}
		case "a-channel", "g-channel":
			band := wireless.Band5GHz
			if fields[0] == "g-channel" {
				band = wireless.Band2GHz
			}
			if len(fields) != 3 || !instantAuditPower.MatchString(fields[2]) {
				return nil
			}
			if fields[1] == "0" {
				if fields[2] != "0" {
					return nil
				}
			} else if _, err := channel(fields[1], band); err != nil {
				return nil
			}
		default:
			return nil
		}
		values[fields[0]] = fields[1:]
	}
	if len(values) != 5 || values["swarm-mode"][0] != "standalone" {
		return nil
	}
	return map[wireless.Band]bool{
		wireless.Band5GHz: values["wifi0-mode"][0] == "access" && values["a-channel"][0] == "0",
		wireless.Band2GHz: values["wifi1-mode"][0] == "access" && values["g-channel"][0] == "0",
	}
}
