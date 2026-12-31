package tplink

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestSG108ECableTriggerThenReadView(t *testing.T) {
	var starts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case cablePage:
			if starts.Load() == 0 {
				io.WriteString(w, `<script>var maxPort=8; var cablestate=[-1,-1,-1,-1,-1,-1,-1,-1]; var cablelength=[-1,-1,-1,-1,-1,-1,-1,-1];</script>`)
				return
			}
			io.WriteString(w, `<script>var maxPort=8; var cablestate=[-1,-1,1,-1,-1,-1,-1,-1]; var cablelength=[-1,-1,7,-1,-1,-1,-1,-1];</script>`)
		case "/LoopPreventionRpm.htm":
			io.WriteString(w, `<script>var lpEn=0;</script>`)
		case portPath:
			io.WriteString(w, `<script>var all_info={state:[1,1,1,1,1,1,1,1,0,0],spd_cfg:[6,6,6,6,6,6,6,6,0,0],
spd_act:[6,0,0,0,0,0,0,0,0,0],fc_cfg:[0,0,0,0,0,0,0,0,0,0],fc_act:[0,0,0,0,0,0,0,0,0,0],
trunk_info:[0,0,0,0,0,0,0,0,0,0]};</script>`)
		case "/cable_diag_get.cgi":
			starts.Add(1)
			if r.Method != "GET" || r.URL.Query().Encode() != "Apply=Apply&chk_3=3" {
				t.Errorf("unexpected cable trigger: %s %s", r.Method, r.URL)
			}
			io.WriteString(w, `<script>var delayTime=0; function tick(){document.location.href="/CableDiagRpm.htm"}</script>`)
		default:
			t.Errorf("unexpected cable test request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	origin, _ := url.Parse(server.URL)
	d := &device{origin: origin, client: server.Client()}
	if _, err := d.runCableTest(t.Context(), "1", 0); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("accepted active cable: %v", err)
	}
	got, err := d.runCableTest(t.Context(), "3", 2)
	if err != nil || starts.Load() != 1 || got.Port != "3" || got.Status != "normal" || got.LengthMeters == nil || *got.LengthMeters != 7 {
		t.Fatalf("cable test = %+v, %v; starts %d", got, err, starts.Load())
	}
}

func TestSG108ECableResultUsesSelectedRow(t *testing.T) {
	page := []byte(`<script>var maxPort=8; var cablestate=[1,-1,3,-1,-1,-1,-1,-1];
var cablelength=[5,-1,0,-1,-1,-1,-1,-1];</script>`)
	got, err := parseCablePage(page, 2)
	if err != nil || got.Port != "3" || got.Status != "short" || got.FaultMeters == nil || *got.FaultMeters != 0 {
		t.Fatalf("result = %+v, %v", got, err)
	}
}
