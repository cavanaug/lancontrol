package netgearhtml

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS324TReadKeepAlive(t *testing.T) {
	for _, tc := range []struct {
		name, mode, recovery string
		malformed            bool
	}{
		{name: "disabled without port rows", mode: "Disable", recovery: "0"},
		{name: "enabled", mode: "Enable", recovery: "120"},
		{name: "unknown admin mode", mode: "On", recovery: "0", malformed: true},
		{name: "invalid disable timer", mode: "Enable", recovery: "604801", malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var base rebootFixture
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/KeepAlive.html" {
					base.serve(t, w, r)
					return
				}
				if _, err := r.Cookie("SID"); err != nil || r.Method != http.MethodGet {
					t.Error("KeepAlive did not use an authenticated GET")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprintf(w, `<form method="post" action="/KeepAlive.html/a0"></form>
<form method="post" action="/KeepAlive.html/a1">
<input type="hidden" name="v_1_1_1" value="%s"><input type="hidden" name="v_1_2_1" value="5">
<input type="hidden" name="v_1_3_1" value="1"><input type="hidden" name="v_1_4_1" value="%s">
<input type="hidden" name="v_g_3_2_2" value=""><input type="hidden" name="v_g_3_2_7" value="">
</form>`, tc.mode, tc.recovery)
			}))
			t.Cleanup(server.Close)
			conn, err := Connect(t.Context(), server.URL, true, func(bool) (string, string, error) {
				return "", "fixture-password", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			if conn.Loop == nil || conn.LoopConfigRead == nil {
				t.Fatal("expected KeepAlive reads")
			}
			config, configErr := conn.LoopConfigRead.LoopDetectionConfig(t.Context())
			status, statusErr := conn.Loop.LoopProtection(t.Context())
			if tc.malformed {
				if configErr == nil || statusErr == nil {
					t.Fatalf("malformed KeepAlive page accepted: %+v, %+v", config, status)
				}
				return
			}
			enabled := tc.mode == "Enable"
			wantMode := "Disabled"
			if enabled {
				wantMode = "Enabled"
			}
			if configErr != nil || statusErr != nil || config.Enabled != enabled || status.Mode != wantMode ||
				status.Interval != "5" || status.Recovery != tc.recovery || status.Ports != nil {
				t.Fatalf("loop state = %+v, %+v; errors: %v, %v", config, status, configErr, statusErr)
			}
		})
	}
}

func TestGS324TGlobalKeepAlivePreservesPortPolicyAndTimers(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		apply, stale, fault, ignore, noOp bool
		writes                            int
		want                              error
	}{
		{name: "plan"},
		{name: "apply", apply: true, writes: 1},
		{name: "no-op", apply: true, noOp: true},
		{name: "stale", apply: true, stale: true, want: switches.ErrConflict},
		{name: "port detects loop", apply: true, fault: true, want: switches.ErrConflict},
		{name: "unchanged readback", apply: true, ignore: true, writes: 1, want: switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := isolatedCapabilityFixture("KeepAlive")
			var writes atomic.Int32
			var enabled atomic.Bool
			enabled.Store(tc.noOp)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/KeepAlive.html/a1":
					writes.Add(1)
					if err := r.ParseForm(); err != nil || r.PostForm.Get("v_1_1_1") != "Enable" ||
						r.PostForm.Get("v_1_2_1") != "5" || r.PostForm.Get("v_1_3_1") != "2" ||
						r.PostForm.Get("v_1_4_1") != "120" || r.PostForm.Get("v_5_1_4") != "Apply" ||
						r.PostForm.Get("submit_flag") != "8" || r.PostForm.Get("gecb_3_2") != "" {
						t.Errorf("invalid global Keep Alive Apply form: %v", r.PostForm)
					}
					if !tc.ignore {
						enabled.Store(true)
					}
					fallthrough
				case "/KeepAlive.html":
					keepAliveFixturePage(w, enabled.Load(), tc.fault)
				case statusPath:
					capabilityPortStatusFixture(w, false)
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
			if conn.LoopConfigWrite == nil || conn.LoopPortsRead == nil {
				t.Fatal("exact GS324T did not bind Keep Alive global writes and per-port reads")
			}
			ports, err := conn.LoopPortsRead.LoopDetectionPorts(t.Context())
			if err != nil || len(ports) != 26 || ports[25].Port != "g26" || ports[25].Status != "Disabled" {
				t.Fatalf("Keep Alive port status = %+v, %v", ports, err)
			}
			intent := switches.LoopDetectionIntent{Enabled: new(true)}
			if tc.stale {
				intent.Expected = &switches.LoopDetectionConfig{Enabled: true}
			}
			result, err := conn.LoopConfigWrite.MutateLoopDetection(t.Context(), intent, tc.apply)
			if !errors.Is(err, tc.want) || writes.Load() != int32(tc.writes) || (err == nil && result.Changed == tc.noOp) {
				t.Fatalf("result %+v, %v; writes = %d", result, err, writes.Load())
			}
		})
	}
}

func isolatedCapabilityFixture(resource string) *rebootFixture {
	return &rebootFixture{beforeSerial: fmt.Sprintf("GS324T%s%d", resource, os.Getpid())}
}

func TestGS324TVerifiedOnlyOmitsKeepAliveWriter(t *testing.T) {
	conn := (&rebootFixture{}).connect(t, webmgmt.WithVerifiedOnly(t.Context()))
	if conn.LoopConfigRead == nil || conn.LoopPortsRead == nil || conn.LoopConfigWrite != nil {
		t.Fatal("verified-only must retain Keep Alive reads and omit fixture-qualified writes")
	}
}

func keepAliveFixturePage(w io.Writer, enabled, fault bool) {
	capabilityFormStart(w, "KeepAlive.html")
	mode := "Disable"
	if enabled {
		mode = "Enable"
	}
	fmt.Fprintf(w, `<input type=hidden name=v_1_1_1 value=%q><input type=hidden name=v_1_2_1 value=5>
<input type=hidden name=v_1_3_1 value=2><input type=hidden name=v_1_4_1 value=120>
<input type=hidden name=v_5_1_4 value=Apply><input type=hidden name=v_3_1_1 value=1>
<input type=hidden name=v_3_3_1 value=1><input type=hidden name=v_3_1_2 value="^Physical$">
<input type=hidden name=v_3_3_2 value="^Physical$"><input type=hidden name=v_g_3_2_10 value="">
<table><tr><td class=def_TH id=3_2_1>Port</td></tr>`, mode)
	for i := range 26 {
		detected := "No"
		if i == 0 && fault {
			detected = "Yes"
		}
		prefix := "1." + strconv.Itoa(i) + ".26."
		fmt.Fprint(w, `<tr id="3_2">`)
		for column, value := range []string{fmt.Sprintf("g%d", i+1), "Disable", detected, "0", "", "Disable", "Enable"} {
			fmt.Fprintf(w, `<td id="3_2_%d"><input type=hidden name="%sv_3_2_%d" value=%q>%s</td>`, column+1, prefix, column+1, value, value)
		}
		fmt.Fprint(w, "</tr>")
	}
	fmt.Fprint(w, "</table></form>")
}

func capabilityFormStart(w io.Writer, page string) {
	fmt.Fprintf(w, `<form method=post action="/%[1]s/a1"><input type=hidden name=CSRFToken value=fixture-token>
<input type=hidden name=submit_flag value=0><input type=hidden name=err_flag value=0>
<input type=hidden name=err_msg value=""><input type=hidden name=submit_target value=%[1]s>
<input type=hidden name=clazz_information value=%[1]s>`, page)
}

func capabilityPortStatusFixture(w io.Writer, live bool) {
	capabilityPortStatusWithRoles(w, live, nil)
}

func capabilityPortStatusWithRoles(w io.Writer, live bool, roles map[int]string) {
	fmt.Fprint(w, `<table id=tbl1><tr><td id=1_2_1>Port</td></tr>`)
	link := "Link Down"
	if live {
		link = "Link Up"
	}
	for i := 1; i <= 26; i++ {
		kind := roles[i]
		if kind == "" {
			kind = "Normal"
		}
		fmt.Fprint(w, "<tr>")
		for column, value := range map[int]string{1: fmt.Sprintf("g%d", i), 2: "", 4: kind, 6: "Enable", 17: "Auto",
			18: "Auto", 9: "Unknown", 10: link, 20: "Disable"} {
			fmt.Fprintf(w, `<td id="1_2_%d"><input type=hidden value=%q></td>`, column, value)
		}
		fmt.Fprint(w, "</tr>")
	}
	fmt.Fprint(w, "</table>")
}

func capabilityLAGFixture(w io.Writer, r *http.Request) {
	if r.URL.Path == lagMembersPath {
		fmt.Fprintf(w, `<form><select aid=lag name=lag><option selected>LAG %s</option></select>
<input type=hidden id=hiddenPortMem name=hiddenPortMem value=""></form>`, r.URL.Query().Get("p"))
		return
	}
	fmt.Fprint(w, `<table id=tbl1 aid=1_1><tr><th id=1_1_3>LAG ID</th></tr>`)
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(w, `<tr><td id=1_1_3><input type=hidden value="l%d"></td>
<td id=1_1_9><input type=hidden value="Static"></td><td id=1_1_10><input type=hidden value=""></td></tr>`, i)
	}
	fmt.Fprint(w, "</table>")
}
