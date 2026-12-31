package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestTrafficFastLeaveUsesIndependentScopedForms(t *testing.T) {
	d, f := newTrafficFixture(t)
	ctx := t.Context()
	f.set(fixtureIGMP, fastLeaveReply("igmpConfs", false, false))
	f.set(fixtureMLD, fastLeaveReply("mldConfs", true, false))
	igmp, err := d.IGMPFastLeave(ctx)
	if err != nil || len(igmp) != 10 || igmp[3] != (switches.MulticastFastLeave{Port: "4"}) {
		t.Fatalf("IGMP fast leave: %+v, %v", igmp, err)
	}
	mld, err := d.MLDFastLeave(ctx)
	if err != nil || len(mld) != 10 || mld[3] != (switches.MulticastFastLeave{Port: "4", Enabled: true}) {
		t.Fatalf("MLD fast leave: %+v, %v", mld, err)
	}
	on, off := true, false
	i := switches.MulticastFastLeaveIntent{Port: "4", Enabled: &on, Expected: &igmp[3]}
	f.expect(fixtureIGMP, `{"port":[{"portID":4,"fastLeave":true}]}`, fixtureIGMP, fastLeaveReply("igmpConfs", true, false))
	if r, err := d.UpdateIGMPFastLeave(ctx, i, false); err != nil || !r.Changed || f.count() != 0 {
		t.Fatalf("IGMP preview: %+v, %v; writes=%d", r, err, f.count())
	}
	if r, err := d.UpdateIGMPFastLeave(ctx, i, true); err != nil || !r.Changed || f.count() != 1 || r.Before != igmp[3] {
		t.Fatalf("IGMP apply: %+v, %v; writes=%d", r, err, f.count())
	}
	if _, err := d.UpdateIGMPFastLeave(ctx, i, true); !errors.Is(err, switches.ErrConflict) || f.count() != 1 {
		t.Fatalf("stale IGMP intent: %v; writes=%d", err, f.count())
	}
	i.Expected = nil
	if r, err := d.UpdateIGMPFastLeave(ctx, i, true); err != nil || r.Changed || f.count() != 1 {
		t.Fatalf("IGMP no-op: %+v, %v; writes=%d", r, err, f.count())
	}
	i.Enabled, i.Expected = &off, &mld[3]
	f.expect(fixtureMLD, `{"port":[{"portID":4,"fastLeave":false}]}`, fixtureMLD, fastLeaveReply("mldConfs", false, false))
	if r, err := d.UpdateMLDFastLeave(ctx, i, true); err != nil || !r.Changed || f.count() != 2 || r.Before != mld[3] {
		t.Fatalf("MLD apply: %+v, %v; writes=%d", r, err, f.count())
	}
}

func TestTrafficFastLeaveChecksProtectedMulticastVLANAndReadback(t *testing.T) {
	d, f := newTrafficFixture(t)
	ctx := t.Context()
	enabled := true
	f.set(fixtureIGMP, fastLeaveReply("igmpConfs", false, true))
	i := switches.MulticastFastLeaveIntent{Port: "5", Enabled: &enabled}
	for _, apply := range []bool{false, true} {
		if _, err := d.UpdateIGMPFastLeave(ctx, i, apply); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
			t.Fatalf("affected management VLAN, apply=%t: %v; writes=%d", apply, err, f.count())
		}
	}
	// The series guide describes per-VLAN overrides of global IGMP state.
	// A port on a configured protected VLAN remains guarded in either state.
	f.set(fixtureIGMP, strings.Replace(fastLeaveReply("igmpConfs", false, true), `"enable":true`, `"enable":false`, 1))
	if _, err := d.UpdateIGMPFastLeave(ctx, i, false); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("protected snooping VLAN with global IGMP disabled: %v", err)
	}
	i.Port = "8"
	if _, err := d.UpdateIGMPFastLeave(ctx, i, true); !errors.Is(err, switches.ErrConflict) || f.count() != 0 {
		t.Fatalf("management uplink: %v; writes=%d", err, f.count())
	}
	i.Port = "4"
	f.set(fixtureIGMP, fastLeaveReply("igmpConfs", false, true))
	// Target applies but an unrelated native VLAN field diverges.
	f.expect(fixtureIGMP, `{"port":[{"portID":4,"fastLeave":true}]}`, fixtureIGMP, fastLeaveReply("igmpConfs", true, false))
	if _, err := d.UpdateIGMPFastLeave(ctx, i, true); !errors.Is(err, switches.ErrApplyUncertain) || f.count() != 1 {
		t.Fatalf("unexpected VLAN readback: %v; writes=%d", err, f.count())
	}
}

func TestTrafficFastLeaveReadRejectsIncompletePortTable(t *testing.T) {
	d, f := newTrafficFixture(t)
	f.set(fixtureMLD, `{"mldConfs":{"port":[{"portID":4,"fastLeave":false}]}}`)
	if _, err := d.MLDFastLeave(t.Context()); err == nil {
		t.Fatal("accepted an incomplete port table")
	}
	var reply map[string]map[string]any
	if err := json.Unmarshal([]byte(fastLeaveReply("mldConfs", false, false)), &reply); err != nil {
		t.Fatal(err)
	}
	ports := reply["mldConfs"]["port"]
	onlyPorts, err := json.Marshal(map[string]any{"mldConfs": map[string]any{"port": ports}})
	if err != nil {
		t.Fatal(err)
	}
	f.set(fixtureMLD, string(onlyPorts))
	if rows, err := d.MLDFastLeave(t.Context()); err != nil || len(rows) != 10 {
		t.Fatalf("fast leave depended on group or querier readback: %+v, %v", rows, err)
	}
}

func fastLeaveReply(key string, portFour, defaultVLAN bool) string {
	ports := make([]map[string]any, 0, 10)
	for id := 10; id > 0; id-- {
		ports = append(ports, map[string]any{"portID": id, "fastLeave": id == 4 && portFour})
	}
	packed, _ := json.Marshal(ports)
	return fmt.Sprintf(`{%q:{"enable":true,"mode":"MAC","reportSuppression":0,"vlan":[{"vlanID":1,"enable":%t,"versionID":2},{"vlanID":50,"enable":true,"versionID":2}],"port":%s}}`,
		key, defaultVLAN, packed)
}
