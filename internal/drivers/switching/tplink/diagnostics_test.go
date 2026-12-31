package tplink

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestStockSystemInfo(t *testing.T) {
	f := newWriteFixture(t)
	reader := f.connection.SystemInfoRead
	if reader == nil || f.connection.SystemSettingsWrite != nil {
		t.Fatalf("unexpected system services: %+v", f.connection.Services)
	}
	info, err := reader.SystemInfo(t.Context())
	want := switches.SystemInfo{Description: "Lab_Switch", BaseMAC: "02:00:00:00:00:42"}
	if err != nil || info != want {
		t.Fatalf("system info = %+v, %v; want %+v", info, err, want)
	}
	f.mu.Lock()
	original := f.identityPage
	f.mu.Unlock()
	for _, mac := range []string{"bad-mac", "02-00-00-00-00-00-00-42", "01-00-00-00-00-42", "00-00-00-00-00-00"} {
		f.mu.Lock()
		f.identityPage = strings.Replace(original, "02-00-00-00-00-42", mac, 1)
		f.mu.Unlock()
		info, err := reader.SystemInfo(t.Context())
		if err != nil || info != (switches.SystemInfo{Description: "Lab_Switch"}) {
			t.Fatalf("system info with %q = %+v, %v", mac, info, err)
		}
	}
	if f.writeCount() != 0 {
		t.Fatal("system info read performed a write")
	}
}

func TestVerifiedOnlyIncludesStockCountersAndExcludesSystemInfo(t *testing.T) {
	f := newWriteFixture(t)
	f.connection.Close()
	conn, err := Connect(webmgmt.WithVerifiedOnly(t.Context()), f.origin, true, func(bool) (string, string, error) {
		return "fixture-user", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.SystemInfoRead != nil || conn.Status == nil || conn.Counters == nil {
		t.Fatalf("unexpected verified-only services: %+v", conn.Services)
	}
}

func TestStockDiagnostics(t *testing.T) {
	f := newWriteFixture(t)
	c := f.connection
	if c.Counters == nil || c.ManagementIPv4Read == nil || c.Loop == nil || c.LoopConfigRead == nil ||
		c.IGMP == nil || c.IGMPConfigRead == nil || c.IGMPGroupsRead == nil {
		t.Fatalf("missing stock diagnostics: %+v", c.Services)
	}
	ctx := t.Context()
	counters, err := c.Counters.PortCounters(ctx)
	wantCount := switches.PortCounters{Port: "1", Link: "1G full", TXGood: 100, TXBad: 1, RXGood: 200, RXBad: 2}
	if err != nil || len(counters) != 8 || counters[0] != wantCount || counters[7].Port != "8" {
		t.Fatalf("port counters = %+v, %v", counters, err)
	}
	ipv4, err := c.ManagementIPv4Read.ManagementIPv4(ctx)
	if err != nil || ipv4.Interface != "management" || ipv4.VLAN != 1 ||
		ipv4.Mode != switches.IPv4Static || ipv4.Configured == nil ||
		ipv4.Configured.Address != "192.0.2.20/24" || ipv4.Configured.Gateway != "192.0.2.1" ||
		ipv4.DNSEnabled || !reflect.DeepEqual(ipv4.NameServers, []string{}) {
		t.Fatalf("management IPv4 = %+v, %v", ipv4, err)
	}
	loop, err := c.Loop.LoopProtection(ctx)
	if err != nil || loop.Mode != "enabled" {
		t.Fatalf("loop protection = %+v, %v", loop, err)
	}
	loopConfig, err := c.LoopConfigRead.LoopDetectionConfig(ctx)
	if err != nil || !loopConfig.Enabled {
		t.Fatalf("loop configuration = %+v, %v", loopConfig, err)
	}
	igmp, err := c.IGMP.IGMPSnooping(ctx)
	wantGroups := []switches.MulticastGroup{{Address: "239.1.2.3", VLAN: 42, Port: "1"}, {Address: "239.1.2.3", VLAN: 42, Port: "8"}}
	if err != nil || !igmp.Enabled || igmp.GroupsUnavailable || !reflect.DeepEqual(igmp.Groups, wantGroups) {
		t.Fatalf("IGMP = %+v, %v", igmp, err)
	}
	groups, err := c.IGMPGroupsRead.IGMPGroups(ctx)
	if err != nil || !reflect.DeepEqual(groups, wantGroups) {
		t.Fatalf("IGMP groups = %+v, %v", groups, err)
	}
	config, err := c.IGMPConfigRead.IGMPConfig(ctx)
	if err != nil || !config.Global.Enabled || config.Global.ReportSuppression == nil ||
		*config.Global.ReportSuppression != 0 || !config.VLANsUnavailable {
		t.Fatalf("IGMP configuration = %+v, %v", config, err)
	}
	f.mu.Lock()
	f.lag = 2
	f.mu.Unlock()
	lags, err := c.LAG.LinkAggregation(ctx)
	wantLAGs := []switches.LAG{
		{ID: "2", Mode: "static", Members: []string{"6", "7"}},
	}
	if err != nil || !reflect.DeepEqual(lags, wantLAGs) {
		t.Fatalf("LAG configuration = %+v, %v", lags, err)
	}
	if f.writeCount() != 0 {
		t.Fatal("diagnostic reads performed a write")
	}
}

func TestStockPortCounterLayouts(t *testing.T) {
	f := newWriteFixture(t)
	const physicalStates = "1,1,1,1,1,1,1,1"
	const physicalLinks = "6,0,0,0,0,0,0,5"
	physicalPackets := "100,1,200,2" + strings.Repeat(",0,0,0,0", 6) + ",300,3,400,4"
	for _, tt := range []struct {
		name                            string
		stateTail, linkTail, packetTail string
		wantError                       bool
	}{
		{name: "physical ports only"},
		{name: "full zero padding", stateTail: ",0,0", linkTail: ",0,0", packetTail: ",0,0,0,0,0,0,0,0"},
		{name: "stock short zero padding", stateTail: ",0,0", linkTail: ",0,0", packetTail: ",0,0"},
		{name: "short padding without padded state", linkTail: ",0,0", packetTail: ",0,0", wantError: true},
		{name: "short padding without padded link", stateTail: ",0,0", packetTail: ",0,0", wantError: true},
		{name: "unexpected packet count", stateTail: ",0,0", linkTail: ",0,0", packetTail: ",0,0,0,0", wantError: true},
		{name: "nonzero short packet padding", stateTail: ",0,0", linkTail: ",0,0", packetTail: ",0,1", wantError: true},
		{name: "nonzero full packet padding", stateTail: ",0,0", linkTail: ",0,0", packetTail: ",0,0,0,0,0,0,0,1", wantError: true},
		{name: "nonzero state padding", stateTail: ",0,1", linkTail: ",0,0", packetTail: ",0,0", wantError: true},
		{name: "nonzero link padding", stateTail: ",0,0", linkTail: ",0,1", packetTail: ",0,0", wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f.mu.Lock()
			f.counterPage = fmt.Sprintf(`<script>var max_port_num = 8;
var all_info = {state:[%s],link_status:[%s],pkts:[%s]};</script>`,
				physicalStates+tt.stateTail, physicalLinks+tt.linkTail, physicalPackets+tt.packetTail)
			f.mu.Unlock()

			counters, err := f.connection.Counters.PortCounters(t.Context())
			if tt.wantError {
				if err == nil || counters != nil {
					t.Fatalf("malformed counters returned %+v, %v", counters, err)
				}
				return
			}
			first := switches.PortCounters{Port: "1", Link: "1G full", TXGood: 100, TXBad: 1, RXGood: 200, RXBad: 2}
			last := switches.PortCounters{Port: "8", Link: "100M full", TXGood: 300, TXBad: 3, RXGood: 400, RXBad: 4}
			if err != nil || len(counters) != 8 || counters[0] != first || counters[7] != last {
				t.Fatalf("port counters = %+v, %v; want 8 ports with first %+v and last %+v", counters, err, first, last)
			}
		})
	}
}

func TestStockIGMPGroupReportsLogicalLAGOnce(t *testing.T) {
	f := newWriteFixture(t)
	f.mu.Lock()
	f.igmpPage = `<script>var igmp_ds = {state:1,suppressionState:0,count:1,ipStr:[0xEF010203],
vlanStr:[42],portStr:[0xe2],lagMbrs:[0,0x60]};</script>`
	f.mu.Unlock()
	groups, err := f.connection.IGMPGroupsRead.IGMPGroups(t.Context())
	want := []switches.MulticastGroup{
		{Address: "239.1.2.3", VLAN: 42, Port: "LAG2"},
		{Address: "239.1.2.3", VLAN: 42, Port: "2"},
		{Address: "239.1.2.3", VLAN: 42, Port: "8"},
	}
	if err != nil || !reflect.DeepEqual(groups, want) {
		t.Fatalf("IGMP groups = %+v, %v; want %+v", groups, err, want)
	}
	f.mu.Lock()
	f.igmpPage = strings.Replace(f.igmpPage, "lagMbrs:[0,0x60]", "lagMbrs:[0x20,0x60]", 1)
	f.mu.Unlock()
	if rows, err := f.connection.IGMPGroupsRead.IGMPGroups(t.Context()); err == nil {
		t.Fatalf("ambiguous LAG membership accepted: %+v", rows)
	}
}
