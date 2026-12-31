package tplinkeasymanaged

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestSnapshotProfiles(t *testing.T) {
	for _, test := range []struct {
		model, hardware, firmware string
		ports, lags               int
		carriesNames              bool
	}{
		{"TL-SG205E", "1.0", "1.0.1 Build 20250609 Rel.75246", 5, 2, false},
		{"TL-SG205PE", "1.0", "1.0.1 Build 20250609 Rel.75246", 5, 2, false},
		{"TL-SG208E", "1.0", "1.0.1 Build 20250609 Rel.75246", 8, 2, false},
		{"TL-SG208PE", "1.0", "1.0.0 Build 20250610 Rel.54994", 8, 2, false},
		{"TL-SG216E", "1.0", "1.0.1 Build 20250609 Rel.76231", 16, 4, false},
		{"ES205G", "2.0", "2.0.0 Build 20260421 Rel.25651", 5, 2, true},
		{"ES208G", "2.0", "2.0.0 Build 20260421 Rel.25651", 8, 2, true},
		{"ES208GP", "2.0", "2.0.0 Build 20260516 Rel.11815", 8, 2, true},
	} {
		t.Run(test.model, func(t *testing.T) {
			pages := fixturePages(t, test.model, test.hardware, test.firmware, test.ports, test.lags, test.carriesNames)
			pages[portPage].Data = []byte(strings.Replace(string(pages[portPage].Data), "portState = [0,0,", "portState = [0,2,", 1))
			conn, err := OpenSnapshot(t.Context(), pages)
			if err != nil {
				t.Fatal(err)
			}
			if want := (switches.Identity{Brand: "TP-Link", Model: test.model, Hardware: test.hardware, Firmware: test.firmware}); conn.Identity() != want {
				t.Fatalf("identity = %+v, want %+v", conn.Identity(), want)
			}
			if conn.VLANWrite != nil || conn.InterfaceWrite != nil || conn.ManagementIPv4Plan != nil || conn.VLANEdit != nil || conn.PortEdit != nil {
				t.Fatal("an offline snapshot exposed a write service")
			}
			if conn.LoopPortsRead == nil || conn.LoopConfigRead != nil {
				t.Fatal("snapshot did not distinguish captured port observations from the global loop setting")
			}
			if conn.SystemInfoRead == nil || conn.SystemSettingsWrite != nil {
				t.Fatalf("unexpected snapshot system services: %+v", conn.Services)
			}
			name := "fixture"
			wantInfo := switches.SystemInfo{BaseMAC: "02:00:00:00:00:01", Settings: &switches.SystemSettings{Name: &name}}
			info, err := conn.SystemInfoRead.SystemInfo(t.Context())
			if err != nil || !reflect.DeepEqual(info, wantInfo) {
				t.Fatalf("system info without a captured serial = %+v, %v; want %+v", info, err, wantInfo)
			}
			loop, err := conn.LoopPortsRead.LoopDetectionPorts(t.Context())
			if err != nil || len(loop) != test.ports || loop[1].Status != "loop-detected" {
				t.Fatalf("snapshot loop observations = %+v, %v", loop, err)
			}
			inventory, err := conn.Inventory.Inventory(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if len(inventory.Interfaces) != test.ports || len(inventory.VLANs) != 1 || inventory.LAGs == nil {
				t.Fatalf("inventory = %+v", inventory)
			}
			last := inventory.Interfaces[test.ports-1]
			if last.Port != fmt.Sprint(test.ports) || last.LinkUp == nil || !*last.LinkUp || last.PVID == nil || *last.PVID != 1 ||
				len(inventory.VLANs[0].Untagged) != test.ports || inventory.VLANs[0].Untagged[test.ports-1] != last.Port {
				t.Fatalf("port or VLAN numbering did not survive: %+v, %+v", last, inventory.VLANs[0])
			}
			management, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
			if err != nil || management.Interface != "Vlan1" || management.Mode != switches.IPv4DHCP ||
				management.Configured != nil || management.Effective == nil || management.Effective.Address != "192.0.2.30/24" ||
				management.NameServers == nil || len(management.NameServers) != 0 || !management.DNSEnabled {
				t.Fatalf("management IPv4 = %+v, error = %v", management, err)
			}
		})
	}
}

func TestSnapshotStaticManagementUsesNativeManagementVLAN(t *testing.T) {
	pages := fixturePages(t, "TL-SG208E", "1.0", "1.0.1 Build 20250609 Rel.75246", 8, 2, false)
	pages["vlan_8021q.html"].Data = []byte(strings.NewReplacer("mgmtVid = 1", "mgmtVid = 10", "count:1", "count:2").Replace(string(pages["vlan_8021q.html"].Data)))
	pages["vlanEntry.xml"].Data = []byte("1,1,,0,0,510;2,10,management,0,2,0;")
	pages["sys_Ipsetting.html"].Data = []byte(`<script>var ip_ds={state:0,vlan:1,maxVlan:4094,autodnsstate:0,
ipStr:['192.0.2.30'],netmaskStr:['255.255.255.0'],gatewayStr:['192.0.2.1'],dnsStr:['198.51.100.1']};</script>`)
	conn, err := OpenSnapshot(t.Context(), pages)
	if err != nil {
		t.Fatal(err)
	}
	management, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
	want := switches.IPv4Network{Address: "192.0.2.30/24", Gateway: "192.0.2.1"}
	if err != nil || management.Interface != "Vlan10" || management.Mode != switches.IPv4Static ||
		management.Configured == nil || management.Effective == nil || *management.Configured != want || *management.Effective != want ||
		!management.DNSEnabled || len(management.NameServers) != 1 || management.NameServers[0] != "198.51.100.1" {
		t.Fatalf("management IPv4 = %+v, error = %v", management, err)
	}
}

func TestManagementIPv4UsesStockAddressAndDNSRules(t *testing.T) {
	for _, test := range []struct {
		name, address, mask, dns, wantAddress, wantDNS string
		mode, autoDNS                                  int
	}{
		{"static link-local", "169.254.20.30", "255.255.0.0", "169.254.20.1", "169.254.20.30/16", "169.254.20.1", 0, 0},
		{"static subnet address", "192.0.2.64", "255.255.255.192", "0.0.0.0", "", "", 0, 0},
		{"static subnet broadcast", "192.0.2.127", "255.255.255.192", "0.0.0.0", "", "", 0, 0},
		{"static host-only mask", "192.0.2.30", "255.255.255.255", "0.0.0.0", "", "", 0, 0},
		{"DHCP automatic DNS", "192.0.2.30", "255.255.255.255", "198.51.100.1", "192.0.2.30/32", "", 1, 1},
		{"DHCP manual DNS", "192.0.2.30", "255.255.255.0", "198.51.100.1", "192.0.2.30/24", "198.51.100.1", 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			page := fmt.Appendf(nil, `<script>var ip_ds={state:%d,vlan:1,maxVlan:4094,autodnsstate:%d,
				ipStr:['%s'],netmaskStr:['%s'],gatewayStr:['0.0.0.0'],dnsStr:['%s']};</script>`,
				test.mode, test.autoDNS, test.address, test.mask, test.dns)
			value, err := parseManagementIPv4(page, 1)
			if test.wantAddress == "" {
				if err == nil {
					t.Fatalf("accepted invalid static address: %+v", value)
				}
				return
			}
			if err != nil || value.Effective == nil || value.Effective.Address != test.wantAddress ||
				test.mode == 0 && (value.Configured == nil || *value.Configured != *value.Effective) ||
				test.mode == 1 && value.Configured != nil {
				t.Fatalf("management IPv4 = %+v, error = %v", value, err)
			}
			wantServers := 0
			if test.wantDNS != "" {
				wantServers = 1
			}
			if value.NameServers == nil || len(value.NameServers) != wantServers ||
				wantServers == 1 && value.NameServers[0] != test.wantDNS || !value.DNSEnabled {
				t.Fatalf("DNS settings = %+v", value)
			}
		})
	}
}

func TestSnapshotRejectsDisabledAndIncompleteCaptures(t *testing.T) {
	if _, err := OpenSnapshot(webmgmt.WithVerifiedOnly(t.Context()), fstest.MapFS{}); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("snapshot was allowed under verified-only: %v", err)
	}

	for _, test := range []struct {
		name, page, from, to string
	}{
		{"wrong revision", "sys_SystemInfoRpm.html", "Rel.75246", "Rel.12345"},
		{"wrong layout", "sys_portsetting.html", "max_port_num = [8]", "max_port_num = [5]"},
		{"null state", "sys_portsetting.html", "state:[1,", "state:[null,"},
		{"duplicate configuration", "sys_portsetting.html", "mode_cfg:", `state:[],mode_cfg:`},
		{"missing loop state", "sys_portsetting.html", "var portState", "var unused"},
		{"incomplete loop state", "sys_portsetting.html", "portState = [0,", "portState = ["},
		{"unknown loop state", "sys_portsetting.html", "portState = [0,", "portState = [3,"},
		{"malformed subnet", "sys_Ipsetting.html", "255.255.255.0", "255.255.0.255"},
		{"missing management VLAN", "sys_Ipsetting.html", "vlan:1,", "vlan:2,"},
		{"VLAN count mismatch", "vlan_8021q.html", "count:1", "count:2"},
		{"VLAN mask bit zero", "vlanEntry.xml", "510", "511"},
		{"overlapping membership", "vlanEntry.xml", ",0,510", ",2,510"},
		{"incomplete port readback", "portCur.xml", "&0,0,0,0,0,0,0,0,", "&0,0,"},
		{"emulator login page", "sys_SystemInfoRpm.html", "var data_info", "var logonInfo"},
	} {
		t.Run(test.name, func(t *testing.T) {
			pages := fixturePages(t, "TL-SG208E", "1.0", "1.0.1 Build 20250609 Rel.75246", 8, 2, false)
			data := pages[test.page]
			changed := strings.Replace(string(data.Data), test.from, test.to, 1)
			if changed == string(data.Data) {
				t.Fatalf("broken test: replacement not found in %s", test.page)
			}
			data.Data = []byte(changed)
			if _, err := OpenSnapshot(t.Context(), pages); err == nil {
				t.Fatal("accepted inconsistent snapshot")
			}
		})
	}
}

func fixturePages(t *testing.T, model, hardware, firmware string, ports, lags int, names bool) fstest.MapFS {
	t.Helper()
	directory := os.DirFS("testdata/tl-sg208e")
	pages := fstest.MapFS{}
	for _, path := range []string{"sys_SystemInfoRpm.html", "sys_Ipsetting.html", "sys_portsetting.html", "portCur.xml", "vlan_8021q.html", "vlanEntry.xml"} {
		data, err := fs.ReadFile(directory, path)
		if err != nil {
			t.Fatal(err)
		}
		pages[path] = &fstest.MapFile{Data: data}
	}
	pages["sys_SystemInfoRpm.html"].Data = []byte(strings.NewReplacer("TL-SG208E", model, "1.0\"]", hardware+"\"]",
		"1.0.1 Build 20250609 Rel.75246", firmware).Replace(string(pages["sys_SystemInfoRpm.html"].Data)))
	if ports != 8 || names {
		array := func(value string) string { return strings.Repeat(value+",", ports) }
		portNames := ""
		if names {
			portNames = "var port_name = [" + array(`""`) + "];"
			ip := pages["sys_Ipsetting.html"]
			ip.Data = []byte(strings.Replace(string(ip.Data), "};", `,dhcpOption12:['']};`, 1))
		}
		pages["sys_portsetting.html"].Data = fmt.Appendf(nil,
			`<script>var max_port_num = [%d]; var all_info = {state:[%s],spd_cfg:[%s],mode_cfg:[%s],fc_cfg:[%s],ability:[%s],trunk_info:[%s],}; var portState = [%s]; %s</script>`,
			ports, array("1"), array("0"), array("2"), array("0"), array("31"), array("0"), array("0"), portNames)
		pages["portCur.xml"].Data = []byte(strings.Repeat("0,", ports-1) + "1,&" +
			strings.Repeat("1,", ports-1) + "3,&" + strings.Repeat("0,", ports-1) + "1,&" + array("0") + "&")
		pages["vlan_8021q.html"].Data = fmt.Appendf(nil, `<script>var portMaxNum = %d; var vlan1qMaxNum = 32;
var vlanState = 2; var vlan_ds = {vlan_info:[],count:1}; var pvids = [%s];
var ingressChecks = [%s]; var mgmtVid = 1; var trunk_conf = {maxTrunkNum:%d,count:0,info:[%s]};</script>`,
			ports, array("1"), array("1"), lags, strings.Repeat("{valid:0,mbrs:["+array("0")+"]},", lags))
		pages["vlanEntry.xml"].Data = fmt.Appendf(nil, "1,1,,0,0,%d;", (1<<(ports+1))-2)
	}
	return pages
}
