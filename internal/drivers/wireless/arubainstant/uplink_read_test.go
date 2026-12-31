package arubainstant

import (
	"strings"
	"testing"
)

const instantUplinkFixture = `Uplink wired-1         :DHCP
Uplink Table
--------------
Type      VLAN  State  Reach State  Prio  In Use  Interface  IP               Mask           GW             Sent  Lost  Cont lost
----      ----  -----  -----------  ----  ------  ---------  --               ----           --             ----  ----  ---------
Ethernet  1     UP     UP           0     Yes     br0        192.0.2.2        255.255.255.0  192.0.2.1      0     0     0
Cellular  0     INIT   INIT         7     No      ppp0       0.0.0.0          0.0.0.0        0.0.0.0        0     0     0
Wifi-sta  0     INIT   INIT         6     No      wuplink0   0.0.0.0          0.0.0.0        0.0.0.0        0     0     0
Wired Port Table
------------------
Port  State  Type  Bonding(Admin/Oper/Active)
----  -----  ----  --------------------------
eth0  UP     WAN   Yes/Yes/Yes
eth1  DOWN   WAN   Yes/Yes/No`

func TestStandaloneVisualManagementUplink(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{"show uplink status": instantUplinkFixture}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	reader := ap.WiredConnection().ManagementUplink
	if reader == nil {
		t.Fatal("verified AP should expose the active Ethernet management uplink")
	}
	for _, tt := range []struct {
		name, raw, port string
		bad             bool
	}{
		{"active eth0", instantUplinkFixture, "eth0", false},
		{"two active members", strings.Replace(instantUplinkFixture, "eth1  DOWN   WAN   Yes/Yes/No", "eth1  UP   WAN   Yes/Yes/Yes", 1), "", false},
		{"incomplete port table", strings.Split(instantUplinkFixture, "\neth1")[0], "", true},
		{"other medium selected", strings.Replace(strings.Replace(instantUplinkFixture, "Yes     br0", "No      br0", 1), "No      ppp0", "Yes      ppp0", 1), "", false},
		{"active down port", strings.Replace(instantUplinkFixture, "eth0  UP ", "eth0  DOWN ", 1), "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f.extra["show uplink status"] = tt.raw
			got, err := reader.ManagementUplink(t.Context())
			if got != tt.port || (err != nil) != tt.bad {
				t.Fatalf("uplink=%q error=%v", got, err)
			}
		})
	}
}
