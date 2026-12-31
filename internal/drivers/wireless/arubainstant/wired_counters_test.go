package arubainstant

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func instantCounterFixture(id, link, hardware, mac, speed, duplex string) string {
	return id + " is up, line protocol is " + link + "\n" +
		"Hardware is " + hardware + ", address is " + mac + "\n" +
		"Speed " + speed + ", duplex " + duplex + `
Received packets                 97
Received bytes                   4120
Receive dropped                  3
Receive errors                   1
Receive missed errors            4
Receive overrun errors           5
Receive frame errors             6
Receive CRC errors               7
Receive length errors            8
Transmitted packets              33
Transmitted bytes                810
Transmitted dropped              9
Transmission errors              2
Lost carrier                     11
CRC/FCS errors                   12
Collision errors                 13
Runts errors                     14
Giants errors                    15`
}

var instantE0Counters = instantCounterFixture("eth0", "up", "2.5 Gigabit Ethernet", "02:00:00:00:00:10", "2500Mb/s", "full")

// The native counter report uses the same hardware address on both jacks.
var instantE1Counters = instantCounterFixture("eth1", "down", "Gigabit Ethernet", "02:00:00:00:00:10", "unknown", "half")

func TestAP515ReadsVerifiedEthernetCounters(t *testing.T) {
	f := stock("Standalone")
	f.extra = map[string]string{"show interface counters": instantE1Counters + "\n" + instantE0Counters}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ap.Close()
	wired := ap.WiredConnection()
	if wired == nil || wired.Counters == nil || wired.TrafficCounters == nil || !wired.CounterDiscards {
		t.Fatal("qualified Ethernet counters not bound")
	}
	want := []switches.PortCounters{
		{Port: "eth0", Link: "up", RXGood: 97, TXGood: 33, RXBad: 1, TXBad: 2},
		{Port: "eth1", Link: "down", RXGood: 97, TXGood: 33, RXBad: 1, TXBad: 2},
	}
	for i := range want {
		want[i].Traffic = &switches.TrafficCounters{
			In:  switches.TrafficDirection{Octets: new(uint32(4120)), Errors: new(uint32(1)), Discards: new(uint32(3))},
			Out: switches.TrafficDirection{Octets: new(uint32(810)), Errors: new(uint32(2)), Discards: new(uint32(9))},
		}
	}
	for _, read := range []switches.CounterReader{wired.Counters, wired.TrafficCounters} {
		got, err := read.PortCounters(t.Context())
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Ethernet counters=%+v, %v", got, err)
		}
	}
	f.mode = "Cluster"
	if rows, err := wired.Counters.PortCounters(t.Context()); err == nil || rows != nil || f.commands[len(f.commands)-1] != "show swarm mode" {
		t.Fatalf("read Ethernet counters after mode drift: %+v, %v", rows, err)
	}
}

func TestAP515RejectsIncompleteEthernetCounters(t *testing.T) {
	for name, bad := range map[string]string{
		"missing port":    instantE0Counters,
		"duplicate port":  instantE0Counters + "\n" + instantE0Counters,
		"USB":             instantE0Counters + "\n" + strings.Replace(instantE1Counters, "eth1", "eth2", 1),
		"missing field":   instantE0Counters + "\n" + instantE1Counters[:strings.LastIndex(instantE1Counters, "\n")],
		"duplicate field": instantE0Counters + "\n" + strings.Replace(instantE1Counters, "Receive errors", "Receive dropped", 1),
		"invalid value":   instantE0Counters + "\n" + strings.Replace(instantE1Counters, "810", "18446744073709551616", 1),
		"wrong media":     instantE0Counters + "\n" + strings.Replace(instantE1Counters, "Gigabit Ethernet", "USB", 1),
	} {
		t.Run(name, func(t *testing.T) {
			f := stock("Standalone")
			f.extra = map[string]string{"show interface counters": bad}
			ap, err := qualify(t.Context(), f, true)
			if err != nil {
				t.Fatal(err)
			}
			defer ap.Close()
			wired := ap.WiredConnection()
			if wired == nil || wired.Counters == nil {
				t.Fatal("qualified Ethernet counters not bound")
			}
			if rows, err := wired.Counters.PortCounters(t.Context()); err == nil || rows != nil {
				t.Fatalf("accepted incomplete counters: %+v, %v", rows, err)
			}
		})
	}
}
