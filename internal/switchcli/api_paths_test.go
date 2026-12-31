package switchcli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestAPIRSTPConflictSuggestsReadingBPDUPassthrough(t *testing.T) {
	route, _, err := findAPIRoute("patch", "/spanning-tree/rstp")
	if err != nil {
		t.Fatal(err)
	}
	conflict := &switches.ConflictError{Reason: switches.ConflictRSTPBPDUPassthrough, Message: "Disable BPDU passthrough on port 7."}
	failure := mutationConflict(conflict, route, "", switchclient.Mutation{Resource: "rstp"})
	if failure.Code != "conflict" || failure.Reason != conflict.Reason || failure.Message != conflict.Message ||
		!reflect.DeepEqual(failure.SuggestedReadback, []string{"/spanning-tree/rstp", "/spanning-tree/bpdu-passthrough"}) {
		t.Fatalf("unexpected conflict details: %+v", failure)
	}
}

func decodeTestIntent(method, path, input string) (switchclient.Mutation, error) {
	route, id, err := findAPIRoute(method, path)
	if err != nil {
		return switchclient.Mutation{}, err
	}
	return readAPIMutation(route, id, apiOptions{data: input}, strings.NewReader(""))
}

func TestAPIResourcePathsAndPreview(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	invoke := func(args ...string) map[string]any {
		t.Helper()
		var out bytes.Buffer
		err := runAPI(t.Context(), append(args, "--host", target), strings.NewReader(""), &out)
		var result map[string]any
		if err != nil || json.Unmarshal(out.Bytes(), &result) != nil || result["api_version"] != float64(1) {
			t.Fatalf("%v: %v, %s", args, err, &out)
		}
		return result["data"].(map[string]any)
	}
	port := invoke("get", "/interfaces/1%2F0%2F7")
	if port["port"] != "1/0/7" || port["pvid"] != float64(20) {
		t.Fatalf("unexpected interface: %v", port)
	}
	result := invoke("patch", "/interfaces/1%2F0%2F7", "-d", `{"pvid":30}`, "--dry-run")
	if result["changed"] != false || result["would_change"] != true || result["dry_run"] != true {
		t.Fatalf("preview = %v", result)
	}
	after := result["after"].(map[string]any)
	if after["pvid"] != float64(30) {
		t.Fatalf("preview omitted proposed PVID: %v", after)
	}
	vlans := invoke("get", "/interfaces/1%2F0%2F7/vlan")
	if vlans["pvid"] != port["pvid"] || !reflect.DeepEqual(vlans["untagged_vlans"], []any{float64(20), float64(30)}) ||
		!reflect.DeepEqual(vlans["tagged_vlans"], []any{}) {
		t.Fatalf("PVID was conflated with egress membership: %v", vlans)
	}
	replace := invoke("patch", "/vlans/20", "-d", `{"tagged_ports":[]}`, "--dry-run")
	replacement := replace["after"].(map[string]any)
	if replace["would_change"] != true || replacement["name"] != "lab" ||
		!reflect.DeepEqual(replacement["tagged_ports"], []any{}) ||
		!reflect.DeepEqual(replacement["untagged_ports"], []any{"1/0/7"}) {
		t.Fatalf("explicit empty membership did not replace just that list: %v", replace)
	}
	var out bytes.Buffer
	err = runAPI(t.Context(), []string{"get", "/interfaces/1%252F0%252F7", "--host", target}, strings.NewReader(""), &out)
	if err == nil || !strings.Contains(out.String(), `"code":"not_found"`) {
		t.Fatalf("identifier was decoded twice: %v, %s", err, &out)
	}
}

func TestAPIRejectsAmbiguousPathsAndWritesBeforeConnect(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code string
	}{
		{[]string{"get", "/interfaces/%ZZ"}, "invalid_request"},
		{[]string{"get", "/interfaces/.."}, "invalid_request"},
		{[]string{"get", "/vlans?depth=1"}, "invalid_request"},
		{[]string{"get", "/interfaces//1"}, "invalid_request"},
		{[]string{"get", "/interfaces/1/0/7"}, "not_found"},
		{[]string{"get", "/vlans/4095"}, "invalid_request"},
		{[]string{"post", "/interfaces"}, "method_not_allowed"},
		{[]string{"get", "/device", "--force"}, "invalid_request"},
		{[]string{"patch", "/interfaces/9/poe", "--force", "--apply", "-d", `{"enabled":false}`}, "invalid_request"},
		{[]string{"patch", "/interfaces/9", "-d", `{"enabled":null}`, "--apply"}, "invalid_request"},
		{[]string{"patch", "/interfaces/9", "-d", `{"port":"10","enabled":false}`, "--apply"}, "invalid_request"},
		{[]string{"patch", "/interfaces/9", "-d", `{"enabled":false}`, "--data-file", "-", "--apply"}, "invalid_request"},
		{[]string{"post", "/vlans", "-d", `{"vlan_id":42,"name":"Guest"}`}, "invalid_request"},
		{[]string{"post", "/vlans", "-d", `{"vlan_id":42,"name":"Guest","untagged_ports":["2"]}`, "--apply"}, "invalid_request"},
		{[]string{"patch", "/vlans/42", "-d", `{"name":"Guest","untagged_ports":[]}`, "--dry-run"}, "invalid_request"},
		{[]string{"delete", "/vlans/42", "-d", `{}`, "--apply"}, "invalid_request"},
	} {
		var out bytes.Buffer
		err := runAPI(t.Context(), append(tc.args, "--host", "http://127.0.0.1:1"), strings.NewReader(""), &out)
		var envelope struct {
			Error *apiFailure
		}
		if err == nil || json.Unmarshal(out.Bytes(), &envelope) != nil ||
			envelope.Error == nil || envelope.Error.Code != tc.code {
			t.Errorf("%v: %v, %s; want %s", tc.args, err, &out, tc.code)
		}
	}
}

func TestAPILifecycleRequiresStandaloneApply(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	host := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	for _, path := range []string{"/startup-config/save", "/system/reboot"} {
		t.Run(path, func(t *testing.T) {
			for _, flags := range [][]string{nil, {"--dry-run"}, {"--apply", "-d", "{}"}, {"--apply", "--force"}} {
				response, _, err := callAPI(t, "post", path, "", append([]string{"--host", host}, flags...)...)
				expectAPIError(t, "invalid_request", response, err)
			}
			response, _, err := callAPI(t, "post", path, "", "--host", host, "--apply")
			expectAPIError(t, "unavailable", response, err)
			failure := response["error"].(map[string]any)
			if failure["reason"] != "writer_missing" {
				t.Fatalf("lifecycle operation reported %v; want writer_missing", failure)
			}
		})
	}
}

func TestAPIVLANConflictIdentifiesBlockingPVID(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	host := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	response, _, err := callAPI(t, "delete", "/vlans/20", "", "--host", host, "--apply")
	failure, _ := response["error"].(map[string]any)
	if err == nil || failure["code"] != "conflict" || failure["reason"] != "vlan_in_use_as_pvid" ||
		!reflect.DeepEqual(failure["affected_resources"], []any{"/vlans/20", "/interfaces/1%2F0%2F7"}) ||
		!reflect.DeepEqual(failure["suggested_readback"], []any{"/vlans/20", "/interfaces/1%2F0%2F7/vlan"}) {
		t.Fatalf("delete VLAN in use: %v, %v", response, err)
	}
	for _, path := range []string{"/vlans/20", "/interfaces/1%2F0%2F7/vlan"} {
		if readback, _, err := callAPI(t, "get", path, "", "--host", host); err != nil {
			t.Fatalf("GET %s: %v, %v", path, readback, err)
		}
	}
}

func TestAPILogicalInterfaceDescriptionReadback(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	fixture.lagDescriptions = map[int]string{2: "left lag.desc-Bundle", 3: "right lag.desc-Bundle"}
	server := httptest.NewServer(fixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin"}
	read := func(methodPath, description string) map[string]any {
		t.Helper()
		response, _, err := callAPI(t, "get", methodPath, "", flags...)
		row, _ := response["data"].(map[string]any)
		if err != nil || row["port"] != "po1" || row["description"] != description || row["pvid"] != nil {
			t.Fatalf("GET %s: %v, %v", methodPath, response, err)
		}
		return row
	}
	const path = "/interfaces/po1"
	read(path, "Bundle")
	for _, mode := range []string{"--dry-run", "--apply"} {
		response, _, err := callAPI(t, "patch", path, "", append(flags, mode, "-d", `{"description":"Renamed"}`)...)
		if err != nil {
			t.Fatalf("PATCH %s %s: %v, %v", path, mode, response, err)
		}
		result := expectAPIWrite(t, response, mode == "--dry-run", true)
		if result["before"].(map[string]any)["description"] != "Bundle" ||
			result["after"].(map[string]any)["description"] != "Renamed" {
			t.Fatalf("PATCH %s %s: %v", path, mode, result)
		}
		if mode == "--dry-run" {
			read(path, "Bundle")
		}
	}
	exact := read(path, "Renamed")
	response, _, err := callAPI(t, "get", "/interfaces", "", flags...)
	if err != nil {
		t.Fatalf("GET /interfaces: %v, %v", response, err)
	}
	for _, data := range response["data"].([]any) {
		if reflect.DeepEqual(data, exact) {
			return
		}
	}
	t.Fatalf("logical row %v missing from collection", exact)
}

func TestAPILoginErrorsDoNotExposeNativeResponse(t *testing.T) {
	const secret = "api-fixture-password"
	t.Setenv("LANCONTROL_PASSWORD", secret)
	fixture := newAPITRENDnet(t)
	for _, timeout := range []bool{false, true} {
		var reachedLogin atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/iss/specific/web_login_data.js" {
				fixture.ServeHTTP(w, r)
				return
			}
			reachedLogin.Store(true)
			if timeout {
				<-r.Context().Done()
				return
			}
			http.Error(w, secret, http.StatusUnauthorized)
		}))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		var out bytes.Buffer
		err := runAPI(ctx, []string{"get", "/device", "--host", server.URL, "--username", "fixture"}, strings.NewReader(""), &out)
		cancel()
		server.Close()
		if !reachedLogin.Load() || err == nil || !strings.Contains(out.String(), `"code":"operation_failed"`) || strings.Contains(out.String(), secret) {
			t.Errorf("timeout=%t: error=%v, response=%s", timeout, err, &out)
		}
	}
}

func TestAPIOpenAPIWorksWithoutTarget(t *testing.T) {
	var out bytes.Buffer
	if err := runAPI(t.Context(), []string{"openapi"}, strings.NewReader(""), &out); err != nil {
		t.Fatalf("offline OpenAPI export: %v, %s", err, &out)
	}
	var spec struct {
		OpenAPI string
		Paths   map[string]map[string]json.RawMessage
	}
	decoder := json.NewDecoder(&out)
	if err := decoder.Decode(&spec); err != nil || !strings.HasPrefix(spec.OpenAPI, "3.1.") ||
		spec.Paths["/interfaces/{id}"]["patch"] == nil || spec.Paths["/vlans/{id}"]["delete"] == nil {
		t.Fatalf("unexpected OpenAPI export: %v, version %q", err, spec.OpenAPI)
	}
	if _, err := decoder.Token(); err != io.EOF {
		t.Fatalf("trailing output after OpenAPI document: %v", err)
	}
}
