package hrui

import (
	"fmt"
	"strings"

	"github.com/cavanaug/switchctl/internal/drivers/switching/sodola"
	"github.com/cavanaug/switchctl/internal/switches"
)

type modelProfile struct {
	title        string
	identity     switches.Identity
	ports        int
	draft        bool
	staticTrunks bool
	services     func(*Device) switches.Services
}

var profiles = []modelProfile{{
	title:    "SL-SWTGW218AS",
	identity: switches.Identity{Brand: "SODOLA", Model: "SL-SWTGW218AS", Hardware: "V1.1", Firmware: "V1.9"},
	ports:    9,
	services: func(d *Device) switches.Services {
		return switches.Services{
			VLAN: d, PortVLAN: d, VLANEdit: d, PortEdit: d,
			VLANWrite: d, InterfaceWrite: d, ChangeSet: changeSetWriter{d}, ManagementIPv4Read: d,
			Status: d, Counters: d, MAC: d, STP: d, LAG: d, IGMP: d, Loop: d,
			IGMPConfigRead: d, IGMPGroupsRead: d, LoopConfigRead: d, LoopPortsRead: d,
			Backup: backupExporter{device: d, maxBytes: sodola.BackupSize, validate: func(data []byte) error {
				_, _, err := sodola.DecodeBackup(data)
				return err
			}},
		}
	},
}, {
	title:    "ZX-SWTGW218AS",
	identity: switches.Identity{Brand: "Horaco", Model: "ZX-SWTGW218AS", Hardware: "V1.1", Firmware: "V1.9.1"},
	ports:    9,
	draft:    true,
	services: draftVLANServices,
}, {
	title:    "ZX-SWTG124AS",
	identity: switches.Identity{Brand: "Horaco", Model: "ZX-SWTG124AS", Hardware: "V1.0", Firmware: "V1.9"},
	ports:    6,
	draft:    true,
	services: draftVLANServices,
}, {
	title:        "SL-SWTGW215AS",
	identity:     switches.Identity{Brand: "SODOLA", Model: "SL-SWTGW215AS", Hardware: "V1.1", Firmware: "V1.3"},
	ports:        6,
	draft:        true,
	staticTrunks: true,
	services:     draftVLANServices,
}}

func draftVLANServices(d *Device) switches.Services {
	return switches.Services{
		VLAN: d, PortVLAN: d, VLANEdit: d, PortEdit: d,
		VLANWrite: d, InterfaceWrite: d, Status: d, Counters: d, LAG: d,
	}
}

func recognizedTitle(title string, verifiedOnly bool) bool {
	for _, profile := range profiles {
		if strings.EqualFold(title, profile.title) && (!verifiedOnly || !profile.draft) {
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
			firmwareMatches := strings.EqualFold(identity.Firmware, profile.identity.Firmware)
			if profile.draft && !firmwareMatches {
				// An admitted draft build is not an upgrade recommendation.
				continue
			}
			// Retain the Smart-Web driver's case-insensitive firmware check.
			id := profile.identity
			id.Firmware = strings.ToUpper(identity.Firmware)
			if err := id.CheckFirmware(); err != nil {
				return nil, err
			}
			if !firmwareMatches {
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
