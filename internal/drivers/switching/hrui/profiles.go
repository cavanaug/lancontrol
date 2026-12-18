package hrui

import (
	"fmt"
	"strings"

	"github.com/cavanaug/switchctl/internal/drivers/switching/sodola"
	"github.com/cavanaug/switchctl/internal/switches"
)

type modelProfile struct {
	title    string
	identity switches.Identity
	ports    int
	services func(*Device) switches.Services
}

var profiles = []modelProfile{{
	title:    "SL-SWTGW218AS",
	identity: switches.Identity{Brand: "SODOLA", Model: "SL-SWTGW218AS", Hardware: "V1.1", Firmware: "V1.9"},
	ports:    9,
	services: func(d *Device) switches.Services {
		return switches.Services{
			VLAN: d, PortVLAN: d, VLANEdit: d, PortEdit: d,
			VLANWrite: d, InterfaceWrite: d, ManagementIPv4Read: d,
			Status: d, Counters: d, MAC: d, STP: d, LAG: d, IGMP: d, Loop: d,
			IGMPConfigRead: d, IGMPGroupsRead: d, LoopConfigRead: d, LoopPortsRead: d,
			Backup: backupExporter{device: d, maxBytes: sodola.BackupSize, validate: func(data []byte) error {
				_, _, err := sodola.DecodeBackup(data)
				return err
			}},
		}
	},
}}

func recognizedTitle(title string) bool {
	for _, profile := range profiles {
		if strings.EqualFold(title, profile.title) {
			return true
		}
	}
	return false
}

func matchProfile(catalog []modelProfile, title string, identity Identity) (*modelProfile, error) {
	var match *modelProfile
	for i := range catalog {
		profile := &catalog[i]
		if strings.EqualFold(title, profile.title) && strings.EqualFold(identity.Model, profile.identity.Model) &&
			strings.EqualFold(identity.Hardware, profile.identity.Hardware) {
			// Retain the Smart-Web driver's case-insensitive firmware check.
			id := profile.identity
			id.Firmware = strings.ToUpper(identity.Firmware)
			if err := id.CheckFirmware(); err != nil {
				return nil, err
			}
			if !strings.EqualFold(identity.Firmware, profile.identity.Firmware) {
				continue
			}
			if match != nil {
				return nil, fmt.Errorf("ambiguous %s hardware and firmware profile", title)
			}
			match = profile
		}
	}
	if match == nil {
		return nil, fmt.Errorf("unsupported %s hardware or firmware: %w", title, switches.ErrUnsupported)
	}
	return match, nil
}
