package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	fixtureIGMP = "/api/igmp"
	fixtureMLD  = "/api/mld"
	fixtureDHCP = "/api/system/settings/dhcpsnp"
)

func TestTrafficControlMulticastScopes(t *testing.T) {
	d, f := newTrafficFixture(t)
	ctx := t.Context()
	igmp, err := d.IGMPConfig(ctx)
	if err != nil || !igmp.Global.Enabled || igmp.Global.ReportSuppression == nil || *igmp.Global.ReportSuppression != 0 || igmp.VLANs[1].ID != 50 {
		t.Fatalf("IGMP config: %+v, %v", igmp, err)
	}
	mld, err := d.MLDConfig(ctx)
	if err != nil || mld.Global.Enabled || mld.Global.ReportSuppression == nil || *mld.Global.ReportSuppression != 5 {
		t.Fatalf("MLD config: %+v, %v", mld, err)
	}
	on, version := true, 2
	vlan := switches.MulticastSnoopingVLANIntent{ID: 50, Enabled: &on, Version: &version, Expected: &igmp.VLANs[1]}
	intent := switches.MulticastSnoopingIntent{VLAN: &vlan}
	f.expect(fixtureIGMP, `{"vlan":[{"vlanID":50,"enable":true,"versionID":2}]}`,
		fixtureIGMP, `{"igmpConfs":{"enable":true,"mode":"MAC","reportSuppression":0,"vlan":[{"vlanID":50,"enable":true,"versionID":2},{"vlanID":1,"enable":false,"versionID":3}]}}`)
	for writes, apply := range []bool{false, true} {
		r, err := d.UpdateIGMP(ctx, intent, apply)
		if err != nil || !r.Changed || r.Before != igmp.VLANs[1] ||
			r.After != (switches.MulticastSnoopingVLAN{ID: 50, Enabled: true, Version: 2}) || f.count() != writes {
			t.Fatalf("IGMP apply=%v: %+v, %v; writes=%d", apply, r, err, f.count())
		}
	}
	if _, err := d.UpdateIGMP(ctx, intent, true); !errors.Is(err, switches.ErrConflict) || f.count() != 1 {
		t.Fatalf("stale IGMP: %v, writes=%d", err, f.count())
	}
	vlan.Expected = nil
	if r, err := d.UpdateIGMP(ctx, intent, true); err != nil || r.Changed || f.count() != 1 {
		t.Fatalf("no-op IGMP: %+v, %v; writes=%d", r, err, f.count())
	}
	version = 3
	if _, err := d.UpdateMLD(ctx, intent, false); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("MLD accepted IGMP v3: %v", err)
	}
	zero := 0
	f.expect(fixtureMLD, `{"enable":false,"mode":"MAC","reportSuppression":0}`,
		fixtureMLD, `{"mldConfs":{"enable":false,"mode":"MAC","reportSuppression":0,"vlan":[{"vlanID":1,"enable":false,"versionID":1},{"vlanID":50,"enable":false,"versionID":2}]}}`)
	if r, err := d.UpdateMLD(ctx, switches.MulticastSnoopingIntent{Global: &switches.MulticastSnoopingGlobalIntent{
		ReportSuppression: &zero,
	}}, true); err != nil || !r.Changed || f.count() != 2 {
		t.Fatalf("MLD zero interval: %+v, %v; writes=%d", r, err, f.count())
	}
}

func TestTrafficControlStockReadsWithoutConfiguredVLANVersion(t *testing.T) {
	d, f := newTrafficFixture(t)
	for _, tc := range []struct {
		name, path, key string
		read            func(context.Context) (switches.MulticastSnoopingConfig, error)
		update          func(context.Context, switches.MulticastSnoopingIntent, bool) (switches.Result, error)
		fastLeave       func(context.Context, switches.MulticastFastLeaveIntent, bool) (switches.Result, error)
	}{
		{"IGMP", fixtureIGMP, "igmpConfs", d.IGMPConfig, d.UpdateIGMP, d.UpdateIGMPFastLeave},
		{"MLD", fixtureMLD, "mldConfs", d.MLDConfig, d.UpdateMLD, d.UpdateMLDFastLeave},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := fastLeaveReply(tc.key, false, false)
			reply = strings.Replace(reply, `"enable":true,"mode"`, `"enable":false,"mode"`, 1)
			reply = strings.Replace(reply, `"versionID":2`, `"querierVer":1`, 1)
			f.set(tc.path, reply)
			cfg, err := tc.read(t.Context())
			if err != nil || !cfg.VLANsUnavailable || cfg.VLANs == nil || len(cfg.VLANs) != 0 ||
				cfg.Global.Enabled || cfg.Global.Mode != "mac" || cfg.Global.ReportSuppression == nil || *cfg.Global.ReportSuppression != 0 {
				t.Fatalf("stock %s configuration: %+v, %v", tc.name, cfg, err)
			}
			global := switches.MulticastSnoopingIntent{Global: &switches.MulticastSnoopingGlobalIntent{ReportSuppression: new(5)}}
			vlan := switches.MulticastSnoopingIntent{VLAN: &switches.MulticastSnoopingVLANIntent{ID: 50, Enabled: new(false)}}
			port := switches.MulticastFastLeaveIntent{Port: "4", Enabled: new(true)}
			for _, apply := range []bool{false, true} {
				_, globalErr := tc.update(t.Context(), global, apply)
				_, vlanErr := tc.update(t.Context(), vlan, apply)
				_, portErr := tc.fastLeave(t.Context(), port, apply)
				for _, err := range []error{globalErr, vlanErr, portErr} {
					if err == nil || !strings.Contains(err.Error(), "VLAN version is missing from the write baseline") || f.count() != 0 {
						t.Fatalf("apply=%v: expected incomplete baseline before any write; error=%v, writes=%d", apply, err, f.count())
					}
				}
			}
		})
	}
}

func TestTrafficControlIgnoresOnlyOperationalQuerierVersion(t *testing.T) {
	reply := func(targetVersion, otherVersion, queryInterval, querierVersion int) string {
		return fmt.Sprintf(`{"igmpConfs":{"enable":true,"mode":"MAC","reportSuppression":0,"vlan":[{"vlanID":50,"enable":false,"versionID":%d,"queryInterval":%d,"querierVer":%d},{"vlanID":1,"enable":false,"versionID":%d}]}}`,
			targetVersion, queryInterval, querierVersion, otherVersion)
	}
	for _, tc := range []struct {
		name, recheck, readback string
		wantErr                 error
		wantWrites              int
	}{
		{"elected version changes at recheck and readback", reply(3, 3, 125, 2), reply(2, 3, 125, 3), nil, 1},
		{"unrelated configured version changes before patch", reply(3, 2, 125, 2), "", switches.ErrConflict, 0},
		{"unrelated configured version changes after patch", reply(3, 3, 125, 2), reply(2, 2, 125, 3), switches.ErrApplyUncertain, 1},
		{"configured query interval changes after patch", reply(3, 3, 125, 2), reply(2, 3, 150, 3), switches.ErrApplyUncertain, 1},
		{"configured version omitted after patch", reply(3, 3, 125, 2), strings.Replace(reply(2, 3, 125, 3), `,"versionID":3`, "", 1), switches.ErrApplyUncertain, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, f := newTrafficFixture(t)
			f.set(fixtureIGMP, reply(3, 3, 125, 1))
			f.mu.Lock()
			f.nextReplies = map[string]string{fixtureIGMP: tc.recheck}
			f.mu.Unlock()
			f.expect(fixtureIGMP, `{"vlan":[{"vlanID":50,"enable":false,"versionID":2}]}`, fixtureIGMP, tc.readback)
			result, err := d.UpdateIGMP(t.Context(), switches.MulticastSnoopingIntent{
				VLAN: &switches.MulticastSnoopingVLANIntent{ID: 50, Version: new(2)},
			}, true)
			want := switches.MulticastSnoopingVLAN{ID: 50, Enabled: false, Version: 2}
			if !errors.Is(err, tc.wantErr) || f.count() != tc.wantWrites ||
				(tc.wantErr == nil && (!result.Changed || result.After != want)) {
				t.Fatalf("result=%+v, error=%v; expected %v, writes=%d; expected %d", result, err, tc.wantErr, f.count(), tc.wantWrites)
			}
		})
	}
}

func TestTrafficControlDHCPScopesAndBindings(t *testing.T) {
	d, f := newTrafficFixture(t)
	ctx := t.Context()
	before, err := d.DHCPSnoopingConfig(ctx)
	if err != nil || len(before.Ports) != 18 || before.Ports[10].Port != "t1" || !before.Ports[3].Trusted {
		t.Fatalf("DHCP config: %+v, %v", before, err)
	}
	bindings, err := d.DHCPSnoopingBindings(ctx)
	want := []switches.DHCPSnoopingBinding{{VLAN: 50, Port: "4", MAC: "02:00:00:00:00:04", IP: "192.0.2.4"}}
	if err != nil || !reflect.DeepEqual(bindings, want) {
		t.Fatalf("DHCP bindings: %+v, %v", bindings, err)
	}
	on, off := true, false
	vlan := switches.DHCPSnoopingVLANIntent{ID: 1, Enabled: &on}
	if _, err := d.UpdateDHCPSnooping(ctx, switches.DHCPSnoopingIntent{VLAN: &vlan}, false); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("DHCP protected VLAN: %v", err)
	}
	vlan.ID = 50
	f.expect(fixtureDHCP, `{"enable":false,"macVerify":false,"vlan":[{"vlanID":50,"enable":true}]}`,
		fixtureDHCP, `{"dhcpsnpConfs":{"enable":false,"macVerify":false,"vlan":[{"vlanID":1,"enable":false},{"vlanID":50,"enable":true}]}}`)
	if r, err := d.UpdateDHCPSnooping(ctx, switches.DHCPSnoopingIntent{VLAN: &vlan}, true); err != nil || !r.Changed {
		t.Fatalf("DHCP vlan: %+v, %v", r, err)
	}
	f.expect(fixtureDHCP, `{"enable":true,"macVerify":false}`,
		fixtureDHCP, `{"dhcpsnpConfs":{"enable":true,"macVerify":false,"vlan":[{"vlanID":1,"enable":false},{"vlanID":50,"enable":true}]}}`)
	global := switches.DHCPSnoopingGlobalIntent{Enabled: &on}
	if r, err := d.UpdateDHCPSnooping(ctx, switches.DHCPSnoopingIntent{Global: &global}, true); err != nil || !r.Changed {
		t.Fatalf("DHCP global: %+v, %v", r, err)
	}
	port := switches.DHCPSnoopingPortIntent{Port: "4", Trusted: &off}
	if _, err := d.UpdateDHCPSnooping(ctx, switches.DHCPSnoopingIntent{Port: &port}, true); !errors.Is(err, switches.ErrConflict) || f.count() != 2 {
		t.Fatalf("DHCP last trusted path: %v, writes=%d", err, f.count())
	}
	port.Port, port.Trusted = "5", &on
	f.expect(fixtureDHCP+"/trustports", `[{"portID":"5","State":"trusted"}]`, fixtureDHCP+"/trustports", trafficTrustReply("4", "5"))
	if r, err := d.UpdateDHCPSnooping(ctx, switches.DHCPSnoopingIntent{Port: &port}, true); err != nil || !r.Changed || f.count() != 3 {
		t.Fatalf("DHCP port trust: %+v, %v; writes=%d", r, err, f.count())
	}
}

func TestTrafficControlFailsClosed(t *testing.T) {
	d, f := newTrafficFixture(t)
	ctx := t.Context()
	on := true
	intent := switches.MulticastSnoopingIntent{VLAN: &switches.MulticastSnoopingVLANIntent{ID: 50, Enabled: &on}}
	f.expect(fixtureIGMP, `{"vlan":[{"vlanID":50,"enable":true,"versionID":3}]}`, "", "")
	if _, err := d.UpdateIGMP(ctx, intent, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 1 {
		t.Fatalf("accepted unchanged readback: %v, writes=%d", err, f.count())
	}
	d.layer2DraftWrites = false
	if _, err := d.UpdateIGMP(ctx, intent, false); !errors.Is(err, switches.ErrUnsupported) || f.count() != 1 {
		t.Fatalf("draft guard was bypassed: %v, writes=%d", err, f.count())
	}
	f.set(fixtureIGMP, `{"igmpConfs":{"enable":true,"mode":"MAC","reportSuppression":0,"vlan":[{"vlanID":1,"enable":false,"versionID":0}]}}`)
	if _, err := d.IGMPConfig(ctx); err == nil {
		t.Fatal("accepted invalid configured VLAN version")
	}
	f.set(fixtureDHCP+"/bindingList", `{"dhcpsnpBindingList":[{"vlanID":50,"portNo":4,"macAddr":"02:00:00:00:00:04","ipAddr":"2001:db8::4"}]}`)
	if _, err := d.DHCPSnoopingBindings(ctx); err == nil {
		t.Fatal("accepted IPv6 as a DHCPv4 binding")
	}
}

func TestTrafficControlGroupsUseIndependentOperationalTables(t *testing.T) {
	d, f := newTrafficFixture(t)
	ctx := t.Context()
	// These replies deliberately omit configuration fields. A group read is
	// independent of the policy parser, even though it uses the same endpoint.
	f.set(fixtureIGMP, `{"igmpConfs":{"mode":"MAC","vlan":[{"vlanID":1,"groupList":[{"groupIpAddr":"01:00:5E:00:00:04","groupMember":"1,t2"}]}]}}`)
	f.set(fixtureMLD, `{"mldConfs":{"mode":"IP","vlan":[{"vlanID":50,"groupList":[{"groupIPAddr":"FF02:0::1","groupMember":"4"}]}]}}`)
	for _, tt := range []struct {
		name string
		read func(context.Context) ([]switches.MulticastGroup, error)
		want []switches.MulticastGroup
	}{
		{"IGMP", d.IGMPGroups, []switches.MulticastGroup{{VLAN: 1, Address: "01:00:5e:00:00:04", Port: "1"}, {VLAN: 1, Address: "01:00:5e:00:00:04", Port: "t2"}}},
		{"MLD", d.MLDGroups, []switches.MulticastGroup{{VLAN: 50, Address: "ff02::1", Port: "4"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.read(ctx)
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("groups: %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
	f.set(fixtureMLD, `{"mldConfs":{"mode":"IP","vlan":[{"vlanID":50,"groupList":[{"groupIPAddr":"ff02::1","groupIpAddr":"ff02::2","groupMember":"4"}]}]}}`)
	if _, err := d.MLDGroups(ctx); err == nil {
		t.Fatal("accepted conflicting MLD address aliases")
	}
	f.set(fixtureMLD, `{"mldConfs":{"mode":"IP","vlan":[{"vlanID":50,"groupList":[]}]}}`)
	if got, err := d.MLDGroups(ctx); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty MLD table: %+v, %v", got, err)
	}
}

func TestTrafficControlIntentValidation(t *testing.T) {
	off, zero := false, 0
	tests := []struct {
		name  string
		valid bool
		check func() error
	}{
		{"multicast empty", false, (switches.MulticastSnoopingIntent{}).Validate},
		{"multicast both scopes", false, (switches.MulticastSnoopingIntent{
			Global: &switches.MulticastSnoopingGlobalIntent{Enabled: &off},
			VLAN:   &switches.MulticastSnoopingVLANIntent{ID: 50, Enabled: &off},
		}).Validate},
		{"multicast missing field", false, (switches.MulticastSnoopingIntent{VLAN: &switches.MulticastSnoopingVLANIntent{ID: 50}}).Validate},
		{"multicast missing ID", false, (switches.MulticastSnoopingIntent{VLAN: &switches.MulticastSnoopingVLANIntent{Enabled: &off}}).Validate},
		{"multicast explicit zero", true, (switches.MulticastSnoopingIntent{Global: &switches.MulticastSnoopingGlobalIntent{ReportSuppression: &zero}}).Validate},
		{"DHCP empty", false, (switches.DHCPSnoopingIntent{}).Validate},
		{"DHCP two scopes", false, (switches.DHCPSnoopingIntent{
			VLAN: &switches.DHCPSnoopingVLANIntent{ID: 50, Enabled: &off},
			Port: &switches.DHCPSnoopingPortIntent{Port: "4", Trusted: &off},
		}).Validate},
		{"DHCP no global fields", false, (switches.DHCPSnoopingIntent{Global: &switches.DHCPSnoopingGlobalIntent{}}).Validate},
		{"DHCP missing port", false, (switches.DHCPSnoopingIntent{Port: &switches.DHCPSnoopingPortIntent{Port: " ", Trusted: &off}}).Validate},
		{"DHCP explicit false", true, (switches.DHCPSnoopingIntent{Port: &switches.DHCPSnoopingPortIntent{Port: "4", Trusted: &off}}).Validate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.check()
			if tt.valid && err != nil || !tt.valid && !errors.Is(err, switches.ErrInvalidRequest) {
				t.Fatalf("valid=%t, got %v", tt.valid, err)
			}
		})
	}
}

type trafficFixture struct {
	mu           sync.Mutex
	replies      map[string]string
	nextReplies  map[string]string
	writePath    string
	writeBody    string
	readbackPath string
	readback     string
	writes       int
}

func newTrafficFixture(t *testing.T) (*device, *trafficFixture) {
	t.Helper()
	f := &trafficFixture{replies: map[string]string{
		fixtureIGMP:                                        `{"igmpConfs":{"enable":true,"mode":"MAC","reportSuppression":0,"vlan":[{"vlanID":50,"enable":false,"versionID":3},{"vlanID":1,"enable":false,"versionID":3}]}}`,
		fixtureMLD:                                         `{"mldConfs":{"enable":false,"mode":"MAC","reportSuppression":5,"vlan":[{"vlanID":1,"enable":false,"versionID":1},{"vlanID":50,"enable":false,"versionID":2}]}}`,
		fixtureDHCP:                                        `{"dhcpsnpConfs":{"enable":false,"macVerify":false,"vlan":[{"vlanID":50,"enable":false},{"vlanID":1,"enable":false}]}}`,
		fixtureDHCP + "/trustports":                        trafficTrustReply("4"),
		fixtureDHCP + "/bindingList":                       `{"dhcpsnpBindingList":[{"vlanID":50,"portNo":4,"macAddr":"02-00-00-00-00-04","ipAddr":"192.0.2.4"}]}`,
		"/api/system/status":                               strings.Replace(deviceInfo, `"modelName":`, fmt.Sprintf(`"macAddr":%q,"modelName":`, fixtureDeviceMAC(0x02)), 1),
		"/api/ports/portprofile":                           portProfileReply(t),
		"/api/customize_vlan":                              `{"vlanConfs":[{"vlanID":1,"vlanName":"Default","tagged_ports":"","untagged_ports":"1-3,5-10","forbidden_ports":"","advertise_state":true},{"vlanID":50,"vlanName":"Fixture","tagged_ports":"","untagged_ports":"4","forbidden_ports":"","advertise_state":true}]}`,
		"/api/vlans/advanced":                              `{"vlanAdvancedConfs":[{"vlanID":1,"vlanStatus":"Static"},{"vlanID":50,"vlanStatus":"Static"}]}`,
		"/api/system/settings/mgmtinterface":               `{"mgmtInterface":{"vlanID":1,"uplinkPort":"8"}}`,
		"/api/system/settings/network":                     `{"networkConfs":[]}`,
		"/api/system/settings/network/ipv6":                `{"networkIntfIPv6":[]}`,
		"/api/system/settings/mgmtinterface/ipv6/advanced": `{"mgmtIntfIPv6":{"mgmtIPv6Addr":[]}}`,
		"/api/voicevlan":                                   `{"voiceVlanConfs":{"voiceVlanState":"Disabled","voiceVlanID":0}}`,
		"/api/lag":                                         `{"lagConfs":{"portTrunkings":[` + trafficEmptyLAGs() + `]}}`,
		"/api/ports": portReply(t, func(rows []map[string]any) []map[string]any {
			for _, row := range rows {
				row["pvid"], row["linkSpeed"], row["tagged_vlans"], row["untagged_vlans"] = 1, "Disabled", "", "1"
				if row["portID"] == "4" {
					row["pvid"], row["untagged_vlans"] = 50, "50"
				}
			}
			return rows
		}),
	}}
	p := withFixtureWriteDigest(profiles[0])
	overrides := map[string]string{"/": strings.Replace(loginPage, "</html>", `<script src="`+p.writeBundle.path+`"></script></html>`, 1)}
	target, _ := newFixture(t, overrides, func(w http.ResponseWriter, req *http.Request) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		raw, ok := f.replies[req.URL.Path]
		if !ok {
			return false
		}
		if req.Header.Get("Authorization") != "Bearer fixture-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		if req.Method == http.MethodPatch {
			f.writes++
			var actual, expected any
			if err := json.NewDecoder(req.Body).Decode(&actual); err != nil ||
				json.Unmarshal([]byte(f.writeBody), &expected) != nil ||
				req.URL.Path != f.writePath || !reflect.DeepEqual(actual, expected) {
				t.Errorf("unexpected native PATCH %s: %+v; want %s %s", req.URL.Path, actual, f.writePath, f.writeBody)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			if f.readbackPath != "" {
				f.replies[f.readbackPath] = f.readback
			}
			_, _ = io.WriteString(w, `{"restful_res":{"errCode":0}}`)
			return true
		}
		if req.Method != http.MethodGet {
			t.Errorf("unexpected read %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		if next, ok := f.nextReplies[req.URL.Path]; ok {
			f.replies[req.URL.Path] = next
			delete(f.nextReplies, req.URL.Path)
		}
		if strings.HasPrefix(raw, `{"restful_res":`) {
			_, _ = io.WriteString(w, raw)
			return true
		}
		_, _ = io.WriteString(w, `{"restful_res":{"errCode":0,`+raw[1:]+`}`)
		return true
	})
	conn, err := connect(t.Context(), target, true, credentials(t), []profile{p})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn.Session.(*device), f
}

func (f *trafficFixture) expect(path, body, readbackPath, readback string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writePath, f.writeBody, f.readbackPath, f.readback = path, body, readbackPath, readback
}

func (f *trafficFixture) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *trafficFixture) set(path, reply string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies[path] = reply
}

func trafficTrustReply(trusted ...string) string {
	var rows []string
	for i := 18; i > 0; i-- {
		port := strconv.Itoa(i)
		if i > 10 {
			port = "t" + strconv.Itoa(i-10)
		}
		state := "untrusted"
		for _, id := range trusted {
			if port == id {
				state = "trusted"
			}
		}
		rows = append(rows, fmt.Sprintf(`{"portID":%q,"State":%q}`, port, state))
	}
	return `{"portStatus":[` + strings.Join(rows, ",") + `]}`
}

func trafficEmptyLAGs() string {
	var rows []string
	for i := 1; i <= 8; i++ {
		rows = append(rows, fmt.Sprintf(`{"lagID":%d,"memberPorts":"","activePorts":""}`, i))
	}
	return strings.Join(rows, ",")
}
