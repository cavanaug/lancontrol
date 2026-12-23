package switchclient_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/switchctl/internal/debuglog"
	"github.com/cavanaug/switchctl/internal/switchclient"
	"github.com/cavanaug/switchctl/internal/switches"
)

const gs324tNTPServersPage = "/sntpServerConfiguration.html"

func TestGS324TSNTPActivation(t *testing.T) {
	for _, tc := range []struct {
		name, initialMode string
		rejectReadback    bool
	}{
		{name: "Local Time", initialMode: "local"},
		{name: "disabled client", initialMode: "disabled"},
		{name: "unrelated setting changed", initialMode: "local", rejectReadback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &gs324tNTPFixture{initialMode: tc.initialMode, changeTimezoneOnActivation: tc.rejectReadback}
			client := fixture.connect(t, t.Context())
			intent := switchclient.Mutation{Resource: "ntp", Action: "update", NTP: &switches.NTPIntent{Mode: "unicast"}}
			want := switches.NTPConfig{Mode: "unicast", PollIntervalSeconds: 128, Servers: []switches.NTPServer{
				{Host: "192.0.2.10", Port: 123, Priority: 1, Version: 4},
				{Host: "ntp.example.test", Port: 123, Priority: 2, Version: 4},
				{Host: "backup.example.test", Port: 124, Priority: 3, Version: 3},
			}}
			preview, err := client.Plan(t.Context(), intent)
			if err != nil || !preview.Changed || !want.SameConfiguration(preview.After.(switches.NTPConfig)) || fixture.writes.Load() != 0 {
				t.Fatalf("activation preview = %+v, %v; writes = %d", preview, err, fixture.writes.Load())
			}
			result, err := client.Apply(t.Context(), intent)
			if tc.rejectReadback {
				if !errors.Is(err, switchclient.ErrApplyUncertain) || fixture.writes.Load() != 1 {
					t.Fatalf("unverified activation = %v; writes = %d", err, fixture.writes.Load())
				}
				return
			}
			if err != nil || !result.Changed || fixture.writes.Load() != 1 {
				t.Fatalf("apply = %+v, %v; writes = %d", result, err, fixture.writes.Load())
			}
			actual, err := client.NTP(t.Context())
			if err != nil || !want.SameConfiguration(actual) || actual.Status == nil ||
				actual.Status.LastAttemptStatus != "Request Timed Out" {
				t.Fatalf("activation readback = %+v, %v", actual, err)
			}
			repeat, err := client.Apply(t.Context(), intent)
			if err != nil || repeat.Changed || fixture.writes.Load() != 1 {
				t.Fatalf("repeated activation = %+v, %v; writes = %d", repeat, err, fixture.writes.Load())
			}
		})
	}
}

func TestGS324TSNTPActivationRequiresAnExistingPrimary(t *testing.T) {
	fixture := &gs324tNTPFixture{initialMode: "local", missingPrimary: true}
	client := fixture.connect(t, t.Context())
	intent := switchclient.Mutation{Resource: "ntp", Action: "update", NTP: &switches.NTPIntent{Mode: "unicast"}}
	_, err := client.Apply(t.Context(), intent)
	var guard *switches.NTPGuard
	if !errors.As(err, &guard) || guard.Reason != "ntp_primary_required" || fixture.writes.Load() != 0 {
		t.Fatalf("activation without a primary = %v; writes = %d", err, fixture.writes.Load())
	}
}

func TestGS324TSNTPRoundTripWithNativeReadback(t *testing.T) {
	fixture := &gs324tNTPFixture{}
	ctx := t.Context()
	client := fixture.connect(t, ctx)
	baseline := []switches.NTPServer{{Host: "192.0.2.10", Port: 123, Priority: 1, Version: 4}}
	candidate := switches.NTPServer{Host: "ntp.example.test", Port: 124, Priority: 3, Version: 3}
	add := switchclient.Mutation{Resource: "ntp", Action: "update", NTP: &switches.NTPIntent{Add: &candidate}}
	remove := switchclient.Mutation{Resource: "ntp", Action: "update", NTP: &switches.NTPIntent{Remove: candidate.Host}}
	readBack := func(want []switches.NTPServer, writes int32) {
		t.Helper()
		config, err := client.NTP(ctx)
		if err != nil || !slices.Equal(config.Servers, want) || config.Mode != "unicast" ||
			config.PollIntervalSeconds != 64 || fixture.writes.Load() != writes {
			t.Fatalf("native state = %+v, error = %v, writes = %d; want servers %v and %d writes",
				config, err, fixture.writes.Load(), want, writes)
		}
	}
	readBack(baseline, 0)
	preview, err := client.Plan(ctx, add)
	if err != nil || !preview.Changed {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	readBack(baseline, 0)
	if result, err := client.Apply(ctx, add); err != nil || !result.Changed {
		t.Fatalf("add = %+v, %v", result, err)
	}
	withCandidate := append(slices.Clone(baseline), candidate)
	readBack(withCandidate, 1)
	if result, err := client.Apply(ctx, add); err != nil || result.Changed {
		t.Fatalf("repeat add = %+v, %v", result, err)
	}
	readBack(withCandidate, 1)
	if result, err := client.Apply(ctx, remove); err != nil || !result.Changed {
		t.Fatalf("remove = %+v, %v", result, err)
	}
	readBack(baseline, 2)
}

func TestGS324TSNTPWriteWithoutAcknowledgementIsUncertain(t *testing.T) {
	fixture := &gs324tNTPFixture{dropAcknowledgement: true}
	client := fixture.connect(t, t.Context())
	add := switchclient.Mutation{Resource: "ntp", Action: "update", NTP: &switches.NTPIntent{
		Add: &switches.NTPServer{Host: "ntp.example.test", Port: 124, Priority: 3, Version: 3},
	}}
	if _, err := client.Apply(t.Context(), add); !errors.Is(err, switchclient.ErrApplyUncertain) {
		t.Fatalf("missing acknowledgement returned %v", err)
	}
	config, err := client.NTP(t.Context())
	if err != nil || len(config.Servers) != 2 || config.Servers[1].Host != "ntp.example.test" || fixture.writes.Load() != 1 {
		t.Fatalf("expected a single applied native edit: %+v, err %v, writes %d", config, err, fixture.writes.Load())
	}
}

func TestGS324TDebugLogsAuthenticatedModelAndBootloader(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var stderr bytes.Buffer
	ctx, _, finish, err := debuglog.Start(t.Context(), []string{"--debug", "1"}, "switchctl", &stderr)
	if err != nil {
		t.Fatal(err)
	}
	(&gs324tNTPFixture{}).connect(t, ctx)
	finish(true)
	path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
	log, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(log), `driver="NETGEAR legacy HTML" vendor="NETGEAR" model="GS324T" firmware="1.0.0.43" boot="B1.0.0.5"`) ||
		strings.Contains(string(log), "FixtureSerial") || strings.Contains(string(log), "hardware=") {
		t.Fatalf("unexpected identity in debug log: %s, %v", log, err)
	}
}

type gs324tNTPFixture struct {
	candidatePresent           atomic.Bool
	activated                  atomic.Bool
	writes                     atomic.Int32
	dropAcknowledgement        bool
	initialMode                string
	missingPrimary             bool
	changeTimezoneOnActivation bool
}

func (f *gs324tNTPFixture) connect(t *testing.T, ctx context.Context) *switchclient.Client {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serve(t, w, r)
	}))
	t.Cleanup(server.Close)
	client, err := switchclient.Connect(ctx, switchclient.Config{
		Host: server.URL, AllowHTTP: true, Password: "fixture-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func (f *gs324tNTPFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		io.WriteString(w, gs324tLogin)
		return
	case "POST /base/cheetah_login.html":
		if r.FormValue("pwd") != "fixture-password" || r.FormValue("CSRFToken") != "fixture-token" {
			http.Error(w, "bad login", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "SID", Value: "fixture-session", Path: "/"})
		io.WriteString(w, `<iframe name="maincontent"></iframe>`)
		return
	}
	cookie, err := r.Cookie("SID")
	if err != nil || cookie.Value != "fixture-session" {
		http.NotFound(w, r)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /base/system/management/sysInfo.html":
		fmt.Fprintf(w, `<table><tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">%sNTP</td></tr>
<tr><td>Model Name</td><td>Boot Version</td><td>Software Version</td></tr>
<tr><td>GS324T</td><td>B1.0.0.5</td><td>1.0.0.43</td></tr></table>`, gs324tFixtureSerial)
	case "GET /sntpGlobalConfiguration.html":
		gs324tXUIStart(w, r.URL.Path)
		count := "1"
		if f.candidatePresent.Load() {
			count = "2"
		}
		source, mode, poll, timezone := "Sntp", "Unicast", "6", "UTC"
		if f.initialMode != "" {
			count, poll, timezone = "3", "7", "EST"
			if f.missingPrimary {
				count = "2"
			}
			if !f.activated.Load() {
				mode = "Disabled"
				if f.initialMode == "local" {
					source = "Local"
				}
			} else if f.changeTimezoneOnActivation {
				timezone = "UTC"
			}
		}
		gs324tNTPFields(w, "v_5_1_1", source, "v_5_2_1", "12/01/2026", "v_5_3_1", "14:30:00",
			"v_1_1_1", mode, "v_1_2_1", "123", "v_1_3_1", poll, "v_1_4_1", "6",
			"v_1_5_1", "5", "v_1_6_1", "2", "v_1_7_1", timezone, "v_1_8_1", "-5", "v_1_9_1", "0",
			"v_3_7_1", "Apply")
		gs324tNTPFields(w, "v_4_1_1", "4", "v_4_2_1", "Unicast", "v_4_3_1", "", "v_4_4_1", "",
			"v_4_5_1", "Request Timed Out", "v_4_6_1", "", "v_4_7_1", "", "v_4_8_1", "0",
			"v_4_9_1", "", "v_4_10_1", "", "v_4_11_1", "3", "v_4_12_1", count, "v_4_13_1", "0")
		io.WriteString(w, "</form>")
	case "POST /sntpGlobalConfiguration.html/a1":
		f.activate(t, w, r)
	case "GET /SummerTimeConfig.html":
		gs324tXUIStart(w, r.URL.Path)
		gs324tNTPFields(w, "v_6_34_2", "Disable", "v_6_9_1", "0", "v_6_10_1", "",
			"v_6_20_1", "0", "v_6_21_1", "")
		for _, group := range []string{"1", "5", "12", "16"} {
			for i := 1; i <= 5; i++ {
				gs324tNTPFields(w, "v_6_"+group+"_"+strconv.Itoa(i), "0")
			}
		}
		io.WriteString(w, "</form>")
	case "GET " + gs324tNTPServersPage:
		gs324tXUIStart(w, r.URL.Path)
		gs324tNTPFields(w, "v_3_2_1", "", "v_3_2_2", "", "v_g_1_3_1", "", "v_g_1_3_2", "",
			"v_g_1_3_3", "", "v_g_1_3_4", "", "v_g_1_3_5", "", "v_g_1_3_7", "")
		if !f.missingPrimary {
			gs324tNTPRow(w, 0, "IPv4", "192.0.2.10", "123", "1", "4")
		}
		if f.initialMode != "" {
			gs324tNTPRow(w, 1, "DNS", "ntp.example.test", "123", "2", "4")
			gs324tNTPRow(w, 2, "DNS", "backup.example.test", "124", "3", "3")
		}
		if f.candidatePresent.Load() {
			gs324tNTPRow(w, 1, "DNS", "ntp.example.test", "124", "3", "3")
		}
		io.WriteString(w, "</form>")
	case "POST " + gs324tNTPServersPage + "/a1":
		f.edit(t, w, r)
	case "GET /base/status.html":
		fmt.Fprint(w, `<form method="post" action="/base/status.html"><input type="hidden" name="CSRFToken" value="logout-token"></form>`)
	case "POST /base/status.html":
		if r.FormValue("CSRFToken") != "logout-token" {
			t.Error("missing logout form token")
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (f *gs324tNTPFixture) activate(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.writes.Add(1)
	if err := r.ParseForm(); err != nil {
		t.Errorf("invalid SNTP global form: %v", err)
		http.Error(w, "invalid SNTP global form", http.StatusBadRequest)
		return
	}
	want := url.Values{
		"CSRFToken": {"view-token"}, "submit_flag": {"8"}, "submit_target": {"sntpGlobalConfiguration.html"},
		"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {"sntpGlobalConfiguration.html"},
		"v_5_1_1": {"Sntp", "Sntp"}, "v_1_1_1": {"Unicast", "Unicast"}, "v_1_2_1": {"123", "123"},
		"v_1_3_1": {"7", "7"}, "v_1_4_1": {"6", "6"}, "v_1_5_1": {"5", "5"}, "v_1_6_1": {"2", "2"},
		"v_1_7_1": {"EST", "EST"}, "v_1_8_1": {"-5", "-5"}, "v_1_9_1": {"0", "0"}, "v_3_7_1": {"Apply"},
		"v_4_1_1": {"4"}, "v_4_2_1": {"Unicast"}, "v_4_3_1": {""}, "v_4_4_1": {""},
		"v_4_5_1": {"Request Timed Out"}, "v_4_6_1": {""}, "v_4_7_1": {""}, "v_4_8_1": {"0"},
		"v_4_9_1": {""}, "v_4_10_1": {""}, "v_4_11_1": {"3"}, "v_4_12_1": {"3"}, "v_4_13_1": {"0"},
	}
	if !reflect.DeepEqual(r.PostForm, want) {
		t.Errorf("unexpected SNTP global form: %v; want %v", r.PostForm, want)
		http.Error(w, "unexpected SNTP global form", http.StatusBadRequest)
		return
	}
	f.activated.Store(true)
	gs324tXUIStart(w, "/sntpGlobalConfiguration.html")
	io.WriteString(w, "</form>")
}

func (f *gs324tNTPFixture) edit(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.writes.Add(1)
	if err := r.ParseForm(); err != nil {
		t.Errorf("invalid SNTP form: %v", err)
		http.Error(w, "invalid SNTP form", http.StatusBadRequest)
		return
	}
	want := url.Values{
		"CSRFToken": {"view-token"}, "submit_flag": {"8"}, "submit_target": {"sntpServerConfiguration.html"},
		"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {"sntpServerConfiguration.html"},
	}
	add := !f.candidatePresent.Load()
	if add {
		want.Set("v_3_2_1", "Add")
		want.Set("v_g_1_3_7", "Add")
		for i, value := range []string{"DNS", "ntp.example.test", "124", "3", "3"} {
			want["v_g_1_3_"+strconv.Itoa(i+1)] = []string{value, value}
		}
	} else {
		want.Set("v_3_2_2", "Delete")
		want.Set("1.1.3.gecb_1_3", "on")
		for i, value := range []string{"124", "3", "3", "1", "Delete"} {
			want.Set("1.1.3.v_1_3_"+strconv.Itoa(i+3), value)
		}
	}
	if !reflect.DeepEqual(r.PostForm, want) {
		t.Errorf("unexpected SNTP form: %v; want %v", r.PostForm, want)
		http.Error(w, "unexpected SNTP form", http.StatusBadRequest)
		return
	}
	f.candidatePresent.Store(add)
	if f.dropAcknowledgement {
		panic(http.ErrAbortHandler)
	}
	gs324tXUIStart(w, gs324tNTPServersPage)
	io.WriteString(w, "</form>")
}

func gs324tNTPRow(w io.Writer, row int, kind, host, port, priority, version string) {
	prefix := fmt.Sprintf("1.%d.3.", row)
	fmt.Fprintf(w, `<input type="checkbox" name="%sgecb_1_3">`, prefix)
	for i, value := range []string{kind, host, port, priority, version, "1"} {
		gs324tNTPFields(w, prefix+"v_1_3_"+strconv.Itoa(i+1), value)
	}
}

func gs324tNTPFields(w io.Writer, fields ...string) {
	for i := 0; i < len(fields); i += 2 {
		fmt.Fprintf(w, `<input type="hidden" name="%s" value="%s">`, fields[i], fields[i+1])
	}
}
