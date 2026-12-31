package arubainstant

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// Standalone AP-515, 8.13.2.0 LSR (build 95415); command bodies only.
// The interface and AP MACs are synthetic; counters are not projected.
const wiredStatusFixture = `Port Status
-----------
Port  Type   Admin-State  Oper-State  STP-State  Dot3az   Loop-Protect  Storm-Control  Loop-Detection-TX  Loop-Detection-RX
----  ----   -----------  ----------  ---------  ------   ------------  -------------  -----------------  -----------------
eth0  2.5GE  up           up          N/A        Disable  OFF           OFF            0                  0
eth1  GE     up           down        N/A        Disable  OFF           OFF            0                  0
eth2  USB    up           down        N/A        Disable  OFF           OFF            0                  0`

const wiredDetailsFixture = `Swarm Port Stats
----------------
Mac Address        AP                 IF Index  Frames  [in]  Frames [out]  Bytes   [in]  Bytes  [out]  Speed     Duplex  Link
-----------        --                 --------  ------------  ------------  ------------  ------------  -----     ------  ----
02:00:00:00:00:10  02:00:00:00:00:10  0         97            33            4120          810           2500Mbps  full    up
02:00:00:00:00:11  02:00:00:00:00:10  1         0             0             0             0             auto      half    down
02:00:00:00:00:12  02:00:00:00:00:10  2         0             0             0             0             auto      auto    down`

func TestAP515WiredPortStatus(t *testing.T) {
	got, err := parseWiredPortStatus(wiredStatusFixture, wiredDetailsFixture)
	if err != nil {
		t.Fatal(err)
	}
	want := []switches.PortStatus{
		{Port: "eth0", Admin: "up", Enabled: new(true), LinkUp: new(true), Negotiated: "2500 Mbps Full"},
		{Port: "eth1", Admin: "up", Enabled: new(true), LinkUp: new(false)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("status: got %+v, want %+v", got, want)
	}
}

func TestAP515WiredPortStatusJoinsByNativeIndex(t *testing.T) {
	status := strings.Split(wiredStatusFixture, "\n")
	details := strings.Split(wiredDetailsFixture, "\n")
	// Synthetic transition: E0 is disabled; E1 has a link; USB may also be up.
	status[4] = strings.Replace(status[4], "up           up  ", "down         down", 1)
	status[5] = strings.Replace(status[5], "down", "up  ", 1)
	status[6] = strings.Replace(status[6], "down", "up  ", 1)
	details[4] = strings.Replace(details[4], "full    up", "full    down", 1) // stale speed must not surface
	details[5] = strings.Replace(details[5], "auto      half    down", "1000Mbps  full    up", 1)
	details[6] = strings.Replace(details[6], "auto    down", "auto    up", 1)
	status[4], status[6] = status[6], status[4]
	details[4], details[5] = details[5], details[4]
	got, err := parseWiredPortStatus(strings.Join(status, "\r\n"), strings.Join(details, "\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []switches.PortStatus{
		{Port: "eth0", Admin: "down", Enabled: new(false), LinkUp: new(false)},
		{Port: "eth1", Admin: "up", Enabled: new(true), LinkUp: new(true), Negotiated: "1000 Mbps Full"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("status: got %+v, want %+v", got, want)
	}
}

func TestAP515WiredPortStatusRejectsUnqualifiedEvidence(t *testing.T) {
	for _, test := range []struct {
		name    string
		status  string
		details string
	}{
		{"truncated status", wiredStatusFixture[:strings.LastIndex(wiredStatusFixture, "\n")], wiredDetailsFixture},
		{"truncated details", wiredStatusFixture, wiredDetailsFixture[:strings.LastIndex(wiredDetailsFixture, "\n")]},
		{"duplicate port", strings.Replace(wiredStatusFixture, "eth1", "eth0", 1), wiredDetailsFixture},
		{"wrong native media", strings.Replace(wiredStatusFixture, "USB", "GE", 1), wiredDetailsFixture},
		{"wrong column", strings.Replace(wiredStatusFixture, "Oper-State", "Something-Else", 1), wiredDetailsFixture},
		{"duplicate native index", wiredStatusFixture, strings.Replace(wiredDetailsFixture, "  1         ", "  0         ", 1)},
		{"unexpected native index", wiredStatusFixture, strings.Replace(wiredDetailsFixture, "  1         ", "  3         ", 1)},
		{"unqualified native index", wiredStatusFixture, strings.Replace(wiredDetailsFixture, "  1         ", "  +1        ", 1)},
		{"extra data", wiredStatusFixture, wiredDetailsFixture + "\nextra row"},
		{"mixed AP identities", wiredStatusFixture, strings.Replace(wiredDetailsFixture, ":10  1", ":99  1", 1)},
		{"racing link state", wiredStatusFixture, strings.Replace(wiredDetailsFixture, "full    up", "full    down", 1)},
		{"unresolved speed on active link", wiredStatusFixture, strings.Replace(wiredDetailsFixture, "2500Mbps", "auto", 1)},
		{"speed exceeds physical media", wiredStatusFixture, strings.Replace(wiredDetailsFixture, "2500Mbps", "10000Mbps", 1)},
		{"unresolved duplex on active link", wiredStatusFixture, strings.Replace(wiredDetailsFixture, "full    up", "auto    up", 1)},
		{"CLI rejection", wiredStatusFixture, "% Invalid input [synthetic]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseWiredPortStatus(test.status, test.details)
			if got != nil || !errors.Is(err, errWiredStatus) {
				t.Fatalf("expected no status and redacted error: got %v, %v", got, err)
			}
		})
	}
}
