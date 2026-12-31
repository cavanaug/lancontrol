package switchclient_test

import (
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
	"time"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switchclient"
)

func TestGS324TChangeSetMembershipThenPVID(t *testing.T) {
	for _, previewFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("preview=%t", previewFirst), func(t *testing.T) {
			fixture := &gs324tChangeSetFixture{}
			client := fixture.connect(t, false)
			ops := gs324tChangeSetOperations()
			var expected *changeset.Preview
			if previewFirst {
				preview, err := client.PreviewChangeSet(t.Context(), ops)
				if err != nil || !slices.Equal(gs324tStepStatuses(preview.Steps), []string{"planned", "planned"}) || fixture.writes.Load() != 0 {
					t.Fatalf("preview = %+v, error = %v, writes = %d", preview, err, fixture.writes.Load())
				}
				vlan := preview.Steps[0].After.(switchclient.VLAN)
				port := preview.Steps[1].After.(switchclient.Interface)
				if !slices.Equal(vlan.Untagged, []string{"g6", "l1"}) || *port.PVID != 42 || len(preview.Steps[0].Warnings) == 0 {
					t.Fatalf("projected VLAN = %+v, port = %+v, warnings = %v", vlan, port, preview.Steps[0].Warnings)
				}
				expected = &preview
			}
			result, err := client.CommitChangeSet(t.Context(), ops, expected)
			if err != nil || !result.Attempted || !slices.Equal(gs324tStepStatuses(result.Steps), []string{"verified", "verified"}) ||
				fixture.writes.Load() != 2 || !fixture.member.Load() || !fixture.pvid.Load() {
				t.Fatalf("commit = %+v, error = %v, writes = %d", result, err, fixture.writes.Load())
			}
			for _, step := range result.Steps {
				if step.Persistence == nil || step.Persistence.SaveMode != "unknown" ||
					len(step.Warnings) == 0 {
					t.Fatalf("step %d persistence = %+v, warnings = %v", step.Step, step.Persistence, step.Warnings)
				}
			}
			result, err = client.CommitChangeSet(t.Context(), ops, nil)
			if err != nil || result.Attempted || !slices.Equal(gs324tStepStatuses(result.Steps), []string{"unchanged", "unchanged"}) ||
				fixture.writes.Load() != 2 || result.Steps[0].Persistence != nil || result.Steps[1].Persistence != nil {
				t.Fatalf("repeat commit = %+v, error = %v, writes = %d", result, err, fixture.writes.Load())
			}
		})
	}
}

func TestGS324TChangeSetPreflightRejectsWithoutWrites(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*gs324tChangeSetFixture, []changeset.Operation[switchclient.Mutation])
		status []string
		want   error
	}{
		{name: "dependency out of order", setup: func(_ *gs324tChangeSetFixture, ops []changeset.Operation[switchclient.Mutation]) {
			ops[0], ops[1] = ops[1], ops[0]
		}, status: []string{"failed_before_write", "not_attempted"}, want: switchclient.ErrConflict},
		{name: "unqualified second operation", setup: func(_ *gs324tChangeSetFixture, ops []changeset.Operation[switchclient.Mutation]) {
			enabled := false
			ops[1].Mutation.Interface.Enabled = &enabled
		}, status: []string{"not_attempted", "failed_before_write"}, want: switchclient.ErrUnsupported},
		{name: "membership removal", setup: func(_ *gs324tChangeSetFixture, ops []changeset.Operation[switchclient.Mutation]) {
			tagged := []string{}
			ops[0].Mutation.VLAN.Tagged = &tagged
		}, status: []string{"failed_before_write", "not_attempted"}, want: switchclient.ErrUnsupported},
		{name: "unrelated membership bitmap disagrees with inventory", setup: func(f *gs324tChangeSetFixture, _ []changeset.Operation[switchclient.Mutation]) {
			f.badMembershipBitmap = true
		}, status: []string{"failed_before_write", "not_attempted"}, want: switchclient.ErrConflict},
		{name: "second native form invalid", setup: func(f *gs324tChangeSetFixture, _ []changeset.Operation[switchclient.Mutation]) {
			f.badPVIDForm = true
		}, status: []string{"not_attempted", "failed_before_write"}},
		{name: "management path", setup: func(f *gs324tChangeSetFixture, _ []changeset.Operation[switchclient.Mutation]) {
			f.management.Store(1)
		}, status: []string{"not_attempted", "failed_before_write"}, want: switchclient.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &gs324tChangeSetFixture{}
			ops := gs324tChangeSetOperations()
			tc.setup(fixture, ops)
			client := fixture.connect(t, false)
			result, err := client.CommitChangeSet(t.Context(), ops, nil)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || result.Attempted ||
				!slices.Equal(gs324tStepStatuses(result.Steps), tc.status) || fixture.writes.Load() != 0 {
				t.Fatalf("commit = %+v, error = %v, writes = %d", result, err, fixture.writes.Load())
			}
		})
	}
}

func TestGS324TChangeSetStalePreview(t *testing.T) {
	for _, tc := range []struct {
		name  string
		drift func(*gs324tChangeSetFixture, []changeset.Operation[switchclient.Mutation])
	}{
		{"running state", func(f *gs324tChangeSetFixture, _ []changeset.Operation[switchclient.Mutation]) { f.member.Store(true) }},
		{"device serial", func(f *gs324tChangeSetFixture, _ []changeset.Operation[switchclient.Mutation]) {
			f.otherSerial.Store(true)
		}},
		{"draft", func(_ *gs324tChangeSetFixture, ops []changeset.Operation[switchclient.Mutation]) { ops[1].Step++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &gs324tChangeSetFixture{}
			client := fixture.connect(t, false)
			ops := gs324tChangeSetOperations()
			preview, err := client.PreviewChangeSet(t.Context(), ops)
			if err != nil {
				t.Fatal(err)
			}
			tc.drift(fixture, ops)
			result, err := client.CommitChangeSet(t.Context(), ops, &preview)
			if !errors.Is(err, switchclient.ErrConflict) || result.Attempted || fixture.writes.Load() != 0 {
				t.Fatalf("commit = %+v, error = %v, writes = %d", result, err, fixture.writes.Load())
			}
		})
	}
}

func TestGS324TChangeSetStopsAfterFirstWrite(t *testing.T) {
	for _, tc := range []struct {
		name      string
		fixture   *gs324tChangeSetFixture
		status    string
		wantCount int32
	}{
		{"second form changed", &gs324tChangeSetFixture{driftPVIDForm: true}, "failed_before_write", 1},
		{"second write acknowledged without change", &gs324tChangeSetFixture{ignorePVID: true}, "uncertain", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := tc.fixture.connect(t, false)
			result, err := client.CommitChangeSet(t.Context(), gs324tChangeSetOperations(), nil)
			if !errors.Is(err, switchclient.ErrApplyUncertain) || !result.Attempted ||
				!slices.Equal(gs324tStepStatuses(result.Steps), []string{"verified", tc.status}) ||
				tc.fixture.writes.Load() != tc.wantCount || !tc.fixture.member.Load() || tc.fixture.pvid.Load() {
				t.Fatalf("commit = %+v, error = %v, writes = %d", result, err, tc.fixture.writes.Load())
			}
			if first, second := result.Steps[0].Persistence, result.Steps[1].Persistence; first == nil ||
				first.SaveMode != "unknown" || (second != nil) != (tc.wantCount == 2) {
				t.Fatalf("persistence results = %+v, %+v", first, second)
			}
		})
	}
}

func TestGS324TChangeSetHoldsOneShotWriteLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	fixture := &gs324tChangeSetFixture{membershipStarted: started, releaseMembership: release}
	session := fixture.connect(t, false)
	oneShot := fixture.connect(t, false)
	operations := gs324tChangeSetOperations()
	done := make(chan error, 1)
	go func() {
		_, err := session.CommitChangeSet(ctx, operations, nil)
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("commit stopped before its first write: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err := oneShot.Apply(ctx, operations[0].Mutation)
	release <- struct{}{}
	commitErr := <-done
	if !errors.Is(err, switchclient.ErrConflict) || commitErr != nil || fixture.writes.Load() != 2 {
		t.Fatalf("parallel one-shot write = %v, commit = %v, native writes = %d", err, commitErr, fixture.writes.Load())
	}
}

func TestGS324TChangeSetExcludedByVerifiedOnly(t *testing.T) {
	fixture := &gs324tChangeSetFixture{}
	client := fixture.connect(t, true)
	_, err := client.PreviewChangeSet(t.Context(), gs324tChangeSetOperations())
	if !errors.Is(err, switchclient.ErrUnsupported) || fixture.writes.Load() != 0 {
		t.Fatalf("preview error = %v, writes = %d", err, fixture.writes.Load())
	}
}

func gs324tChangeSetOperations() []changeset.Operation[switchclient.Mutation] {
	members, vid := []string{"g6", "l1"}, 42
	return []changeset.Operation[switchclient.Mutation]{
		{Step: 3, Mutation: switchclient.Mutation{Resource: "vlan", Action: "update", VLAN: &switchclient.VLANIntent{ID: 42, Untagged: &members}}},
		{Step: 5, Mutation: switchclient.Mutation{Resource: "interface", Action: "update", Interface: &switchclient.InterfaceIntent{Port: "g6", PVID: &vid}}},
	}
}

func gs324tStepStatuses(steps []changeset.Step) []string {
	statuses := make([]string, len(steps))
	for i, step := range steps {
		statuses[i] = step.Status
	}
	return statuses
}

type gs324tChangeSetFixture struct {
	member, pvid, otherSerial              atomic.Bool
	management, writes                     atomic.Int32
	badPVIDForm, driftPVIDForm, ignorePVID bool
	badMembershipBitmap                    bool
	membershipStarted                      chan<- struct{}
	releaseMembership                      <-chan struct{}
}

func (f *gs324tChangeSetFixture) connect(t *testing.T, verifiedOnly bool) *switchclient.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serve(t, w, r)
	}))
	t.Cleanup(server.Close)
	client, err := switchclient.Connect(t.Context(), switchclient.Config{
		Host: server.URL, AllowHTTP: true, Password: "fixture-password", VerifiedOnly: verifiedOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func (f *gs324tChangeSetFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		io.WriteString(w, gs324tLogin)
	case "POST /base/cheetah_login.html":
		if r.FormValue("pwd") != "fixture-password" || r.FormValue("CSRFToken") != "fixture-token" {
			http.Error(w, "bad login", http.StatusForbidden)
			return
		}
		io.WriteString(w, `<iframe name="maincontent"></iframe>`)
	case "GET /base/system/management/sysInfo.html":
		// Independent test processes share the real apply-lock directory.
		serial := fmt.Sprintf("FixtureChangeSetSerial%d", os.Getpid())
		if f.otherSerial.Load() {
			serial += "Changed"
		}
		fmt.Fprintf(w, `<table><tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">%s</td></tr>
<tr><td>Model Name</td><td>Boot Version</td><td>Software Version</td></tr>
<tr><td>GS324T</td><td>B1.0.0.6</td><td>1.0.0.43</td></tr></table>`, serial)
	case "GET /ipConfiguration.html":
		management := f.management.Load()
		if management == 0 {
			management = 77
		}
		fmt.Fprintf(w, `<form method="post" action="/ipConfiguration.html/a1">
<input type="hidden" name="v_2_1_1" value="%d"><input type="hidden" name="v_2_1_2" value="%d"></form>`, management, management)
	case "GET /vlanStatus.html":
		members := "g1, lag 1"
		if f.member.Load() {
			members = "g1, g6, lag 1"
		}
		io.WriteString(w, `<table id="tbl1"><tr><th id="1_2_1">VLAN ID</th></tr>`)
		io.WriteString(w, gs324tRow("1", "1", "2", "Default", "4", "g1 - g24, g26"))
		io.WriteString(w, gs324tRow("1", "42", "2", "Fixture", "4", members))
		io.WriteString(w, gs324tRow("1", "77", "2", "Management", "4", "g1"))
		io.WriteString(w, "</table>")
	case "GET /portsConfiguration.html":
		io.WriteString(w, `<table id="tbl1"><tr><th id="1_2_1">Port</th></tr>`)
		for i := 1; i <= 26; i++ {
			kind := "Normal"
			if i == 25 {
				kind = "Trunk Member"
			}
			io.WriteString(w, gs324tRow("1", fmt.Sprint("g", i), "2", "Test port", "4", kind, "6", "Enable", "17", "Auto",
				"18", "Auto", "9", "Unknown", "10", "Link Up", "20", "Disable", "7", "Enable", "11", "Enable", "12", "1500"))
		}
		io.WriteString(w, "</table>")
	case "GET /portPvidConfiguration.html":
		pvid, members := f.portConfig()
		gs324tXUIStart(w, r.URL.Path)
		io.WriteString(w, `<table id="tbl1"><tr><th id="1_2_1">Interface</th></tr><tr id="g_1_2"></tr>`)
		if !f.badPVIDForm && !(f.driftPVIDForm && f.member.Load()) {
			io.WriteString(w, gs324tNativeRow("1_2", 5, 26, "1", "g6", "4", pvid, "41", members, "42", "None",
				"40", "", "5", "Admit All", "6", "Disable", "10", "Disable", "11", members, "12", "None", "13", "None", "14", "None", "8", "0"))
		}
		io.WriteString(w, "</table></form>")
	case "POST /portPvidConfiguration.html/a1":
		f.servePVID(t, w, r)
	case "GET /switching/dot1q/vlan_port_cfg.html", "POST /switching/dot1q/vlan_port_cfg_rw.html":
		f.serveMembership(t, w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *gs324tChangeSetFixture) portConfig() (pvid, untagged string) {
	pvid, untagged = "1", "1"
	if f.member.Load() {
		untagged = "1,42"
	}
	if f.pvid.Load() {
		pvid = "42"
	}
	return
}

func (f *gs324tChangeSetFixture) servePVID(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if r.FormValue("submit_flag") == "8" {
		f.writes.Add(1)
		want := url.Values{
			"CSRFToken": {"view-token"}, "submit_flag": {"8"}, "submit_target": {"portPvidConfiguration.html"},
			"err_flag": {"0"}, "err_msg": {""}, "clazz_information": {"portPvidConfiguration.html"},
			"v_1_1_1_extn": {"1"}, "v_1_1_1": {"1"}, "v_1_1_2": {"^Physical$"}, "1.5.26.gecb_1_2": {"on"},
			"1.5.26.v_1_2_1": {"g6"}, "v_1_3_1_extn": {"1"}, "v_1_3_1": {"1"},
			"inputBox_interface_1_1_2": {""}, "inputBox_interface_1_3_2": {""}, "1.5.26.v_1_2_4": {"42"},
			"1.5.26.v_1_2_41": {"1,42"}, "1.5.26.v_1_2_42": {"None"}, "1.5.26.v_1_2_40": {"0"},
			"1.5.26.v_1_2_5": {"Admit All"}, "1.5.26.v_1_2_6": {"Disable"}, "1.5.26.v_1_2_10": {"Disable"},
			"1.5.26.v_1_2_11": {"1,42"}, "1.5.26.v_1_2_12": {"None"}, "1.5.26.v_1_2_13": {"None"},
			"1.5.26.v_1_2_14": {"None"}, "1.5.26.v_1_2_8": {"0"}, "v_3_1_2": {"Apply"},
		}
		if !f.member.Load() || !reflect.DeepEqual(r.PostForm, want) {
			t.Errorf("unexpected PVID request: %v", r.PostForm)
			http.Error(w, "bad PVID apply", http.StatusBadRequest)
			return
		}
		if !f.ignorePVID {
			f.pvid.Store(true)
		}
		gs324tXUIStart(w, "/portPvidConfiguration.html")
		io.WriteString(w, "</form>")
		return
	}
	if r.FormValue("submit_flag") != "1" || r.FormValue("v_1_1_2") != "^Physical$|^Channel$" {
		t.Errorf("unexpected PVID view request: %v", r.PostForm)
		http.Error(w, "bad PVID view", http.StatusBadRequest)
		return
	}
	io.WriteString(w, `<table id="tbl1"><tr><th id="1_2_1">Interface</th></tr>`)
	for i := 1; i <= 34; i++ {
		port, pvid, tagged, untagged := "g"+strconv.Itoa(i), "1", "None", "1"
		switch {
		case i == 1:
			tagged = "42,77"
		case i == 6:
			pvid, untagged = f.portConfig()
		case i == 27:
			untagged = "42"
			fallthrough
		case i > 26:
			port = "l" + strconv.Itoa(i-26)
		}
		io.WriteString(w, gs324tRow("1", port, "4", pvid, "5", "Admit All", "6", "Disable", "8", "0",
			"10", "Disable", "11", untagged, "12", tagged, "13", "None", "14", "None"))
	}
	io.WriteString(w, "</table>")
}

func (f *gs324tChangeSetFixture) serveMembership(t *testing.T, w http.ResponseWriter, r *http.Request) {
	const path = "/switching/dot1q/vlan_port_cfg_rw.html"
	slots := strings.Split(strings.Repeat("3,", 34), ",")[:34]
	if r.Method == http.MethodGet {
		for i := 0; i < 26; i++ {
			if i != 24 {
				slots[i] = "2"
			}
		}
		gs324tMembershipForm(w, path, "1", "Default", "Default", "", "", strings.Join(slots, ",")+",")
		return
	}
	slots[0], slots[26] = "1", "2"
	if r.FormValue("submt") == "16" {
		count := f.writes.Add(1)
		slots[5] = "2"
		if r.FormValue("vlanId") != "42" || r.FormValue("hiddenMem") != strings.Join(slots, ",")+"," ||
			r.FormValue("CSRFToken") != "member-token" || r.FormValue("vlan_name") != "Fixture" {
			t.Errorf("unexpected membership request: %v", r.PostForm)
			http.Error(w, "bad membership apply", http.StatusBadRequest)
			return
		}
		if f.membershipStarted != nil && count == 1 {
			close(f.membershipStarted)
			<-f.releaseMembership
		}
		f.member.Store(true)
	} else if r.FormValue("submt") != "0" || r.FormValue("vlanId") != "42" {
		t.Errorf("unexpected membership view request: %v", r.PostForm)
		http.Error(w, "bad membership view", http.StatusBadRequest)
		return
	}
	untagged := "3/1,"
	if f.member.Load() {
		slots[5], untagged = "2", "0/6,3/1,"
	}
	if f.badMembershipBitmap {
		slots[6] = "1"
	}
	gs324tMembershipForm(w, path, "42", "Fixture", "Static", "0/1,", untagged, strings.Join(slots, ",")+",")
}
