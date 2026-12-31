package trendnetrpc

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	startupVLANEntry = "1.3.6.1.2.1.17.7.1.4.3.1."
	startupPVIDEntry = "1.3.6.1.2.1.17.7.1.4.5.1.1."
)

var errStartupVLANConfig = errors.New("invalid TRENDnet startup VLAN/PVID records")

type startupVLANMembership struct {
	egress, untagged string
	active           bool
}

func (row startupVLANMembership) physicalVLAN(id int) (switches.VLAN, error) {
	egress, err := startupPhysicalPorts(row.egress)
	if err != nil {
		return switches.VLAN{}, err
	}
	untagged, err := startupPhysicalPorts(row.untagged)
	if err != nil {
		return switches.VLAN{}, err
	}
	vlan := switches.VLAN{ID: id}
	for _, port := range untagged {
		vlan.Untagged = append(vlan.Untagged, strconv.Itoa(port))
	}
	for _, port := range egress {
		if !slices.Contains(untagged, port) {
			vlan.Tagged = append(vlan.Tagged, strconv.Itoa(port))
		}
	}
	return vlan, nil
}

func startupPhysicalPorts(value string) ([]int, error) {
	bitmap, err := hex.DecodeString(value)
	if err != nil {
		return nil, err
	}
	return portsFromBitmap(bitmap, PortCount)
}

type startupVLANConfig struct {
	vlans map[int]startupVLANMembership
	pvids map[int]int
}

func (c startupVLANConfig) equal(other startupVLANConfig) bool {
	return maps.Equal(c.vlans, other.vlans) && maps.Equal(c.pvids, other.pvids)
}

func (s *session) readRunningStartupVLANConfig(ctx context.Context) (startupVLANConfig, error) {
	vlans, err := s.vlans(ctx)
	if err != nil {
		return startupVLANConfig{}, err
	}
	interfaces, err := s.portVLANs(ctx)
	if err != nil {
		return startupVLANConfig{}, err
	}
	config := startupVLANConfig{vlans: make(map[int]startupVLANMembership, len(vlans)), pvids: make(map[int]int, len(interfaces))}
	for id, vlan := range vlans {
		config.vlans[id] = startupVLANMembership{
			egress: encodePorts(append(append([]int(nil), vlan.Tagged...), vlan.Untagged...)), untagged: encodePorts(vlan.Untagged), active: true,
		}
	}
	for id, port := range interfaces {
		config.pvids[id] = port.PVID
	}
	return config, nil
}

// The stock startup image stores Q-BRIDGE-MIB records, not the web RPC
// template's vendor OIDs. Decode only the claimed physical VLAN/PVID scope.
// The caller qualifies the image header and trailer before interpreting it.
func decodeStartupVLANConfig(image []byte) (startupVLANConfig, error) {
	payload := image[48:bytes.LastIndex(image, []byte("CKSUM:"))]
	config := startupVLANConfig{vlans: make(map[int]startupVLANMembership), pvids: make(map[int]int)}
	prefix, started := "", false
	for len(payload) != 0 {
		line, rest, terminated := bytes.Cut(payload, []byte("\n"))
		if !terminated {
			return startupVLANConfig{}, errStartupVLANConfig
		}
		if bytes.HasPrefix(line, []byte("@ ")) {
			fields := bytes.Fields(line)
			if len(fields) < 2 || len(fields) > 3 {
				return startupVLANConfig{}, errStartupVLANConfig
			}
			prefix, started = "", true
			if len(fields) == 3 {
				prefix = string(fields[2])
			}
			payload = rest
			continue
		}
		if !started {
			payload = rest
			continue
		}

		fields := bytes.SplitN(line, []byte("\t"), 5)
		if len(fields) < 4 || !bytes.Equal(fields[0], []byte("1")) && !bytes.Equal(fields[0], []byte("2")) {
			return startupVLANConfig{}, errStartupVLANConfig
		}
		kind, oid, tag := string(fields[0]), string(fields[1]), string(bytes.TrimSpace(fields[2]))
		value := fields[3]
		if tag == "4" {
			if len(fields) != 5 {
				return startupVLANConfig{}, errStartupVLANConfig
			}
			length, err := strconv.Atoi(string(bytes.TrimSpace(value)))
			offset := len(line) - len(fields[4])
			if err != nil || length < 0 || length >= len(payload)-offset || payload[offset+length] != '\n' {
				return startupVLANConfig{}, errStartupVLANConfig
			}
			value, rest = payload[offset:offset+length], payload[offset+length+1:]
		} else if len(fields) != 4 {
			return startupVLANConfig{}, errStartupVLANConfig
		}
		if strings.HasPrefix(oid, ".") {
			oid = prefix + oid
		}
		if err := config.readStartupRecord(oid, kind, tag, value); err != nil {
			return startupVLANConfig{}, err
		}
		payload = rest
	}
	if err := config.validateStartupRecords(); err != nil {
		return startupVLANConfig{}, err
	}
	return config, nil
}

func (c startupVLANConfig) readStartupRecord(oid, kind, tag string, value []byte) error {
	if id, ok := strings.CutPrefix(oid, startupPVIDEntry); ok {
		port, portErr := strconv.Atoi(id)
		pvid, pvidErr := strconv.Atoi(string(value))
		if portErr != nil || pvidErr != nil || kind != "2" || tag != "66" || !validVID(pvid) || port < 1 || port > PortCount+stockLAGCount {
			return errStartupVLANConfig
		}
		if port <= PortCount {
			if c.pvids[port] != 0 {
				return errStartupVLANConfig
			}
			c.pvids[port] = pvid
		}
		return nil
	}
	field, ok := strings.CutPrefix(oid, startupVLANEntry)
	if !ok {
		return nil
	}
	column, id, ok := strings.Cut(field, ".")
	vid, err := strconv.Atoi(id)
	if !ok || err != nil || !validVID(vid) {
		return errStartupVLANConfig
	}
	row := c.vlans[vid]
	switch column {
	case "2", "4":
		if kind != "2" || tag != "4" || len(value) != 8 || value[3]&0x0f != 0 || !bytes.Equal(value[4:], []byte{0, 0, 0, 0}) {
			return errStartupVLANConfig
		}
		if column == "2" && row.egress == "" {
			row.egress = hex.EncodeToString(value)
		} else if column == "4" && row.untagged == "" {
			row.untagged = hex.EncodeToString(value)
		} else {
			return errStartupVLANConfig
		}
	case "5":
		// The file creates the row and later activates it. Only the
		// final active row is evidence of configured startup membership.
		if kind == "1" && tag == "2" && string(value) == "5" {
			break
		}
		if kind != "2" || tag != "2" || string(value) != "1" || row.active {
			return errStartupVLANConfig
		}
		row.active = true
	}
	c.vlans[vid] = row
	return nil
}

func (c startupVLANConfig) validateStartupRecords() error {
	if !c.vlans[1].active || len(c.pvids) != PortCount {
		return errStartupVLANConfig
	}
	for _, row := range c.vlans {
		if !row.active || row.egress == "" || row.untagged == "" {
			return errStartupVLANConfig
		}
		egress, _ := hex.DecodeString(row.egress)
		untagged, _ := hex.DecodeString(row.untagged)
		for i := range egress {
			if untagged[i]&^egress[i] != 0 {
				return errStartupVLANConfig
			}
		}
	}
	for _, vid := range c.pvids {
		if !c.vlans[vid].active {
			return errStartupVLANConfig
		}
	}
	return nil
}
