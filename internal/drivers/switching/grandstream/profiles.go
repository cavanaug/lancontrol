// Package grandstream implements the Grandstream GWN772x Layer 2 Lite web management protocol.
package grandstream

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	family   = "Grandstream GWN772x"
	maxVLANs = 32
)

type profile struct {
	brand           string
	model           string
	hardware        string
	firmware        string
	portCount       int
	copperPorts     int
	copperType      int
	sfpType         int
	poePorts        int
	poeBudgetWatts  int
	maxPoEPortWatts int
	lagSlots        int
	cfgFileIsSaved  bool
}

var profiles = []profile{
	{
		brand:           "Grandstream",
		model:           "GWN7721P",
		hardware:        "V1.1A",
		firmware:        "1.0.7.129",
		portCount:       10,
		copperPorts:     8,
		copperType:      1, // 2.5GE
		sfpType:         3, // 10G SFP+
		poePorts:        8,
		poeBudgetWatts:  130,
		maxPoEPortWatts: 30,
		lagSlots:        5,
		cfgFileIsSaved:  false, // 1.0.7.128+ changed get_cfgfile to export running config.
	},
	{
		brand:           "Grandstream",
		model:           "GWN7721P",
		hardware:        "V1.1A",
		firmware:        "1.0.7.128",
		portCount:       10,
		copperPorts:     8,
		copperType:      1, // 2.5GE
		sfpType:         3, // 10G SFP+
		poePorts:        8,
		poeBudgetWatts:  130,
		maxPoEPortWatts: 30,
		lagSlots:        5,
		cfgFileIsSaved:  false, // 1.0.7.128 changed get_cfgfile to export running config.
	},
}

func matchProfile(model, hardware, firmware string) (profile, bool) {
	for _, p := range profiles {
		if p.model == model && p.hardware == hardware && p.firmware == firmware {
			return p, true
		}
	}
	return profile{}, false
}

func (p profile) identity(boot string) switches.Identity {
	return switches.Identity{
		Brand:    p.brand,
		Model:    p.model,
		Hardware: p.hardware,
		Firmware: p.firmware,
		Boot:     boot,
	}
}

func (p profile) validPortNumber(pid int) bool {
	return pid >= 1 && pid <= p.portCount
}

func (p profile) parsePortID(port string) (int, bool) {
	n, err := strconv.Atoi(port)
	return n, err == nil && p.validPortNumber(n) && strconv.Itoa(n) == port
}

func (p profile) expectedPortType(pid int) int {
	if pid <= p.copperPorts {
		return p.copperType
	}
	return p.sfpType
}

// decodePortMap parses Grandstream's 1-based hex port bitmask (bit pid = 1 << pid).
// Accepts optional "0x"/"0X" prefix and "0" for empty membership.
func (p profile) decodePortMap(raw string) ([]string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, errors.New("Grandstream port bitmask is empty")
	}
	text = strings.TrimPrefix(strings.TrimPrefix(text, "0x"), "0X")
	mask, err := strconv.ParseUint(text, 16, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid Grandstream port bitmask %q", raw)
	}
	if mask&1 != 0 {
		return nil, fmt.Errorf("Grandstream port bitmask %q sets reserved bit 0", raw)
	}
	if mask>>uint(p.portCount+1) != 0 {
		return nil, fmt.Errorf("Grandstream port bitmask %q exceeds %d ports", raw, p.portCount)
	}
	ports := make([]string, 0, p.portCount)
	for pid := 1; pid <= p.portCount; pid++ {
		if mask&(uint64(1)<<uint(pid)) != 0 {
			ports = append(ports, strconv.Itoa(pid))
		}
	}
	return ports, nil
}

// encodePortMap formats 1-based physical port IDs as a lowercase hex bitmask
// matching the stock SPA's ee() helper (no "0x" prefix, "0" when empty).
func (p profile) encodePortMap(ports []string) (string, error) {
	var mask uint64
	for _, port := range ports {
		pid, ok := p.parsePortID(port)
		if !ok {
			return "", fmt.Errorf("%w: invalid Grandstream port %q", switches.ErrInvalidRequest, port)
		}
		bit := uint64(1) << uint(pid)
		if mask&bit != 0 {
			return "", fmt.Errorf("%w: duplicate Grandstream port %q", switches.ErrInvalidRequest, port)
		}
		mask |= bit
	}
	return strconv.FormatUint(mask, 16), nil
}

func validVLAN(id int) bool {
	return id >= 1 && id <= 4094
}
