package openwrt

import (
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestNTPUsesTheStockNamedSection(t *testing.T) {
	state, err := decodeOpenWrtNTP(`system.@system[0]=system
system.@system[0].zonename='UTC'
system.ntp=timeserver
system.ntp.server='192.0.2.3' 'time.example.test'
system.ntp.use_dhcp='1'
system.ntp.enable_server='1'`)
	if err != nil || state.config.Mode != "unicast" || len(state.config.Servers) != 2 ||
		!state.serve || !state.useDHCP {
		t.Fatalf("NTP state = %+v, %v", state, err)
	}
	script := state.writeScript(switches.NTPIntent{Remove: "TIME.EXAMPLE.TEST"})
	if !strings.Contains(script, `stage del_list "$work/system.ntp.server=time.example.test"`) ||
		!strings.Contains(script, "/etc/init.d/sysntpd reload") || strings.Contains(script, "stage delete") {
		t.Fatalf("unexpected NTP transaction:\n%s", script)
	}
}

func TestNTPRuntimeVerifiesConfiguredPeersAndServerMode(t *testing.T) {
	const runtime = `{"sysntpd":{"instances":{"instance1":{"running":true,
		"command":["/usr/sbin/ntpd","-n","-N","-l","-p","time.example","-p","192.0.2.11"]}}}}`
	state := openWrtNTPState{
		config: switches.NTPConfig{Mode: "unicast", Servers: []switches.NTPServer{{Host: "time.example"}}},
		serve:  true, useDHCP: true,
	}
	if !ntpRuntimeMatches(runtime, state) {
		t.Fatal("stock NTP process with one configured and one DHCP peer was not recognized")
	}
	for _, wantMismatch := range []string{
		strings.Replace(runtime, `,"-l"`, "", 1),
		strings.Replace(runtime, `"time.example"`, `"other.example"`, 1),
		strings.Replace(runtime, `"running":true`, `"running":false`, 1),
	} {
		if ntpRuntimeMatches(wantMismatch, state) {
			t.Fatalf("accepted divergent NTP runtime: %s", wantMismatch)
		}
	}
	state.useDHCP = false
	if ntpRuntimeMatches(runtime, state) {
		t.Fatal("accepted an unexpected runtime peer with DHCP sources disabled")
	}
}

func TestNTPActivationUsesUCIEnabledOption(t *testing.T) {
	state, err := decodeOpenWrtNTP(`system.ntp=timeserver
system.ntp.enabled='0'
system.ntp.server='time.example.test'
system.ntp.use_dhcp='0'`)
	if err != nil {
		t.Fatal(err)
	}
	intent := switches.NTPIntent{Mode: "unicast"}
	script := state.writeScript(intent)
	if !strings.Contains(script, `stage set "$work/system.ntp.enabled=1"`) ||
		strings.Contains(script, "stage del_list") || !strings.Contains(script, "/etc/init.d/sysntpd reload") {
		t.Fatalf("activation did not use the UCI enabled option: %s", script)
	}
}
