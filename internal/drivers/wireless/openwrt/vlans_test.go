package openwrt

import (
	"strings"
	"testing"
)

func TestWLANsReportProvenVLANAttachments(t *testing.T) {
	f := newReadFixture(t)
	f.outputs[vlanObservationCommand] = `VLAN Dev name | VLAN ID
Name-Type: VLAN_NAME_TYPE_RAW_PLUS_VID_NO_PAD
bridge.0  | 0  | bridge
bridge.20 | 20 | bridge
bridge.40 | 40 | bridge
--wifictl-netifd--
{"interface":[
  {"interface":"example_lan","device":"bridge.20","l3_device":"bridge.20","up":true},
  {"interface":"example_guest","device":"bridge.40","l3_device":"bridge.40","up":true},
  {"interface":"suffix_is_not_proof","device":"bridge.99","l3_device":"bridge.99","up":true}
]}`
	device := Device{session: f}
	wlans, err := device.WLANs(t.Context())
	if err != nil || len(wlans) != 3 {
		t.Fatalf("WLANs = %+v, %v", wlans, err)
	}
	if wlans[0].VLAN == nil || *wlans[0].VLAN != 20 || wlans[2].VLAN != nil || !wlans[2].Inconsistent ||
		wlans[2].Instances[2].VLAN == nil || *wlans[2].Instances[2].VLAN != 40 {
		t.Fatalf("VLAN attachments: %+v", wlans)
	}
	if device.observedVLANs(t.Context())["suffix_is_not_proof"] != 0 {
		t.Fatal("an interface name suffix is not proof of VLAN attachment")
	}
}

func TestWLANsRequireLiveAttachmentBeforeReportingVLAN(t *testing.T) {
	const fixture = `{
	  "config": {
	    "radio1":{"type":"wifi-device","band":"5g"},
	    "wlan":{"type":"wifi-iface","device":"radio1","mode":"ap","ssid":"Synthetic Shared","encryption":"psk2","network":["example_lan"]}
	  },
	  "status": {"radio1":{"up":true,"interfaces":[{"section":"wlan","ifname":"ap-b","ssid":"Synthetic Shared","network":["example_lan"]}]}}
	}`
	for _, tc := range []struct {
		name, before, after string
		inconsistent        bool
	}{
		{"radio down", `"up":true`, `"up":false`, false},
		{"no running interface", `"ifname":"ap-b"`, `"ifname":""`, false},
		{"unknown running attachment", `,"network":["example_lan"]}]`, `}]`, false},
		{"different running attachment", `"network":["example_lan"]}]`, `"network":["example_guest"]}]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadFixture(t)
			f.outputs[snapshotCommand] = strings.Replace(fixture, tc.before, tc.after, 1)
			f.outputs[vlanObservationCommand] = `br-test.50 | 50 | br-test
--wifictl-netifd--
{"interface":[{"interface":"example_lan","device":"br-test.50","l3_device":"br-test.50","up":true}]}`
			d := Device{session: f}
			wlans, err := d.WLANs(t.Context())
			if err != nil || len(wlans) != 1 || len(wlans[0].Instances) != 1 {
				t.Fatalf("WLANs = %+v, %v", wlans, err)
			}
			wlan := wlans[0]
			if wlan.VLAN != nil || wlan.Instances[0].VLAN != nil || wlan.Inconsistent != tc.inconsistent {
				t.Fatalf("WLAN with unproven runtime VLAN = %+v", wlan)
			}
		})
	}
}
