package tplinkjetstream

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestReplayMirrorOptionalRead(t *testing.T) {
	dir, _ := copySampleFixture(t)
	original, err := OpenFixture(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	original.Close()
	if original.MirroringRead != nil {
		t.Fatal("capture without mirror table should not expose a reader")
	}
	body := `{"success":true,"errorcode":-1,"timeout":false,"data":[
		{"session_num":1,"key":1,"destination":"","ingress_only":"","egress_only":"","both":""},
		{"session_num":2,"key":2,"destination":"1/0/8","ingress_only":"1/0/1-2","egress_only":"1/0/5","both":"1/0/3"}
	]}`
	if err := os.WriteFile(filepath.Join(dir, "mirrorInfo.json"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	conn, err := OpenFixture(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.MirroringRead == nil || conn.MirroringWrite != nil || conn.CableTest != nil {
		t.Fatal("expected a replay mirror reader and no test or mutation")
	}
	want := switches.MirrorSession{ID: 2, Enabled: true, DestinationPort: "1/0/8",
		RXSourcePorts: []string{"1/0/1", "1/0/2", "1/0/3"}, TXSourcePorts: []string{"1/0/3", "1/0/5"}}
	got, err := conn.MirroringRead.PortMirroring(t.Context())
	if err != nil || len(got) != 2 || got[0].Enabled || !got[1].Equal(want) {
		t.Fatalf("mirror state = %+v, %v", got, err)
	}
	got[1].RXSourcePorts[0] = "changed"
	got, err = conn.MirroringRead.PortMirroring(t.Context())
	if err != nil || !got[1].Equal(want) {
		t.Fatalf("mirror read unexpectedly shared replay state: %+v, %v", got, err)
	}
	conn.Close()
	if _, err := conn.MirroringRead.PortMirroring(t.Context()); !errors.Is(err, switches.ErrSessionExpired) {
		t.Fatalf("mirror read after close = %v", err)
	}
}

func TestReplayMirrorRejectsInvalidCapture(t *testing.T) {
	for _, test := range []struct{ name, row string }{
		{"missing direction", `{"session_num":1,"key":1,"destination":"","ingress_only":"","egress_only":""}`},
		{"unknown physical port", `{"session_num":1,"key":1,"destination":"1/0/9","ingress_only":"","egress_only":"","both":""}`},
		{"ambiguous directions", `{"session_num":1,"key":1,"destination":"1/0/8","ingress_only":"1/0/1","egress_only":"","both":"1/0/1"}`},
		{"source without destination", `{"session_num":1,"key":1,"destination":"","ingress_only":"","egress_only":"","both":"1/0/1"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, _ := copySampleFixture(t)
			body := `{"success":true,"errorcode":-1,"timeout":false,"data":[` + test.row + `]}`
			if err := os.WriteFile(filepath.Join(dir, "mirrorInfo.json"), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if conn, err := OpenFixture(t.Context(), dir); err == nil {
				conn.Close()
				t.Fatal("invalid mirror capture opened successfully")
			}
		})
	}
}
