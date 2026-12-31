package tplinkeasymanaged

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestChangeSetNativeDependencyAndReadback(t *testing.T) {
	for _, rejectReadback := range []bool{false, true} {
		checkNativeChangeSet(t, tlSG208EProfile, rejectReadback)
	}
}

func TestChangeSetAllEasyManagedProfiles(t *testing.T) {
	for _, profile := range profiles {
		t.Run(profile.model, func(t *testing.T) {
			checkNativeChangeSet(t, profile, false)
		})
	}
}

func checkNativeChangeSet(t *testing.T, profile profile, rejectReadback bool) {
	t.Helper()
	fixture := newLoopback(t)
	fixture.pages = fixturePages(t, profile.model, profile.hardware, profile.firmware, profile.ports, profile.lags, profile.omadaV2)
	if profile.omadaV2 {
		fixture.login = omadaLogin
	}
	fixture.apply = func(path string, form url.Values) {
		switch path {
		case "/qvlanSet.cgi":
			if form.Get("vid") != "40" || form.Get("untagMbrs") != "2" {
				t.Errorf("unexpected membership form: %v", form)
			}
			fixture.replace(vlanPage, "count:1", "count:2")
			mask := fmt.Sprintf("%d;", (1<<(profile.ports+1))-2)
			fixture.replace(vlanData, mask, mask+"2,40,Guest,0,0,2;")
		case "/qvlanPvidSet.cgi":
			if form.Get("vid") != "40" || form.Get("changePbmp") != "2" {
				t.Errorf("unexpected PVID form: %v", form)
			}
			if !rejectReadback {
				fixture.replace(vlanPage, "pvids = [1,", "pvids = [40,")
			}
		default:
			t.Errorf("unexpected mutation: %s %v", path, form)
		}
	}
	var server *httptest.Server
	if profile.omadaV2 {
		server = httptest.NewTLSServer(fixture)
		previous := http.DefaultTransport
		http.DefaultTransport = server.Client().Transport
		defer func() { http.DefaultTransport = previous }()
	} else {
		server = httptest.NewServer(fixture)
	}
	conn, err := Connect(t.Context(), server.URL, true, credentials)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	service := conn.ChangeSet
	if service == nil {
		conn.Close()
		server.Close()
		t.Fatal("missing qualified change-set service")
	}
	name, ports, pvid := "Guest", []string{"1"}, 40
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: pvid, Name: &name, Untagged: &ports}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1", PVID: &pvid}}},
	}
	preview, err := service.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(fixture.forms()) != 0 {
		t.Errorf("preview = %+v, %v, forms %v", preview, err, fixture.forms())
	}
	result, err := service.CommitChangeSet(t.Context(), ops, &preview)
	conn.Close()
	server.Close()
	want := "verified"
	if rejectReadback {
		want = "uncertain"
	}
	if len(fixture.forms()) != 2 || len(result.Steps) != 2 || result.Steps[0].Status != "verified" ||
		result.Steps[1].Status != want || errors.Is(err, switches.ErrApplyUncertain) != rejectReadback ||
		(!rejectReadback && err != nil) {
		t.Fatalf("commit = %+v, %v, forms %v", result, err, fixture.forms())
	}
}
