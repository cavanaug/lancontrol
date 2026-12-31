package arubainstant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const versionOutput = `HPE Aruba Networking Wireless Operating System.
AOS-8 (MODEL: 515), Version 8.13.2.0 LSR
Compiled on 2026-03-25 at 13:00:17 UTC (build 95415) by jenkins`

const exampleAPs = `1 Access Point
--------------

Name               IP Address       Mode    Spectrum  Clients  Type         Mesh Role     Zone       Site  Serial #    radio0 Channel  radio0 Power (dBm)  radio0 Utilization (%)  radio0 Noise Floor (dBm)  radio1 Channel  radio1 Power (dBm)
----               ----------       ----    --------  -------  ----         ------------  ---------  ----  --------    --------------  ------------------  ----------------------  ------------------------  --------------  ------------------
02:00:00:00:00:01  192.0.2.2*       access  disable   0        515(indoor)  --            N/A        -     example     36E             18                  4(good)                 -95(good)                 1               9`

const exampleNetworks = `Networks
--------
Profile Name  ESSID     Clients  Type      Band         Authentication Method  Key Management  IP Assignment  Status   Zone  Coding   Active  Max IPv4 Users  MBSSID Group Profile
------------  --------  -------  ----      ----         ---------------------  --------------  -------------  ------   ----  ------   ------  --------------  --------------------
secure        Test Lab  0        employee  2.4ghz,5ghz  None                   WPA2-AES        Default VLAN   Enabled  -     Default  Yes     N/A             N/A`

const exampleBSS = `Aruba AP BSS Table
------------------
bss                ess       port  ip         band/ht-mode/bandwidth  ch/EIRP/max-EIRP  type  cur-cl  ap name            in-t(s)  tot-t    flags
---                ---       ----  --         ----------------------  ----------------  ----  ------  -------            -------  -----    -----
02:00:00:00:01:01  Test Lab  ?/?   192.0.2.2  5GHz/HE/80MHz           36E/18.0/31.7     ap    0       02:00:00:00:00:01  0        23m:42s  T
02:00:00:00:01:02  Test Lab  ?/?   192.0.2.2  2.4GHz/HE/20MHz         1/9.0/27.0        ap    0       02:00:00:00:00:01  0        23m:42s  T

Num APs:2
Num Associations:0`

type fixture struct {
	mode, version, aps, networks, bss string
	extra                             map[string]string
	commands                          []string
	closed                            bool
}

func (f *fixture) Command(_ context.Context, _, cmd string) (string, error) {
	f.commands = append(f.commands, cmd)
	switch cmd {
	case "show version":
		return f.version, nil
	case "show swarm mode":
		return "Swarm Mode       :" + f.mode, nil
	case "show aps":
		return f.aps, nil
	case "show network":
		return f.networks, nil
	case "show ap bss-table":
		return f.bss, nil
	default:
		if value, ok := f.extra[cmd]; ok {
			return value, nil
		}
		return "", fmt.Errorf("unexpected native command: %s", cmd)
	}
}
func (f *fixture) Close() { f.closed = true }
func stock(mode string) *fixture {
	return &fixture{mode: mode, version: versionOutput, aps: exampleAPs, networks: exampleNetworks, bss: exampleBSS}
}

func TestOneMemberClusterIsIdentityOnly(t *testing.T) {
	f := stock("Cluster")
	ap, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	id, err := ap.Device(t.Context())
	if err != nil || id.Model != "AP-515" || id.Firmware != "8.13.2.0 LSR (build 95415)" || ap.OperatingMode() != "Cluster" {
		t.Fatalf("identity=%+v mode=%s err=%v", id, ap.OperatingMode(), err)
	}
	caps, err := ap.Capabilities(t.Context())
	if err != nil || caps.WLANs || caps.Radios || caps.WLANWrite || caps.Bands == nil {
		t.Fatalf("capabilities=%+v err=%v", caps, err)
	}
	_, err = ap.WLANs(t.Context())
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "unsupported" || !strings.Contains(failure.Message, "Cluster") || len(f.commands) != 2 {
		t.Fatalf("err=%v commands=%v", err, f.commands)
	}
}

func TestClusterWithPeersDoesNotExposeConfiguration(t *testing.T) {
	f := stock("Cluster")
	conductorRow := strings.Split(exampleAPs, "\n")[5]
	memberRow := strings.NewReplacer("02:00:00:00:00:01", "02:00:00:00:00:02", "192.0.2.2* ", "192.0.2.3  ", "example", "peer-fixture").Replace(conductorRow)
	// A plausible cluster table with a starred conductor and a separate
	// member. Neither row may be selected by the Standalone path.
	f.aps = strings.Replace(exampleAPs, "1 Access Point", "2 Access Points", 1) + "\n" + memberRow
	for _, verified := range []bool{false, true} {
		f.commands = nil
		ap, err := qualify(t.Context(), f, verified)
		if err != nil {
			t.Fatal(err)
		}
		id, err := ap.Device(t.Context())
		if err != nil || id.Hostname != "" || ap.WiredConnection() != nil || ap.SupportsRunningConfig() {
			t.Fatal("cluster exposed a member identity or configuration capability")
		}
		for _, read := range []func(context.Context) (wireless.RunningConfig, error){ap.RunningConfig, ap.RunningConfigWithSecrets, ap.RunningConfigForBackup} {
			cfg, err := read(t.Context())
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != "unsupported" || len(cfg.Radios) != 0 || len(cfg.WLANs) != 0 {
				t.Fatalf("cluster configuration escaped the mode guard: %v", err)
			}
		}
		if !slices.Equal(f.commands, []string{showVersion, showMode}) {
			t.Fatalf("cluster queried configuration or member inventory: %v", f.commands)
		}
		ap.Close()
	}
}

func TestStandaloneLocalRadiosAndWLANs(t *testing.T) {
	ap, err := qualify(t.Context(), stock("Standalone"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	caps, err := ap.Capabilities(t.Context())
	if err != nil || !caps.WLANs || !caps.Radios || !caps.WLANWrite || !caps.ChangeSetWrite || caps.Rotate || caps.PPSK || len(caps.Bands) != 2 {
		t.Fatalf("capabilities=%+v err=%v", caps, err)
	}
	wlans, err := ap.WLANs(t.Context())
	if err != nil || len(wlans) != 1 || wlans[0].SSID != "Test Lab" || wlans[0].Security != wireless.WPA2 || wlans[0].VLAN != nil || len(wlans[0].Instances) != 2 {
		t.Fatalf("wlans=%+v err=%v", wlans, err)
	}
	radios, err := ap.Radios(t.Context())
	if err != nil || len(radios) != 2 || radios[0].ID != "radio0" || radios[0].Band != wireless.Band5GHz || radios[0].Channel == nil || *radios[0].Channel != 36 || radios[0].WidthMHz == nil || *radios[0].WidthMHz != 80 || radios[0].TxPowerDBm != nil {
		t.Fatalf("radios=%+v err=%v", radios, err)
	}
}

func TestRejectUnqualifiedIdentityAndAmbiguousAP(t *testing.T) {
	for _, tc := range []struct{ name, mode, version, inventory string }{
		{"build", "Standalone", strings.Replace(versionOutput, "95415", "95416", 1), exampleAPs},
		{"mode", "Malformatted", versionOutput, exampleAPs},
		{"multiple members", "Standalone", versionOutput, strings.Replace(exampleAPs, "1 Access Point", "2 Access Points", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := stock(tc.mode)
			f.version, f.aps = tc.version, tc.inventory
			if _, err := qualify(t.Context(), f, false); err == nil {
				t.Fatal("an unqualified identity was admitted")
			}
		})
	}
}

func TestRejectForeignOrTruncatedBSS(t *testing.T) {
	for _, raw := range []string{
		strings.Replace(exampleBSS, "02:00:00:00:00:01", "02:00:00:00:00:ff", 1),
		strings.Replace(exampleBSS, "Num APs:2", "Num APs:3", 1),
	} {
		f := stock("Standalone")
		f.bss = raw
		ap, err := qualify(t.Context(), f, false)
		if err == nil {
			if _, err := ap.WLANs(t.Context()); err == nil {
				t.Fatal("unknown or missing BSS was silently accepted")
			}
			ap.Close()
		}
	}
}

func TestModeDriftStopsReadsBeforeNativeInventory(t *testing.T) {
	f := stock("Standalone")
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	f.commands = nil
	f.mode = "Cluster"
	_, err = ap.Radios(t.Context())
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "unsupported" || !strings.Contains(failure.Message, "Cluster") || len(f.commands) != 1 || f.commands[0] != "show swarm mode" {
		t.Fatalf("mode drift err=%v commands=%v", err, f.commands)
	}
}
