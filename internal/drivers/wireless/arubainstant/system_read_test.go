package arubainstant

import (
	"slices"
	"testing"
)

const instantNTPStatusFixture = `Ntp Status
----------
remote            refid           st  t  when  poll  reach  delay    offset   jitter
------            -----           --  -  ----  ----  -----  -----    ------   ------
+192.0.2.11       192.0.2.9       2   u  23    64    377    65.117   -1.047   3.343
*192.0.2.12       192.0.2.8       2   u  3     64    377    16.541   -7.808   2.852
* conductor synced, # conductor unsynced, + selected, - candidate, x candidate, ~ configured`

func TestStandaloneSystemAndNTPUseIndependentNativeSources(t *testing.T) {
	f := stock("Standalone")
	f.version += "\nAP uptime is 2 days 7 hours 53 minutes 17 seconds"
	f.extra = map[string]string{
		instantSystemName: "name lab-ap",
		instantNTPPeers:   "ntp-server time.example.test",
		instantNTPStatus:  instantNTPStatusFixture,
	}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	wired := ap.WiredConnection()
	if wired == nil || wired.SystemInfoRead == nil || wired.NTPRead == nil {
		t.Fatal("verified Standalone lacks typed system and NTP reads")
	}
	info, err := wired.SystemInfoRead.SystemInfo(t.Context())
	if err != nil || info.Settings == nil || info.Settings.Name == nil || *info.Settings.Name != "lab-ap" || info.SerialNumber != "example" || info.UptimeSeconds == nil || *info.UptimeSeconds != 201197 || info.Settings.Location != nil || info.Settings.Contact != nil {
		t.Fatalf("incorrect system projection: %+v, %v", info, err)
	}
	ntp, err := wired.NTPRead.NTP(t.Context())
	if err != nil || ntp.Mode != "unicast" || len(ntp.Servers) != 1 || ntp.Servers[0].Host != "time.example.test" || ntp.PollIntervalSeconds != 0 || ntp.Status == nil || ntp.Status.Server != "192.0.2.12" || ntp.Status.Stratum != 2 {
		t.Fatalf("NTP configured peers and observed synchronization were conflated: %+v, %v", ntp, err)
	}
	f.extra["show running-config | include ^ntp-server[[:space:]]"] = ""
	ntp, err = wired.NTPRead.NTP(t.Context())
	if err != nil || ntp.Servers == nil || len(ntp.Servers) != 0 || ntp.Status == nil || ntp.Mode != "unicast" {
		t.Fatalf("factory peers were reported as explicit configuration: %+v, %v", ntp, err)
	}
	f.extra["show running-config | include ^ntp-server[[:space:]]"] = "ntp-server time.example.test unexpected-option"
	if _, err := wired.NTPRead.NTP(t.Context()); err == nil {
		t.Fatal("unqualified configured peer options were silently accepted")
	}
	f.extra["show running-config | include ^ntp-server[[:space:]]"] = "ntp-server time.example.test,time2.example.test"
	ntp, err = wired.NTPRead.NTP(t.Context())
	if err != nil || len(ntp.Servers) != 2 || ntp.Servers[0].Host != "time.example.test" || ntp.Servers[1].Host != "time2.example.test" {
		t.Fatalf("multi-peer native order was not preserved: %+v, %v", ntp, err)
	}
	f.extra["show running-config | include ^name[[:space:]]"] = "name different-ap\nname duplicate"
	if _, err := wired.SystemInfoRead.SystemInfo(t.Context()); err == nil {
		t.Fatal("ambiguous configured system name was silently accepted")
	}
	f.mode = "Cluster"
	f.commands = nil
	if _, err := wired.NTPRead.NTP(t.Context()); err == nil || !slices.Equal(f.commands, []string{showMode}) {
		t.Fatal("NTP read did not stop at mode drift")
	}
}
