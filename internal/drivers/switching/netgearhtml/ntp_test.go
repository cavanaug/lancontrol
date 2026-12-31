package netgearhtml

import (
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestDecodeNTP(t *testing.T) {
	global, err := goquery.NewDocumentFromReader(strings.NewReader(`<form method="post" action="/sntpGlobalConfiguration.html/a1">
<input type="hidden" name="v_5_1_1" value="Sntp">
<input type="hidden" name="v_1_1_1" value="Unicast">
<input type="hidden" name="v_1_3_1" value="6">
<input type="hidden" name="v_4_3_1" value="Dec 21 09:53:15 2026 (UTC+0:00)">
<input type="hidden" name="v_4_4_1" value="Dec 21 10:53:02 2026 (UTC+0:00)">
<input type="hidden" name="v_4_5_1" value="Request Timed Out">
<input type="hidden" name="v_4_6_1" value="192.0.2.11">
<input type="hidden" name="v_4_8_1" value="2">
<input type="hidden" name="v_4_12_1" value="1">
</form>`))
	if err != nil {
		t.Fatal(err)
	}
	const serverFields = `<input type="hidden" name="1.0.3.v_1_3_1" value="DNS">
<input type="hidden" name="1.0.3.v_1_3_2" value="time.example.test">
<input type="hidden" name="1.0.3.v_1_3_3" value="123">
<input type="hidden" name="1.0.3.v_1_3_4" value="2">
<input type="hidden" name="1.0.3.v_1_3_5" value="4">`
	for _, tc := range []struct {
		name, fields string
		fail         bool
	}{
		{"complete", serverFields, false},
		{"missing server row", "", true},
		{"invalid port", strings.Replace(serverFields, `"123"`, `"0"`, 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			servers, err := goquery.NewDocumentFromReader(strings.NewReader(
				`<form method="post" action="/sntpServerConfiguration.html/a1">` + tc.fields + `</form>`))
			if err != nil {
				t.Fatal(err)
			}
			state, err := decodeNTP(global, servers)
			if tc.fail {
				if err == nil {
					t.Fatalf("accepted incomplete state: %+v", state)
				}
				return
			}
			if err != nil || state.Mode != "unicast" || state.PollIntervalSeconds != 64 || state.Status == nil ||
				state.Status.LastAttemptStatus != "Request Timed Out" || state.Status.LastUpdate != "Dec 21 09:53:15 2026 (UTC+0:00)" ||
				len(state.Servers) != 1 || state.Servers[0].Host != "time.example.test" ||
				state.Servers[0].Port != 123 || state.Servers[0].Priority != 2 || state.Servers[0].Version != 4 {
				t.Fatalf("SNTP state = %+v, %v", state, err)
			}
		})
	}
	missingCount, err := goquery.NewDocumentFromReader(strings.NewReader(`<form method="post" action="/sntpGlobalConfiguration.html/a1">
<input type="hidden" name="v_5_1_1" value="Local">
</form>`))
	if err != nil {
		t.Fatal(err)
	}
	emptyTable, err := goquery.NewDocumentFromReader(strings.NewReader(`<form method="post" action="/sntpServerConfiguration.html/a1"></form>`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeNTP(missingCount, emptyTable); err == nil {
		t.Fatal("accepted an empty table without a native server count")
	}
}

func TestNTPServerFormEmitsStockRowControls(t *testing.T) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(`<form method="post" action="/sntpServerConfiguration.html/a1">
<input type="hidden" name="CSRFToken" value="fixture">
<input type="hidden" name="submit_flag" value="0"><input type="hidden" name="submit_target" value="sntpServerConfiguration.html">
<input type="hidden" name="err_flag" value="0"><input type="hidden" name="err_msg" value="">
<input type="hidden" name="clazz_information" value="sntpServerConfiguration.html">
<input type="hidden" name="v_3_2_1" value=""><input type="hidden" name="v_3_2_2" value="">
<input type="hidden" name="v_g_1_3_1" value=""><input type="hidden" name="v_g_1_3_2" value="">
<input type="hidden" name="v_g_1_3_3" value=""><input type="hidden" name="v_g_1_3_4" value="">
<input type="hidden" name="v_g_1_3_5" value=""><input type="hidden" name="v_g_1_3_7" value="">
<input name="1.0.3.gecb_1_3" type="checkbox">
<input name="1.0.3.v_1_3_2" type="hidden" value="192.0.2.20">
<input name="1.0.3.v_1_3_3" type="hidden" value="123">
<input name="1.0.3.v_1_3_4" type="hidden" value="3">
<input name="1.0.3.v_1_3_5" type="hidden" value="4">
<input name="1.0.3.v_1_3_6" type="hidden" value="1">
</form>`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		action    switches.NTPIntent
		server    switches.NTPServer
		key, want string
	}{
		{switches.NTPIntent{Remove: "192.0.2.20"}, switches.NTPServer{}, "1.0.3.v_1_3_7", "Delete"},
		{switches.NTPIntent{Add: &switches.NTPServer{Host: "192.0.2.21"}}, switches.NTPServer{Host: "192.0.2.21", Port: 123, Priority: 2, Version: 4}, "v_g_1_3_2", "192.0.2.21"},
	} {
		form, err := ntpServerForm(doc.Find("form"), tc.action, tc.server)
		if err != nil || form.Get(tc.key) != tc.want || form.Get("submit_flag") != "8" ||
			form.Has("1.0.3.v_1_3_2") || tc.action.Add != nil && len(form[tc.key]) != 2 {
			t.Fatalf("form = %v, %v; want %s=%q", form, err, tc.key, tc.want)
		}
	}
}
