package netgearhtml

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestSyslogReadsServerLogXUI(t *testing.T) {
	const native = `<form method="post" action="/syslogConfiguration.html/a0"></form>
<form method="post" action="/syslogConfiguration.html/a1">
<input type="hidden" name="v_1_1_1" value="Enable">
<input type="hidden" name="v_1_2_1" value="514">
<input type="hidden" name="v_g_2_1_1" value="">
<input type="checkbox" name="gecb_2_1">
<input type="checkbox" name="1.0.1.gecb_2_1">
<input type="hidden" name="1.0.1.v_2_1_6" value="1">
<input type="hidden" name="1.0.1.v_2_1_7" value="IPv4">
<input type="hidden" name="1.0.1.v_2_1_1" value="192.0.2.10">
<input type="hidden" name="1.0.1.v_2_1_2" value="Active">
<input type="hidden" name="1.0.1.v_2_1_3" value="5140">
<input type="hidden" name="1.0.1.v_2_1_4" value="Notice">
<input type="hidden" name="1.0.1.v_2_1_5" value="">
</form>`
	for _, tc := range []struct {
		name, from, to string
	}{
		{"checkbox absent", `<input type="checkbox" name="1.0.1.gecb_2_1">`, ""},
		{"checkbox mismatched", `name="1.0.1.gecb_2_1"`, `name="1.0.2.gecb_2_1"`},
		{"checkbox duplicated", `<input type="checkbox" name="1.0.1.gecb_2_1">`, `<input type="checkbox" name="1.0.1.gecb_2_1"><input type="checkbox" name="1.0.1.gecb_2_1">`},
		{"hidden field absent", `<input type="hidden" name="1.0.1.v_2_1_3" value="5140">`, ""},
		{"hidden field duplicated", `<input type="hidden" name="1.0.1.v_2_1_3" value="5140">`, `<input type="hidden" name="1.0.1.v_2_1_3" value="5140"><input type="hidden" name="1.0.1.v_2_1_3" value="5140">`},
		{"orphaned row metadata", `<input type="checkbox" name="gecb_2_1">`, `<input type="checkbox" name="gecb_2_1"><input type="hidden" name="1.0.2.v_2_1_6" value="2">`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(native, tc.from, tc.to, 1)
			doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decodeSyslogForm(doc.Find(`form[action="/syslogConfiguration.html/a1"]`)); err == nil {
				t.Fatal("accepted inconsistent Server Log table")
			}
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/syslogConfiguration.html" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, native)
	}))
	t.Cleanup(srv.Close)
	origin, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	d := &device{origin: origin, client: srv.Client()}
	got, err := d.Syslog(t.Context())
	if err != nil || got.Enabled == nil || !*got.Enabled || len(got.Destinations) != 1 {
		t.Fatalf("syslog: %+v, %v", got, err)
	}
	row := got.Destinations[0]
	if row.Host != "192.0.2.10" || row.Port != 5140 || row.Transport != "udp" ||
		row.Severity == nil || *row.Severity != 5 || row.Enabled != nil {
		t.Fatalf("collector = %+v; want remote port 5140 and Notice; active is not a configured enable flag", row)
	}
}

func TestSyslogWriteUsesStockXUIAndVerifiesDestination(t *testing.T) {
	const page = "/syslogConfiguration.html"
	const header = `<form method="post" action="/syslogConfiguration.html/a1">
<input type="hidden" name="CSRFToken" value="fixture-token">
<input type="hidden" name="submit_flag" value="0">
<input type="hidden" name="submit_target" value="syslogConfiguration.html">
<input type="hidden" name="err_flag" value="0">
<input type="hidden" name="err_msg" value="">
<input type="hidden" name="clazz_information" value="syslogConfiguration.html">
<input type="hidden" name="v_1_1_1" value="Enable">
<input type="hidden" name="v_1_2_1" value="514">
<input type="checkbox" name="gecb_2_1">
<input type="hidden" name="v_g_2_1_7" value="">
<input type="hidden" name="v_g_2_1_1" value="">
<input type="hidden" name="v_g_2_1_3" value="">
<input type="hidden" name="v_g_2_1_4" value="">
<input type="hidden" name="v_g_2_1_5" value="">
<input type="hidden" name="v_4_1_1" value="Add">
<input type="hidden" name="v_4_3_1" value="Delete">`
	const rowControl = `<input type="checkbox" name="1.0.1.gecb_2_1">`
	const row = `<input type="hidden" name="1.0.1.v_2_1_7" value="IPv4">
<input type="hidden" name="1.0.1.v_2_1_1" value="192.0.2.10">
<input type="hidden" name="1.0.1.v_2_1_2" value="Active">
<input type="hidden" name="1.0.1.v_2_1_3" value="5140">
<input type="hidden" name="1.0.1.v_2_1_4" value="Alert">
<input type="hidden" name="1.0.1.v_2_1_5" value="">
<input type="hidden" name="1.0.1.v_2_1_6" value="1">`
	const identityRow = `<tr><td>Model Name</td><td>Boot Version</td><td>Software Version</td></tr><tr><td>GS324T</td><td>B1.0.0.5</td><td>1.0.0.43</td></tr>`
	for _, tc := range []struct {
		name             string
		ignoreChanges    bool
		keepHiddenOnDrop bool
		lockedIdentity   string
	}{
		{name: "create and delete"},
		{name: "write acknowledgment without readback", ignoreChanges: true},
		{name: "delete acknowledgment with hidden destination remaining", keepHiddenOnDrop: true},
		{name: "bootloader changed under apply lock", lockedIdentity: strings.Replace(identityRow, "B1.0.0.5", "B1.0.0.6", 1)},
		{name: "bootloader absent under apply lock", lockedIdentity: strings.Replace(strings.Replace(identityRow, "<td>Boot Version</td>", "", 1), "<td>B1.0.0.5</td>", "", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var populated atomic.Bool
			var writes atomic.Int32
			var identityReads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + identityPath:
					deviceRow := identityRow
					if identityReads.Add(1) == 3 && tc.lockedIdentity != "" {
						deviceRow = tc.lockedIdentity
					}
					fmt.Fprint(w, `<table><tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">GS324TSYSLOG</td></tr>`, deviceRow, `</table>`)
				case "GET " + page:
					fmt.Fprint(w, header)
					if populated.Load() {
						if !tc.keepHiddenOnDrop || writes.Load() < 2 {
							fmt.Fprint(w, rowControl)
						}
						fmt.Fprint(w, row)
					}
					fmt.Fprint(w, "</form>")
				case "POST " + page + "/a1":
					writes.Add(1)
					if err := r.ParseForm(); err != nil {
						t.Error(err)
					}
					want := url.Values{"CSRFToken": {"fixture-token"}, "submit_flag": {"8"}, "submit_target": {"syslogConfiguration.html"},
						"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {"syslogConfiguration.html"}}
					if !populated.Load() {
						want["v_g_2_1_7"] = []string{"IPv4", "IPv4"}
						want["v_g_2_1_1"] = []string{"192.0.2.10", "192.0.2.10"}
						want["v_g_2_1_3"] = []string{"5140", "5140"}
						want["v_g_2_1_4"] = []string{"Alert", "Alert"}
						want.Set("v_g_2_1_5", "Add")
						want.Set("v_4_1_1", "Add")
					} else {
						want.Set("1.0.1.gecb_2_1", "on")
						want.Set("1.0.1.v_2_1_7", "IPv4")
						want.Set("1.0.1.v_2_1_1", "192.0.2.10")
						want.Set("1.0.1.v_2_1_3", "5140")
						want.Set("1.0.1.v_2_1_4", "Alert")
						want.Set("1.0.1.v_2_1_5", "Delete")
						want.Set("v_4_3_1", "Delete")
					}
					if !reflect.DeepEqual(r.PostForm, want) {
						t.Errorf("native post = %v, want %v", r.PostForm, want)
					}
					if !tc.ignoreChanges && !(tc.keepHiddenOnDrop && populated.Load()) {
						populated.Store(!populated.Load())
					}
					fmt.Fprint(w, header, "</form>")
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			origin, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			d := &device{origin: origin, client: srv.Client(), identity: gs324t}
			d.identity.Boot = "B1.0.0.5"
			request := switches.Mutation{Resource: "syslog", Action: "create", Syslog: &switches.SyslogIntent{Host: "192.0.2.10", Port: new(5140)}}
			ctx := t.Context()
			var policy switches.VerificationRequired
			if _, err := d.Mutate(webmgmt.WithVerifiedOnly(ctx), request, false); !errors.As(err, &policy) {
				t.Errorf("expected explicit verified-only request denial, got %v", err)
			}
			d.verifiedOnly = true
			if _, err := d.Mutate(ctx, request, true); !errors.As(err, &policy) {
				t.Errorf("expected explicit verified-only connection denial, got %v", err)
			}
			d.verifiedOnly = false
			if reads, posts := identityReads.Load(), writes.Load(); reads != 0 || posts != 0 {
				t.Fatalf("denied syslog operation reached native guard or writer: %d identity reads, %d writes", reads, posts)
			}
			if result, err := d.Mutate(ctx, request, false); err != nil || !result.Changed || writes.Load() != 0 {
				t.Fatalf("preview: %+v, %v, %d writes", result, err, writes.Load())
			}
			_, err = d.Mutate(ctx, request, true)
			if tc.lockedIdentity != "" {
				if !errors.Is(err, switches.ErrConflict) || writes.Load() != 0 || identityReads.Load() != 3 {
					t.Fatalf("fresh boot guard: %v, %d writes, %d identity reads", err, writes.Load(), identityReads.Load())
				}
				return
			}
			if tc.ignoreChanges {
				if !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("expected uncertainty, got %v", err)
				}
				return
			} else if err != nil || writes.Load() != 1 {
				t.Fatalf("create: %v, %d writes", err, writes.Load())
			}
			if _, err := d.Mutate(ctx, request, true); err != nil || writes.Load() != 1 {
				t.Fatalf("same host and port: %v, %d writes", err, writes.Load())
			}
			request.Action, request.Syslog.Port = "delete", nil
			result, err := d.Mutate(ctx, request, true)
			if tc.keepHiddenOnDrop {
				if !errors.Is(err, switches.ErrApplyUncertain) || writes.Load() != 2 {
					t.Fatalf("delete with hidden fields still present: %+v, %v, %d writes", result, err, writes.Load())
				}
			} else if err != nil || !result.Changed || writes.Load() != 2 || populated.Load() {
				t.Fatalf("delete: %+v, %v, %d writes", result, err, writes.Load())
			}
		})
	}
}
