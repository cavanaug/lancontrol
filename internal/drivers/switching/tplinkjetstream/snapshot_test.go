package tplinkjetstream

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func demoEnvelope(t *testing.T, code int, data any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"data": data, "success": true, "timeout": false, "errorcode": code})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The demo tables are projected to the fields used by the decoder.
// The documentation IPv4 address and the additional VLANs are synthetic.
func demoTables(t *testing.T, model, hardware, firmware, boot string, copper, sfp int) Responses {
	t.Helper()
	n := copper + sfp
	ports, config, portVLANs := make([]map[string]any, 0, n), make([]map[string]any, 0, n), make([]map[string]any, 0, n)
	for i := n; i >= 1; i-- {
		port := fmt.Sprintf("1/0/%d", i)
		portType, configType, media, link := 0, 0, 0, 0
		if i > copper {
			portType, configType, media = 2, 1, 1
		}
		if i == 2 {
			link = 1
		}
		ports = append(ports, map[string]any{"port": port, "type": portType, "mediaType": media, "linkStatus": link, "state": 1})
		config = append(config, map[string]any{"port": port, "type": configType, "key": port, "description": "", "status": 1, "lag": "--", "speed": 0, "duplex": 0, "flowControl": 0})
		portVLANs = append(portVLANs, map[string]any{"port": port, "key": port, "pvid": 1, "frame_type": 0, "ingress_check": 1, "lag": "---"})
	}
	return Responses{
		SystemSummary: demoEnvelope(t, 0, map[string]string{"hw_version": model + " " + hardware, "fw_version": firmware, "bl_version": boot, "dev_name": "custom name"}),
		Ports:         demoEnvelope(t, -1, ports),
		PortConfig:    demoEnvelope(t, 0, config),
		PortVLANs:     demoEnvelope(t, -1, portVLANs),
		VLANs: demoEnvelope(t, 0, []map[string]any{
			{"vlanid": 1, "key": 1, "name": "System-VLAN", "member1": fmt.Sprintf("1/0/1-%d", n), "member2": ""},
			{"vlanid": 20, "key": 20, "name": "lab", "member1": "1/0/4", "member2": "1/0/7-8"},
		}),
		LAGs: demoEnvelope(t, 0, []any{}),
		IPv4Interfaces: demoEnvelope(t, -1, []map[string]any{
			{"type": 0, "vlan": 1, "mode": 2, "ip": "192.0.2.1", "mask": "255.255.255.0", "admin_status": 1, "intf_status": 1, "key": "0:1"},
		}),
	}
}

func sg2008(t *testing.T) Responses {
	return demoTables(t, "SG2008", "4.30", "4.30.0 Build 20251111 Rel.67974", "TP-Link  BOOTUTIL(v1.0.0)", 8, 0)
}

func TestDecodeSnapshotQualifiesExactDemoProfiles(t *testing.T) {
	for _, profile := range []struct {
		model, hardware, firmware, boot string
		copper, sfp                     int
	}{
		{"SG2210P", "5.30", "5.30.0 Build 20251203 Rel.69581", "TP-Link  BOOTUTIL(v1.0.0)", 8, 2},
		{"SG2008", "4.30", "4.30.0 Build 20251111 Rel.67974", "TP-Link  BOOTUTIL(v1.0.1)", 8, 0},
		{"S4500-8G", "1.0", "1.0.0 Build 20230619 Rel.62796", "TP-LINK  BOOTUTIL(v1.0.0)", 8, 0},
		{"TL-SG3428MP", "6.0", "6.0.4 Build 20231204 Rel.54055", "TP-LINK  BOOTUTIL(v1.0.0)", 24, 4},
		{"SG3428XMPP", "1.0", "1.0.0 Build 20240409 Rel.58776", "TP-Link  BOOTUTIL(v1.0.0)", 24, 4},
		{"SG3428XPP-M2", "1.20", "1.20.0 Build 20231013 Rel.67516", "TP-Link  BOOTUTIL(v1.0.0)", 24, 4},
		{"SG3428MP", "6.20", "6.20.0 Build 20231019 Rel.60485", "TP-LINK  BOOTUTIL(v1.0.0)", 24, 4},
		{"TL-SG3428X-M2", "1.0", "1.0.1 Build 20230410 Rel.67448", "TP-Link  BOOTUTIL(v1.0.0)", 24, 4},
	} {
		t.Run(profile.model, func(t *testing.T) {
			data := demoTables(t, profile.model, profile.hardware, profile.firmware, profile.boot, profile.copper, profile.sfp)
			got, err := DecodeSnapshot(data)
			if err != nil {
				t.Fatal(err)
			}
			if got.Identity.Brand != "TP-Link" || got.Identity.Model != profile.model || got.Identity.Hardware != profile.hardware ||
				got.Identity.Firmware != profile.firmware || got.Identity.Boot != profile.boot {
				t.Fatalf("identity = %+v", got.Identity)
			}
			ports := got.Inventory.Interfaces
			if len(ports) != profile.copper+profile.sfp || ports[0].Port != "1/0/1" || ports[1].Port != "1/0/2" ||
				ports[1].LinkUp == nil || !*ports[1].LinkUp || ports[1].Enabled == nil || !*ports[1].Enabled ||
				ports[1].Description == nil || *ports[1].Description != "" || ports[1].PVID == nil ||
				*ports[1].PVID != 1 || ports[1].Admission != "all" {
				t.Fatalf("unexpected interface inventory: %+v", ports)
			}
			vlans := got.Inventory.VLANs
			if len(vlans) != 2 || vlans[0].Tagged == nil || len(vlans[0].Untagged) != len(ports) ||
				vlans[1].ID != 20 || fmt.Sprint(vlans[1].Untagged) != "[1/0/4]" || fmt.Sprint(vlans[1].Tagged) != "[1/0/7 1/0/8]" || got.Inventory.LAGs == nil {
				t.Fatalf("unexpected VLAN inventory: %+v", vlans)
			}
			ip := got.VLANIPv4
			if len(ip) != 1 || ip[0].VLAN != 1 || ip[0].Mode != "dhcp" || ip[0].Address.String() != "192.0.2.1/24" {
				t.Fatalf("VLAN IPv4 = %+v", ip)
			}
		})
	}
}

func TestDecodeSnapshotRejectsUnqualifiedOrIncompleteData(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(Responses) Responses
		want   error
	}{
		{"unknown build", func(s Responses) Responses {
			s.SystemSummary = []byte(`{"success":true,"errorcode":0,"timeout":false,"data":{"hw_version":"SG2008 4.30","fw_version":"4.30.0 Build 20251112 Rel.67974","bl_version":"TP-Link  BOOTUTIL(v1.0.0)"}}`)
			return s
		}, switches.ErrUnsupported},
		{"timeout", func(s Responses) Responses {
			s.VLANs = []byte(`{"success":true,"errorcode":0,"timeout":true,"data":[]}`)
			return s
		}, nil},
		{"unrecognized port table", func(s Responses) Responses {
			s.Ports = []byte(`{"success":true,"errorcode":-1,"timeout":false,"data":[{"port":"1/0/9","mediaType":1,"linkStatus":1,"state":1,"type":2}]}`)
			return s
		}, nil},
		{"missing tagged field", func(s Responses) Responses {
			s.VLANs = []byte(`{"success":true,"errorcode":0,"timeout":false,"data":[{"vlanid":1,"name":"System-VLAN","member1":"1/0/1-8","key":1}]}`)
			return s
		}, nil},
		{"VLAN membership overlap", func(s Responses) Responses {
			s.VLANs = []byte(`{"success":true,"errorcode":0,"timeout":false,"data":[{"vlanid":1,"name":"System-VLAN","member1":"1/0/1-8","member2":"1/0/7","key":1}]}`)
			return s
		}, nil},
		{"unqualified LAG table", func(s Responses) Responses {
			s.LAGs = []byte(`{"success":true,"errorcode":0,"timeout":false,"data":[{"groupNumber":1,"member":"1/0/7-8"}]}`)
			return s
		}, switches.ErrUnsupported},
		{"noncontiguous IPv4 mask", func(s Responses) Responses {
			s.IPv4Interfaces = []byte(`{"success":true,"errorcode":-1,"timeout":false,"data":[{"type":0,"vlan":1,"mode":2,"ip":"192.0.2.1","mask":"255.0.255.0","admin_status":1,"intf_status":1,"key":"0:1"}]}`)
			return s
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := DecodeSnapshot(tt.change(sg2008(t)))
			if err == nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("DecodeSnapshot error = %v; expected rejection (%v)", err, tt.want)
			}
		})
	}
}
