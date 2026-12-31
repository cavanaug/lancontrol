package trendnetrpc_test

import (
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestLAGDescriptionPreservesMemberLabels(t *testing.T) {
	f := newLAGDescriptionFixture(t, "left lag.desc-Old label", "right lag.desc-Other label")
	// Only the first member is forwarding. The other member still counts.
	f.lagMode, f.lagActive = "1", "40:00:00:00:00:00:00:00"
	conn := f.open(t, false)
	readLogical := func() string {
		t.Helper()
		if conn.InterfaceDescRead == nil {
			t.Fatal("description view does not include logical ports")
		}
		rows, err := conn.InterfaceDescRead.InterfaceDescriptions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Port == "po1" {
				if row.Description == nil {
					return ""
				}
				return *row.Description
			}
		}
		t.Fatal("po1 missing from description view")
		return ""
	}
	if initial := readLogical(); initial != "" {
		t.Fatalf("mixed member tags reported as %q", initial)
	}
	request := lagDescriptionMutation("NAS  backup trunk")
	if result, err := conn.Mutate(t.Context(), request, false); err != nil || !result.Changed {
		t.Fatalf("preview = %+v, %v", result, err)
	}
	f.assertWrites(t, 0)
	if _, err := conn.Mutate(t.Context(), request, true); err != nil {
		t.Fatal(err)
	}
	writes := f.assertWrites(t, 2)
	for i, label := range []string{"left", "right"} {
		want := map[string]string{
			"FuncName": "Port_Set", "phyInfIndex": strconv.Itoa(i + 2),
			"phyInfMediaType": "1", "phyInfportDescription": label + " lag.desc-NAS  backup trunk",
		}
		if !maps.Equal(writes[i], want) {
			t.Errorf("write %d = %v, want %v", i, writes[i], want)
		}
	}
	if got := readLogical(); got != "NAS  backup trunk" {
		t.Fatalf("logical readback = %q", got)
	}
	if result, err := conn.Mutate(t.Context(), request, true); err != nil || result.Changed {
		t.Fatalf("no-op = %+v, %v", result, err)
	}
	f.assertWrites(t, 2)
	if _, err := conn.Mutate(t.Context(), lagDescriptionMutation(""), true); err != nil {
		t.Fatal(err)
	}
	writes = f.assertWrites(t, 4)
	if writes[2]["phyInfportDescription"] != "left" || writes[3]["phyInfportDescription"] != "right" || readLogical() != "" {
		t.Fatalf("clear did not restore the labels: %v", writes[2:])
	}
}

func TestLAGDescriptionMissingSuffixAndStaleBaseline(t *testing.T) {
	f := newLAGDescriptionFixture(t, "left lag.desc-not inferred", "right")
	conn := f.open(t, false)
	before, err := conn.LogicalDescEdit.LogicalPortDescription(t.Context(), "po1")
	if err != nil || before.Description != "" || len(before.Members) != 2 {
		t.Fatalf("unexpected LAG baseline: %+v, %v", before, err)
	}
	request := lagDescriptionMutation("proposed")
	request.Interface.ExpectedLAGMembers = before.Members
	f.mu.Lock()
	f.portDescriptions[3] = "different right"
	f.mu.Unlock()
	if _, err := conn.Mutate(t.Context(), request, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("expected stale baseline conflict, got %v", err)
	}
	f.assertWrites(t, 0)
}

func TestLAGDescriptionInVerifiedOnlyMode(t *testing.T) {
	f := newLAGDescriptionFixture(t, "lag.desc-same", "lag.desc-same")
	conn := f.open(t, true)
	if conn.InterfaceDescRead == nil || conn.LogicalDescEdit != nil {
		t.Fatal("verified-only should expose reads without the fixture-tested editor")
	}
	if _, err := conn.Mutate(t.Context(), lagDescriptionMutation("new"), false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("verified-only preview = %v, want unsupported", err)
	}
	f.assertWrites(t, 0)
}

func TestLAGDescriptionFailsBeforeAnyWriteWhenOneLabelOverflows(t *testing.T) {
	f := newLAGDescriptionFixture(t, "left", strings.Repeat("x", 23))
	conn := f.open(t, false)
	if _, err := conn.Mutate(t.Context(), lagDescriptionMutation("text"), true); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("expected length rejection, got %v", err)
	}
	f.assertWrites(t, 0)
}

func TestLAGDescriptionReportsUncertainWhenSecondWriteFails(t *testing.T) {
	f := newLAGDescriptionFixture(t, "left", "right")
	update := f.applyLayer2
	f.applyLayer2 = func(fields map[string]string) bool {
		return fields["phyInfIndex"] != "3" && update(fields)
	}
	conn := f.open(t, false)
	if _, err := conn.Mutate(t.Context(), lagDescriptionMutation("text"), true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("expected apply_uncertain, got %v", err)
	}
	f.assertWrites(t, 2)
}

func Test3182LAGDescription(t *testing.T) {
	f := new3182LAGDescriptionFixture(t)
	conn := f.open(t, false)
	if !conn.Draft || conn.InterfaceDescRead == nil || conn.LogicalDescEdit == nil {
		t.Fatal("expected draft logical description read and edit services")
	}
	read := func() *string {
		t.Helper()
		rows, err := conn.InterfaceDescRead.InterfaceDescriptions(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Port == "po1" {
				return row.Description
			}
		}
		t.Fatal("missing po1 description row")
		return nil
	}
	if got := read(); got == nil || *got != "old" {
		t.Fatalf("expected unanimous old description, got %v", got)
	}
	request := lagDescriptionMutation("new")
	baseline, err := conn.LogicalDescEdit.LogicalPortDescription(t.Context(), "po1")
	if err != nil || baseline.Description != "old" || len(baseline.Members) != 2 {
		t.Fatalf("baseline = %+v, %v", baseline, err)
	}
	request.Interface.ExpectedLAGMembers = baseline.Members
	if result, err := conn.Mutate(t.Context(), request, false); err != nil || !result.Changed {
		t.Fatalf("preview = %+v, %v", result, err)
	}
	f.assertWrites(t, 0)
	if _, err := conn.Mutate(t.Context(), request, true); err != nil {
		t.Fatal(err)
	}
	writes := f.assertWrites(t, 2)
	for i, want := range []map[string]string{
		{"FuncName": "Port_Set", "phyInfIndex": "2", "phyInfMediaType": "1", "phyInfportDescription": "left lag.desc-new"},
		{"FuncName": "Port_Set", "phyInfIndex": "3", "phyInfMediaType": "1", "phyInfportDescription": "right lag.desc-new"},
	} {
		if !maps.Equal(writes[i], want) {
			t.Errorf("write %d = %v, want %v", i, writes[i], want)
		}
	}
	if got := read(); got == nil || *got != "new" {
		t.Fatalf("expected new logical description, got %v", got)
	}
	if _, err := conn.Mutate(t.Context(), lagDescriptionMutation(""), true); err != nil {
		t.Fatal(err)
	}
	writes = f.assertWrites(t, 4)
	if writes[2]["phyInfportDescription"] != "left" || writes[3]["phyInfportDescription"] != "right" || read() != nil {
		t.Fatalf("clear did not restore the labels: %v", writes[2:])
	}
}

func Test3182LAGDescriptionDiscoveryGuards(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*rstpFixture)
	}{
		{"native alias on another slot", func(f *rstpFixture) {
			f.readOverrides["laPortChannelEntry"].([]map[string]string)[7]["ifAlias"] = ""
		}},
		{"different physical interface chunk", func(f *rstpFixture) { f.physicalChunk = "other" }},
		{"unqualified startup backup", func(f *rstpFixture) {
			f.readOverrides["sysConfig"] = map[string]string{"configCurrStartUpConfigID": "2"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := new3182LAGDescriptionFixture(t)
			tc.change(f)
			conn := f.open(t, false)
			if conn.InterfaceDescRead != nil || conn.LogicalDescEdit != nil {
				t.Fatal("unqualified profile offered logical descriptions")
			}
			// The logical description guard does not take away normal LAG reads.
			if rows, err := conn.LAG.LinkAggregation(t.Context()); err != nil || len(rows) != 8 {
				t.Fatalf("LAG inventory = %v, %v", rows, err)
			}
			f.assertWrites(t, 0)
		})
	}
}

func Test3182LAGDescriptionRechecksNativeShape(t *testing.T) {
	f := new3182LAGDescriptionFixture(t)
	update := f.applyLayer2
	f.applyLayer2 = func(fields map[string]string) bool {
		f.readOverrides["laPortChannelEntry"].([]map[string]string)[0]["laPortChannelDescription"] = ""
		return update(fields)
	}
	conn := f.open(t, false)
	if conn.LogicalDescEdit == nil {
		t.Fatal("missing qualified editor")
	}
	if _, err := conn.Mutate(t.Context(), lagDescriptionMutation("new"), true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("new native field after write: %v, want uncertain", err)
	}
	f.assertWrites(t, 1)
	if _, err := conn.InterfaceDescRead.InterfaceDescriptions(t.Context()); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("new native field on read: %v, want unsupported", err)
	}
	if _, err := conn.Mutate(t.Context(), lagDescriptionMutation("different"), false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("new native field on preview: %v, want unsupported", err)
	}
	f.assertWrites(t, 1)
}

func new3182LAGDescriptionFixture(t *testing.T) *rstpFixture {
	t.Helper()
	f := newLAGDescriptionFixture(t, "left lag.desc-old", "right lag.desc-old")
	f.model, f.objectID = "TEG-3182WS", "1.3.6.1.4.1.28866.2.56"
	f.ports, f.copper, f.vlanBitmap = 18, 16, "ff:ff:c0:00:00:00:00:00"
	rows := make([]map[string]string, 0, 8)
	for index := 19; index <= 26; index++ {
		rows = append(rows, map[string]string{
			"laPortChannelIfIndex":         strconv.Itoa(index),
			"laPortChannelMode":            "4",
			"laPortChannelMemberList":      "00:00:00:00:00:00:00:00",
			"laPortChannelActivePortList":  "00:00:00:00:00:00:00:00",
			"laPortChannelStandbyPortList": "00:00:00:00:00:00:00:00",
		})
	}
	rows[0]["Count"] = "8"
	rows[0]["laPortChannelMode"] = "1"
	rows[0]["laPortChannelMemberList"] = "60:00:00:00:00:00:00:00"
	rows[0]["laPortChannelActivePortList"] = "40:00:00:00:00:00:00:00"
	rows[0]["laPortChannelStandbyPortList"] = "20:00:00:00:00:00:00:00"
	f.readOverrides["laPortChannelEntry"] = rows
	return f
}

func newLAGDescriptionFixture(t *testing.T, left, right string) *rstpFixture {
	t.Helper()
	// Other packages' loopback fixtures share the same IP-based write lock.
	t.Setenv("HOME", t.TempDir())
	f := newRSTPFixture(t)
	f.lagMode, f.lagMembers = "3", "60:00:00:00:00:00:00:00"
	f.portDescriptions = map[int]string{2: left, 3: right}
	f.applyLayer2 = func(fields map[string]string) bool {
		port, err := strconv.Atoi(fields["phyInfIndex"])
		description, ok := fields["phyInfportDescription"]
		if err != nil || !ok || fields["FuncName"] != "Port_Set" {
			return false
		}
		f.portDescriptions[port] = description
		return true
	}
	return f
}

func lagDescriptionMutation(value string) switches.Mutation {
	return switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "po1", Description: &value,
	}}
}
