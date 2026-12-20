package main

import (
	"bytes"
	"strings"
	"testing"
)

const snapshot = `{"api_version":1,"data":{
	"device":{"brand":"Fixture","model":"Example","firmware":"1.0"},
	"capabilities":{"vlans":true,"interfaces":true},
	"vlans":[{"vlan_id":10,"name":"MGMT","tagged_ports":["24","28"],"untagged_ports":["5"]}],
	"interfaces":[{"port":"24","pvid":1,"link_up":true},{"port":"28","pvid":1},{"port":"5","pvid":10}]
}}`

func TestLayer2RecoveryComparison(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before string
		after  string
		text   string
		status int
	}{
		{"ignores ordering and link status", snapshot,
			strings.NewReplacer(`"24","28"`, `"28","24"`, `"link_up":true`, `"link_up":false`).Replace(snapshot),
			"VLAN membership and PVIDs match", 0},
		{"detects missing tag", snapshot, strings.Replace(snapshot, `"24","28"`, `"24"`, 1),
			"VLAN 10 tagged membership differs", 1},
		{"detects PVID change", snapshot, strings.Replace(snapshot, `"pvid":10`, `"pvid":1`, 1),
			"Port 5 PVID differs", 1},
		{"omitted PVID remains unknown", snapshot, strings.Replace(snapshot, `,"pvid":10`, "", 1),
			"Port 5 PVID not reported", 2},
		{"missing membership is not empty membership", snapshot, strings.Replace(snapshot, `,"untagged_ports":["5"]`, "", 1),
			"VLAN 10 membership not reported", 2},
		{"rejects different firmware", snapshot, strings.Replace(snapshot, `"firmware":"1.0"`, `"firmware":"1.1"`, 1),
			"device profiles differ", 2},
		{"rejects ambiguous VLAN data", snapshot, strings.Replace(snapshot, `"24","28"`, `"24","24"`, 1),
			"duplicate or empty port in VLAN 10", 2},
		{"rejects API error envelope", snapshot, `{"api_version":1,"error":{"code":"unavailable","message":"fixture"}}`,
			"expected a successful snapshot envelope", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			status := compareSnapshots(strings.NewReader(tc.before), strings.NewReader(tc.after), &out)
			if status != tc.status || !strings.Contains(out.String(), tc.text) {
				t.Fatalf("status = %d, output = %q; want %d and %q", status, &out, tc.status, tc.text)
			}
		})
	}
}
