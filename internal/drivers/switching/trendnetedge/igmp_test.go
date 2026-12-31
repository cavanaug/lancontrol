package trendnetedge

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockLogicalPorts(t *testing.T) {
	for _, test := range []struct {
		name                       string
		ports, slots, enabled      int
		trunks, groups, fdbRows    string
		wantLAG, wantIGMP, wantFDB []string
	}{
		{
			name: "five-port", ports: 5, slots: 1, enabled: 1, trunks: "['00011']",
			groups:  "[[10,'239.1.2.3',25],[10,'239.1.2.3',16]]",
			fdbRows: "[[1,'02-00-00-00-00-01',10,1],[6,'02-00-00-00-00-02',10,1]]",
			wantLAG: []string{"po1"}, wantIGMP: []string{"1", "po1"}, wantFDB: []string{"1", "po1"},
		},
		{
			name: "eight-port", ports: 8, slots: 2, enabled: 1, trunks: "['11000000','00000011']",
			groups:  "[[10,'239.1.2.3',199],[10,'239.1.2.3',128]]",
			fdbRows: "[[3,'02-00-00-00-00-01',10,1],[9,'02-00-00-00-00-02',10,1],[10,'02-00-00-00-00-03',10,1]]",
			wantLAG: []string{"po1", "po2"}, wantIGMP: []string{"3", "po1", "po2"}, wantFDB: []string{"3", "po1", "po2"},
		},
		{
			name: "disabled trunks", ports: 5, slots: 1, enabled: 0, trunks: "['00011']",
			groups:   "[[10,'239.1.2.3',25],[10,'239.1.2.3',16]]",
			fdbRows:  "[[1,'02-00-00-00-00-01',10,1],[5,'02-00-00-00-00-02',10,1]]",
			wantIGMP: []string{"1", "4", "5"}, wantFDB: []string{"1", "5"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, target := newFixture(t, test.ports)
			f.mu.Lock()
			f.trunkCount, f.trunkEnabled, f.trunkList, f.trunkFallback = test.slots, test.enabled, test.trunks, true
			f.diagnostics = map[string]string{"/DS/IgsGroup.js": "var ds_igsGroup=" + test.groups + ";"}
			f.fdbPages = []string{fmt.Sprintf("var ds_DFT=%s; var ds_CurrPage=1; var ds_TotalPage=1; var ds_FindPort=0;", test.fdbRows)}
			f.mu.Unlock()
			c := openFixture(t, target)
			lags, lagErr := c.LAG.LinkAggregation(t.Context())
			groups, igmpErr := c.IGMPGroupsRead.IGMPGroups(t.Context())
			macs, macErr := c.MAC.MACTable(t.Context())
			var lagIDs, igmpPorts, macPorts []string
			for _, lag := range lags {
				lagIDs = append(lagIDs, lag.ID)
			}
			for _, group := range groups {
				igmpPorts = append(igmpPorts, group.Port)
			}
			for _, mac := range macs {
				macPorts = append(macPorts, mac.Port)
			}
			if lagErr != nil || !slices.Equal(lagIDs, test.wantLAG) {
				t.Errorf("LAG IDs = %v, %v; want %v", lagIDs, lagErr, test.wantLAG)
			}
			if test.enabled == 0 {
				configured, err := c.ConfiguredLAG.ConfiguredLAGs(t.Context())
				if err != nil || len(configured) != 1 || configured[0].ID != "po1" ||
					configured[0].Mode != "disabled" || !slices.Equal(configured[0].Members, []string{"4", "5"}) {
					t.Errorf("disabled trunk configuration lost its member ports: %+v, %v", configured, err)
				}
			}
			if igmpErr != nil || !slices.Equal(igmpPorts, test.wantIGMP) {
				t.Errorf("IGMP ports = %v, %v; want %v", igmpPorts, igmpErr, test.wantIGMP)
			}
			if macErr != nil || !slices.Equal(macPorts, test.wantFDB) {
				t.Errorf("FDB ports = %v, %v; want %v", macPorts, macErr, test.wantFDB)
			}
		})
	}
}

func newIGMPFixture(t *testing.T, ports int) (*fixture, *switches.Connection) {
	t.Helper()
	f, target := newFixture(t, ports)
	f.mu.Lock()
	f.diagnostics = map[string]string{
		"/DS/IGMP.js":     "var ds_IGMPSEn=0;",
		"/DS/IgsGroup.js": "var ds_staticGrp=[];\nvar ds_igsGroup=[];",
	}
	f.mu.Unlock()
	return f, openFixture(t, target)
}

func TestGlobalIGMPWrite(t *testing.T) {
	f, c := newIGMPFixture(t, 8)
	enabled := true
	intent := switches.Mutation{Resource: "igmp_config", Action: "update", IGMPConfig: &switches.MulticastSnoopingIntent{
		Global: &switches.MulticastSnoopingGlobalIntent{Enabled: &enabled},
	}}
	for _, step := range []struct {
		apply, changed bool
		enabled        bool
		writes         int
	}{
		{false, true, true, 0},
		{true, true, true, 1},
		{true, false, true, 1},
		{true, true, false, 2},
	} {
		enabled = step.enabled
		result, err := c.Mutate(t.Context(), intent, step.apply)
		if err != nil || result.Changed != step.changed {
			t.Fatalf("mutation (apply=%t, enable=%t) = %+v, %v", step.apply, enabled, result, err)
		}
		after, ok := result.After.(switches.MulticastSnoopingGlobal)
		f.mu.Lock()
		writes := f.writes
		f.mu.Unlock()
		if !ok || after.Enabled != enabled || writes != step.writes {
			t.Fatalf("mutation after = %+v, sent %d writes; wanted %d", result.After, writes, step.writes)
		}
	}
}

func TestGlobalIGMPWriteProtections(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(*fixture, *switches.MulticastSnoopingGlobalIntent)
		want   error
		writes int
	}{
		{"stale baseline", func(_ *fixture, i *switches.MulticastSnoopingGlobalIntent) {
			i.Expected = &switches.MulticastSnoopingGlobal{Enabled: true}
		}, switches.ErrConflict, 0},
		{"active data link", func(f *fixture, _ *switches.MulticastSnoopingGlobalIntent) {
			f.link = 2
		}, switches.ErrConflict, 0},
		{"configured trunk", func(f *fixture, _ *switches.MulticastSnoopingGlobalIntent) {
			f.trunkList = "['00011']"
		}, switches.ErrConflict, 0},
		{"static group", func(f *fixture, _ *switches.MulticastSnoopingGlobalIntent) {
			f.diagnostics["/DS/IgsGroup.js"] = "var ds_staticGrp=[[10,'239.1.2.3',16]]; var ds_igsGroup=[];"
		}, switches.ErrConflict, 0},
		{"missing group table", func(f *fixture, _ *switches.MulticastSnoopingGlobalIntent) {
			f.diagnostics["/DS/IgsGroup.js"] = "var ds_igsGroup=[];"
		}, switches.ErrUnsupported, 0},
		{"unchanged readback", func(f *fixture, _ *switches.MulticastSnoopingGlobalIntent) {
			f.ignoreWrite = true
		}, switches.ErrApplyUncertain, 1},
		{"contradictory port readback", func(f *fixture, _ *switches.MulticastSnoopingGlobalIntent) {
			f.otherChange = true
		}, switches.ErrApplyUncertain, 1},
		{"disabled trunk mask changed", func(f *fixture, _ *switches.MulticastSnoopingGlobalIntent) {
			f.trunkEnabled = 0
			f.trunkList = "['00110']"
			f.trunkAfterWrite = "['00011']"
		}, switches.ErrApplyUncertain, 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f, c := newIGMPFixture(t, 5)
			enabled := true
			intent := &switches.MulticastSnoopingGlobalIntent{Enabled: &enabled}
			f.mu.Lock()
			test.setup(f, intent)
			f.mu.Unlock()
			_, err := c.Mutate(t.Context(), switches.Mutation{
				Resource: "igmp_config", Action: "update", IGMPConfig: &switches.MulticastSnoopingIntent{Global: intent},
			}, true)
			f.mu.Lock()
			writes := f.writes
			f.mu.Unlock()
			if !errors.Is(err, test.want) || writes != test.writes {
				t.Fatalf("mutation = %v with %d writes, want %v with %d writes", err, writes, test.want, test.writes)
			}
		})
	}
}
