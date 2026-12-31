package sodola

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	Model          = "SL-SWTGW218AS"
	Hardware       = "V1.1"
	Firmware       = "V1.9"
	portCount      = 9
	BackupSize     = 2626
	pvidOffset     = 1228
	vlanIndexStart = 1330
	vlanTableStart = 1396
	vlanSlots      = 32
	slotSize       = 26
)

type VLAN = switches.VLAN
type PortVLAN = switches.PortVLAN

// DecodeBackup checks the observed V1.1 / V1.9 layout and reads the physical
// VLAN membership and PVIDs. The image has no verified model marker or checksum.
func DecodeBackup(data []byte) ([]VLAN, []PortVLAN, error) {
	if len(data) != BackupSize {
		return nil, nil, fmt.Errorf("expected a %d-byte %s backup", BackupSize, Model)
	}
	ports := make([]PortVLAN, 0, portCount)
	for i := range portCount {
		pvid := int(binary.BigEndian.Uint16(data[pvidOffset+2*i:]))
		if pvid < 1 || pvid > 4094 {
			return nil, nil, errors.New("invalid backup PVID")
		}
		ports = append(ports, PortVLAN{Port: strconv.Itoa(i + 1), PVID: pvid})
	}

	var indexedIDs, recordIDs []int
	var vlans []VLAN
	for i := range vlanSlots {
		indexedID := binary.BigEndian.Uint16(data[vlanIndexStart+2*i:])
		if indexedID != 0xffff {
			indexedIDs = append(indexedIDs, int(indexedID))
		}
		slot := data[vlanTableStart+slotSize*i:][:slotSize]
		id := int(binary.BigEndian.Uint16(slot))
		if id == 0 {
			continue
		}
		if id < 1 || id > 4094 || slices.Contains(recordIDs, id) {
			return nil, nil, errors.New("invalid or duplicate backup VLAN ID")
		}
		members := binary.BigEndian.Uint16(slot[19:])
		tagged := binary.BigEndian.Uint16(slot[23:])
		if members>>portCount != 0 || tagged&^members != 0 {
			return nil, nil, errors.New("invalid backup VLAN membership")
		}
		name, _, _ := bytes.Cut(slot[2:18], []byte{0})
		vlans = append(vlans, VLAN{
			ID:       id,
			Name:     strings.ToValidUTF8(string(name), "\uFFFD"),
			Tagged:   backupPortList(tagged),
			Untagged: backupPortList(members &^ tagged),
		})
		recordIDs = append(recordIDs, id)
	}
	if len(indexedIDs) == 0 || !slices.Equal(indexedIDs, recordIDs) {
		return nil, nil, errors.New("backup VLAN index does not match the records")
	}
	slices.SortFunc(vlans, func(a, b VLAN) int { return a.ID - b.ID })
	return vlans, ports, nil
}

func backupPortList(bitmap uint16) []string {
	var ports []string
	for bit := range portCount {
		if bitmap&(1<<bit) != 0 {
			ports = append(ports, strconv.Itoa(bit+1))
		}
	}
	return ports
}
