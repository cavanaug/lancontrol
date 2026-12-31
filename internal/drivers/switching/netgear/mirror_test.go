package netgear

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS308TMirrorWriteReadsBackEveryDirectionGroup(t *testing.T) {
	for _, tc := range []struct {
		name           string
		apply          bool
		failAt, writes int
		live, lag      bool
		reset          bool
		want           error
	}{
		{name: "plan"},
		{name: "three direction groups", apply: true, writes: 3},
		{name: "second write fails", apply: true, failAt: 2, writes: 2, want: switches.ErrApplyUncertain},
		{name: "live destination", apply: true, live: true, want: switches.ErrConflict},
		{name: "source is a LAG member", apply: true, lag: true, want: switches.ErrConflict},
		{name: "clear session", apply: true, reset: true, writes: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, fixture := openVLANBatchFixture(t, t.Context())
			fixture.mu.Lock()
			fixture.loopQuiescent, fixture.lagMember, fixture.mirrorFailAt = !tc.live, tc.lag, tc.failAt
			fixture.mirrorReset = tc.reset
			if tc.reset {
				fixture.mirrorSession = switches.MirrorSession{Enabled: true, DestinationPort: "g8", RXSourcePorts: []string{"g7"}, TXSourcePorts: []string{"g5"}}
			}
			fixture.mu.Unlock()
			if conn.MirroringWrite == nil {
				t.Fatal("exact GS308T did not bind mirroring writes")
			}
			rx, tx := []string{"g7", "g6"}, []string{"g7", "g5"}
			intent := switches.MirrorIntent{ID: 1, Enabled: new(true), DestinationPort: new("g8"), RXSourcePorts: &rx, TXSourcePorts: &tx}
			if tc.reset {
				intent = switches.MirrorIntent{ID: 1, Enabled: new(false)}
			}
			result, err := conn.MirroringWrite.SetPortMirroring(t.Context(), intent, tc.apply)
			if err == nil && tc.apply {
				again, repeatErr := conn.MirroringWrite.SetPortMirroring(t.Context(), intent, true)
				if repeatErr != nil || again.Changed {
					t.Fatalf("apply of running state: %+v, %v", again, repeatErr)
				}
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if !errors.Is(err, tc.want) || len(fixture.posts) != tc.writes || (err == nil && !result.Changed) {
				t.Fatalf("mirror result %+v, %v; writes %v", result, err, fixture.posts)
			}
		})
	}
}

func TestGS308TVerifiedOnlyOmitsMirrorWriter(t *testing.T) {
	conn, _ := openVLANBatchFixture(t, webmgmt.WithVerifiedOnly(t.Context()))
	if conn.MirroringRead == nil || conn.MirroringWrite != nil {
		t.Fatal("verified-only must retain reads and omit fixture-qualified mirror writes")
	}
}

func TestGS308TMirroring(t *testing.T) {
	for _, malformed := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/cgi/get.cgi" || r.URL.Query().Get("cmd") != "mirror_port" {
				t.Errorf("unexpected mirror request: %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, `{"data":{"sessionMode":1,"dstPort":"g8","ports":[`)
			for i := range 17 {
				if i != 0 {
					io.WriteString(w, ",")
				}
				direction := map[int]int{0: 1, 1: 2, 2: 3, 16: 2}[i]
				if malformed && i == 7 {
					direction = 3
				}
				fmt.Fprintf(w, `{"mirrorDirect":%d,"mirrorStatus":""}`, direction)
			}
			io.WriteString(w, `]}}`)
		}))
		t.Cleanup(server.Close)
		origin, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		d := &device{origin: origin, client: server.Client(), profile: profiles[0],
			portLabels: []string{"g1", "g2", "g3", "g4", "g5", "g6", "g7", "g8", "l1", "l2", "l3", "l4", "l5", "l6", "l7", "l8"}}
		d.profile.identity.Boot = "1.0.0.1"
		got, err := d.PortMirroring(t.Context())
		want := []switches.MirrorSession{{ID: 1, Enabled: true, DestinationPort: "g8",
			RXSourcePorts: []string{"g1", "g2", "CPU"}, TXSourcePorts: []string{"g1", "g3"}}}
		if malformed {
			if err == nil || got != nil {
				t.Fatalf("destination-as-source returned %+v, %v", got, err)
			}
		} else if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("mirror sessions = %+v, %v; want %+v", got, err, want)
		}
	}
}
