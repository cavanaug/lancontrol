package netgearhtml

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS324TVerifiedOnlyKeepsSyslogAndMirrorReads(t *testing.T) {
	conn := (&rebootFixture{}).connect(t, webmgmt.WithVerifiedOnly(t.Context()))
	if conn.CableTest != nil || conn.MirroringWrite != nil || conn.SyslogWrite != nil ||
		conn.MirroringRead == nil || conn.SyslogRead == nil {
		t.Fatal("verified-only must keep known reads and omit fixture-qualified cable, mirror and syslog writes")
	}
}

func TestGS324TCableApplyUsesOnlySelectedCopperRow(t *testing.T) {
	for _, tc := range []struct {
		name, port       string
		live, wrong, old bool
		writes           int
		want             error
	}{
		{name: "selected copper with native meter suffix", port: "g6", writes: 1},
		{name: "active link", port: "g6", live: true, want: switches.ErrConflict},
		{name: "preserve earlier result", port: "g6", old: true, want: switches.ErrConflict},
		{name: "SFP unsupported", port: "g25", want: switches.ErrUnsupported},
		{name: "another port changed", port: "g6", wrong: true, writes: 1, want: switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := isolatedCapabilityFixture("Cable")
			var writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/cableTest.html/a1":
					writes.Add(1)
					want := url.Values{
						"CSRFToken": {"fixture-token"}, "submit_flag": {"8"}, "submit_target": {"cableTest.html"},
						"clazz_information": {"cableTest.html"}, "err_flag": {"0"}, "err_msg": {""},
						"v_1_5_1": {"TRUE"}, "v_1_3_2_extn": {"1"}, "v_1_3_2": {"1"}, "v_1_3_3": {"^Physical$"},
						"inputBox_interface_1_3_1": {""}, "v_1_4_2_extn": {"1"}, "v_1_4_2": {"1"},
						"inputBox_interface_1_4_1": {""}, "v_2_1_2": {"Apply"},
						"1.5.26.necb_1_1": {"on"}, "1.5.26.v_1_1_1": {"g6"}, "1.5.26.v_1_1_2": {"Untested"},
						"1.5.26.v_1_1_3": {""}, "1.5.26.v_1_1_4": {""}, "1.5.26.v_1_1_5": {"FALSE"},
					}
					if err := r.ParseForm(); err != nil || !reflect.DeepEqual(r.PostForm, want) {
						t.Errorf("invalid cable trigger: %v", r.PostForm)
					}
					cableFixturePage(w, 0)
				case "/cableTest.html":
					result := 0
					if tc.old || writes.Load() > 0 && tc.wrong {
						result = 2
					} else if writes.Load() > 0 {
						result = 6
					}
					cableFixturePage(w, result)
				case "/KeepAlive.html":
					keepAliveFixturePage(w, false, false)
				case statusPath:
					capabilityPortStatusFixture(w, tc.live)
				case lagConfigurationPath, lagMembersPath:
					capabilityLAGFixture(w, r)
				default:
					base.serve(t, w, r)
				}
			}))
			t.Cleanup(server.Close)
			conn, err := Connect(t.Context(), server.URL, true, func(bool) (string, string, error) { return "", "fixture-password", nil })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			if conn.CableTest == nil {
				t.Fatal("exact GS324T did not bind cable diagnostics")
			}
			result, err := conn.CableTest.CableTest(t.Context(), tc.port)
			if !errors.Is(err, tc.want) || writes.Load() != int32(tc.writes) {
				t.Fatalf("cable result %+v, %v; writes = %d", result, err, writes.Load())
			}
			if err == nil && (result.Port != "g6" || result.Status != "open" || result.FaultMeters == nil || *result.FaultMeters != 31) {
				t.Fatalf("incorrect selected-port result: %+v", result)
			}
		})
	}
}

func cableFixturePage(w io.Writer, result int) {
	capabilityFormStart(w, "cableTest.html")
	fmt.Fprint(w, `<input type=hidden name=v_1_5_1 value=""><input type=hidden name=v_1_3_2 value=1>
<input type=hidden name=v_1_4_2 value=1><input type=hidden name=v_1_3_3 value="^Physical$">
<input type=hidden name=v_2_1_2 value=Apply><table id=tbl1><tr><td id=1_1_1>Port</td></tr>`)
	for i := range 26 {
		state, fault := "Untested", ""
		if i >= 24 {
			state = "Invalid cable type"
		} else if i+1 == result {
			state, fault = "Open", "31m"
		}
		prefix := fmt.Sprintf("1.%d.26.", i)
		fmt.Fprintf(w, `<tr id=1_1><td><input type=checkbox name="%snecb_1_1" xnc=""></td>`, prefix)
		for col, value := range []string{fmt.Sprintf("g%d", i+1), state, "", fault, ""} {
			fmt.Fprintf(w, `<td id="1_1_%d"><input type=hidden name="%sv_1_1_%d" value=%q>%s</td>`, col+1, prefix, col+1, value, value)
		}
		fmt.Fprint(w, "</tr>")
	}
	fmt.Fprint(w, "</table></form>")
}
