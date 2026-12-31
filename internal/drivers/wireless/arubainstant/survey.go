package arubainstant

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const showARMSummary = "show ap arm rf-summary"

var (
	armSummaryColumns = []string{"phy-type", "channel", "retry", "phy-err", "mac-err", "noise", "util(Qual)", "cov-idx(Total)", "intf_idx(Total)"}
	armSummaryFooter  = regexp.MustCompile(`^Columns:util\(Qual\): ch-util/rx/tx/ext-ch-util/quality\s*$`)
)

// Survey reads cached ARM utilization; it does not start an RF scan.
func (ap *AP) Survey(ctx context.Context) ([]wireless.Survey, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	before, err := ap.displayMember(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := ap.command(ctx, "Read radio survey", showARMSummary)
	if err != nil {
		return nil, err
	}
	rows, err := parseARMSurvey(raw, before)
	if err != nil {
		return nil, err
	}
	after, err := ap.localInventory(ctx)
	if err != nil {
		ap.snapshots.Invalidate(memberGroup)
		return nil, err
	}
	if before.address != after.address {
		ap.snapshots.Invalidate(memberGroup)
		return nil, wireless.OperationFailed("Aruba Instant AP address changed during survey; reconnect")
	}
	for i, ch := range before.channels {
		next := after.channels[i]
		if (ch == nil) != (next == nil) || ch != nil && *ch != *next {
			ap.snapshots.Invalidate(memberGroup)
			return nil, wireless.OperationFailed("Aruba Instant operating channel changed during survey; retry the read")
		}
	}
	return rows, nil
}

func parseARMSurvey(raw string, member localAP) ([]wireless.Survey, error) {
	_, rows, err := rfTable(raw, "Channel Summary", armSummaryFooter, armSummaryColumns)
	if err != nil || len(rows) == 0 {
		return nil, badInventory()
	}
	out := make([]wireless.Survey, 0, len(rows))
	seen := make(map[int]bool, len(rows))
	for _, row := range rows {
		fields := strings.Fields(row)
		if len(fields) != len(armSummaryColumns) || !decimalChannel.MatchString(fields[1]) {
			return nil, badInventory()
		}
		var index int
		switch fields[0] {
		case "5GHz":
			index = 0
		case "2.4GHz":
			index = 1
		default:
			return nil, badInventory()
		}
		band := radioBand(index)
		ch, err := channel(fields[1], band)
		mhz := frequency(ch, band)
		if err != nil || seen[mhz] {
			return nil, badInventory()
		}
		seen[mhz] = true
		util := strings.Split(fields[6], "/")
		if len(util) != 5 {
			return nil, badInventory()
		}
		var percent float64
		for i, field := range util {
			value, err := strconv.ParseUint(field, 10, 8)
			if err != nil || value > 100 {
				return nil, badInventory()
			}
			if i == 0 {
				percent = float64(value)
			}
		}
		current := member.channels[index]
		// ARM does not report cumulative airtime here; the noise column is
		// not qualified in dBm. Leave those measurements absent.
		out = append(out, wireless.Survey{RadioID: radioID(band), FrequencyMHz: mhz, InUse: current != nil && *current == ch, Utilization: &percent})
	}
	return out, nil
}
