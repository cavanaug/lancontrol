package openwrt

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) PortCounters(ctx context.Context) ([]switches.PortCounters, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// Inventory has already validated the bridge name and selected it for
	// this session. The scan checks live DSA membership and VLAN filtering.
	command := dsaPortScan + `    [ "$b" = "` + d.bridge + `" ] || break
    printf '%s %s' "${n##*/}" "$link"
    for f in tx_packets tx_errors rx_packets rx_errors rx_dropped tx_dropped; do
      value=$(cat "$n/statistics/$f" 2>/dev/null) || value=-
      printf ' %s' "$value"
    done
    printf '\n'
    break
  done
done`
	text, err := d.session.Command(ctx, "Read port counters", command)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("%w: selected OpenWrt bridge has no VLAN-filtering DSA ports", switches.ErrUnsupported)
	}
	rows := []switches.PortCounters{}
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 8 || !interfaceName.MatchString(fields[0]) || seen[fields[0]] {
			return nil, errors.New("invalid OpenWrt port counter row")
		}
		row := switches.PortCounters{Port: fields[0]}
		seen[row.Port] = true
		switch fields[1] {
		case "1":
			row.Link = "up"
		case "0":
			row.Link = "down"
		case "-":
		default:
			return nil, errors.New("invalid OpenWrt port counter link state")
		}
		for i, field := range []*uint64{&row.TXGood, &row.TXBad, &row.RXGood, &row.RXBad} {
			*field, err = strconv.ParseUint(fields[i+2], 10, 64)
			if err != nil {
				return nil, errors.New("OpenWrt port packet counters are unavailable or invalid")
			}
		}
		row.Traffic = switches.TrafficErrorTotals(row.RXBad, row.TXBad)
		for i, dropped := range []**uint32{&row.Traffic.In.Discards, &row.Traffic.Out.Discards} {
			text := fields[6+i]
			if text == "-" {
				continue
			}
			count, err := strconv.ParseUint(text, 10, 64)
			if err != nil {
				return nil, errors.New("invalid OpenWrt port discard counter")
			}
			*dropped = new(uint32(count))
		}
		rows = append(rows, row)
	}
	return rows, nil
}
