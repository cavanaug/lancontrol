package openwrt

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

var bridgeID = regexp.MustCompile(`^[0-9a-f]{4}\.[0-9a-f]{12}$`)

func (d *device) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	// Read only the kernel's bridge state. netifd configuration and
	// userspace STP daemons may report a different protocol or state.
	command := `br="/sys/class/net/` + d.bridge + `/bridge"
[ "$(cat "$br/vlan_filtering" 2>/dev/null)" = 1 ] || exit 1
stp=$(cat "$br/stp_state") || exit 1
printf 'bridge %s' "$stp"
for f in priority bridge_id root_id root_port root_path_cost; do
  v=$(cat "$br/$f") || exit 1
  printf ' %s' "$v"
done
`
	if d.supportsGLMT6000() {
		command += `if [ "$stp" = 1 ]; then
  for f in hello_time max_age forward_delay; do
    v=$(cat "$br/$f") || exit 1
    printf ' %s' "$v"
  done
fi
`
	}
	command += `printf '\n'
` + dsaPortScan + `    [ "$b" = "` + d.bridge + `" ] || break
    printf 'port %s' "${n##*/}"
    for f in port_no state path_cost priority; do
      v=$(cat "$n/brport/$f") || exit 1
      printf ' %s' "$v"
    done
    printf '\n'
    break
  done
done`
	text, err := d.session.Command(ctx, "Read spanning tree", command)
	if err != nil {
		return switches.STPStatus{}, err
	}
	return parseSpanningTree(text)
}

func parseSpanningTree(text string) (switches.STPStatus, error) {
	header, remaining, _ := strings.Cut(strings.TrimSpace(text), "\n")
	fields := strings.Fields(header)
	if (len(fields) != 7 && len(fields) != 10) || fields[0] != "bridge" ||
		!bridgeID.MatchString(fields[3]) || !bridgeID.MatchString(fields[4]) {
		return switches.STPStatus{}, errors.New("invalid OpenWrt spanning tree bridge data")
	}
	mode, errMode := strconv.ParseUint(fields[1], 10, 8)
	priority, errPriority := strconv.ParseUint(fields[2], 10, 16)
	rootPort, errPort := strconv.ParseUint(fields[5], 10, 16)
	rootCost, errCost := strconv.ParseUint(fields[6], 10, 32)
	if errMode != nil || errPriority != nil || errPort != nil || errCost != nil || mode > 2 {
		return switches.STPStatus{}, errors.New("invalid OpenWrt spanning tree bridge attributes")
	}
	status := switches.STPStatus{
		Enabled: mode != 0, BridgeID: fields[3], Priority: strconv.FormatUint(priority, 10),
	}
	if mode == 1 {
		cost := uint32(rootCost)
		status.Version, status.RootBridgeID, status.RootPathCost = "stp", fields[4], &cost
		if len(fields) == 10 {
			for i, timer := range []*string{&status.Hello, &status.MaxAge, &status.Forward} {
				ticks, err := strconv.ParseUint(fields[7+i], 10, 32)
				if err != nil {
					return switches.STPStatus{}, errors.New("invalid OpenWrt spanning tree timer")
				}
				// The arm64 bridge sysfs ABI uses USER_HZ (100 ticks/second).
				*timer = strconv.FormatFloat(float64(ticks)/100, 'f', -1, 64)
			}
		}
	}
	seenPorts, seenNumbers := make(map[string]bool), make(map[uint64]bool)
	states := [...]string{"disabled", "listening", "learning", "forwarding", "blocking"}
	for line := range strings.SplitSeq(remaining, "\n") {
		row := strings.Fields(line)
		if len(row) != 6 || row[0] != "port" || !interfaceName.MatchString(row[1]) || seenPorts[row[1]] {
			return switches.STPStatus{}, errors.New("invalid or duplicate OpenWrt spanning tree port")
		}
		number, errNumber := strconv.ParseUint(row[2], 0, 16)
		state, errState := strconv.ParseUint(row[3], 10, 8)
		cost, errCost := strconv.ParseUint(row[4], 10, 32)
		priority, errPriority := strconv.ParseUint(row[5], 10, 8)
		if errNumber != nil || errState != nil || errCost != nil || errPriority != nil ||
			number == 0 || seenNumbers[number] || state >= uint64(len(states)) {
			return switches.STPStatus{}, errors.New("invalid OpenWrt spanning tree port attributes")
		}
		seenPorts[row[1]], seenNumbers[number] = true, true
		port := switches.STPPort{
			Port: row[1], State: states[state], PathCost: strconv.FormatUint(cost, 10),
			Priority: strconv.FormatUint(priority, 10),
		}
		if mode == 1 && number == rootPort && state != 0 {
			status.RootPort, port.Role = port.Port, "root"
		}
		status.Ports = append(status.Ports, port.WithTopologyKinds(status.Version))
	}
	if len(status.Ports) == 0 {
		return switches.STPStatus{}, fmt.Errorf("%w: selected OpenWrt bridge has no DSA spanning tree ports", switches.ErrUnsupported)
	}
	return status, nil
}
