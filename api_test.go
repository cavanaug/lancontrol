package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func callAPI(t *testing.T, operation, input string, flags ...string) (map[string]any, string, error) {
	t.Helper()
	stdin, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if _, err := io.WriteString(stdin, input); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	err = run(context.Background(), append([]string{"api", operation}, flags...), stdin, &out, &stderr)
	var envelope map[string]any
	if parseErr := json.Unmarshal(out.Bytes(), &envelope); parseErr != nil {
		t.Fatalf("expected one JSON envelope, got stdout %q and stderr %q: %v", out.String(), stderr.String(), err)
	}
	if envelope["api_version"] != float64(1) || len(envelope) != 2 {
		t.Fatalf("invalid envelope: %v", envelope)
	}
	return envelope, out.String() + stderr.String() + fmt.Sprint(err), err
}

func expectAPIError(t *testing.T, want string, envelope map[string]any, err error) {
	t.Helper()
	detail, ok := envelope["error"].(map[string]any)
	if err == nil || !ok || detail["code"] != want || detail["message"] == "" {
		t.Fatalf("expected %s with nonzero status, got %v / %v", want, envelope, err)
	}
}

func TestAPIRejectsAmbiguousMutationsWithoutEchoingInput(t *testing.T) {
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		name, operation, input string
		flags                  []string
	}{
		{"apply without opt-in", "apply", `{"api_version":1,"resource":"vlan","action":"delete","vlan":{"vlan_id":42}}`, nil},
		{"duplicate action", "plan", `{"api_version":1,"resource":"vlan","action":"delete","action":"update","vlan":{"vlan_id":42}}`, nil},
		{"null membership", "plan", `{"api_version":1,"resource":"vlan","action":"update","vlan":{"vlan_id":42,"tagged_ports":null}}`, nil},
		{"credential field", "plan", `{"api_version":1,"resource":"vlan","action":"delete","vlan":{"vlan_id":42,"password":"fixture-password"}}`, nil},
		{"multiple requests", "plan", `{"api_version":1,"resource":"vlan","action":"delete","vlan":{"vlan_id":42}} {}`, nil},
		{"credential flag", "plan", "", []string{"--password", "fixture-password"}},
		{"unknown operation", "fixture-password", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := append([]string{"--host", "http://127.0.0.1:1", "--allow-http", "--input", "-"}, tc.flags...)
			envelope, printed, err := callAPI(t, tc.operation, tc.input, flags...)
			expectAPIError(t, "invalid_request", envelope, err)
			if strings.Contains(printed, "fixture-password") {
				t.Fatalf("input was echoed: %s", printed)
			}
		})
	}
}

func TestAPITRENDnetPlanAndVerifiedApply(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	switchFixture := newAPITRENDnet(t)
	server := httptest.NewServer(switchFixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	snapshot, _, err := callAPI(t, "snapshot", "", flags...)
	if err != nil {
		t.Fatal(err)
	}
	data := snapshot["data"].(map[string]any)
	device := data["device"].(map[string]any)
	caps := data["capabilities"].(map[string]any)
	if device["brand"] != "TRENDnet" || device["model"] != "TEG-3284WS" || device["firmware"] != "1.00.003" ||
		caps["vlan_write"] != true || caps["interface_write"] != true || caps["lags"] != true {
		t.Fatalf("incorrect device or capabilities: %v / %v", device, caps)
	}
	if len(data["interfaces"].([]any)) != 28 || len(data["vlans"].([]any)) != 2 {
		t.Fatalf("incomplete snapshot: %v", data)
	}
	port := data["interfaces"].([]any)[6].(map[string]any)
	if port["port"] != "7" || port["enabled"] != true || port["description"] != "" || port["link_up"] != false {
		t.Fatalf("interface fields: %v", port)
	}
	if _, present := port["admission"]; present {
		t.Fatalf("unreported field should be absent: %v", port)
	}
	request := `{"api_version":1,"resource":"vlan","action":"update","vlan":{"vlan_id":42,"tagged_ports":[]}}`
	input := append(flags, "--input", "-")
	plan, _, err := callAPI(t, "plan", request, input...)
	if err != nil {
		t.Fatal(err)
	}
	wantBefore := map[string]any{"vlan_id": float64(42), "name": "Lab", "tagged_ports": []any{"7"}, "untagged_ports": []any{}}
	wantAfter := map[string]any{"vlan_id": float64(42), "name": "Lab", "tagged_ports": []any{}, "untagged_ports": []any{}}
	want := map[string]any{"changed": true, "before": wantBefore, "after": wantAfter}
	if !reflect.DeepEqual(plan["data"], want) || switchFixture.writeCount() != 0 {
		t.Fatalf("plan did not preserve omitted fields or wrote to the switch: %v", plan)
	}
	applied, _, err := callAPI(t, "apply", request, append(input, "--apply")...)
	if err != nil || !reflect.DeepEqual(applied["data"], want) || switchFixture.writeCount() != 1 {
		t.Fatalf("apply did not report expected verified change: %v / %v", applied, err)
	}
	retry, _, err := callAPI(t, "apply", request, append(input, "--apply")...)
	if err != nil || retry["data"].(map[string]any)["changed"] != false || switchFixture.writeCount() != 1 {
		t.Fatalf("idempotent apply wrote again: %v / %v", retry, err)
	}
}

func TestAPITRENDnetWriteFailuresDisambiguateRetrySafety(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	switchFixture := newAPITRENDnet(t)
	switchFixture.ignoreWrite = true
	server := httptest.NewServer(switchFixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http", "--input", "-"}
	protected := `{"api_version":1,"resource":"interface","action":"update","interface":{"port":"1","description":"guarded"}}`
	envelope, _, err := callAPI(t, "plan", protected, flags...)
	expectAPIError(t, "conflict", envelope, err)
	unsupported := `{"api_version":1,"resource":"interface","action":"update","interface":{"port":"7","admission":"all"}}`
	envelope, _, err = callAPI(t, "apply", unsupported, append(flags, "--apply")...)
	expectAPIError(t, "unsupported", envelope, err)
	if switchFixture.writeCount() != 0 {
		t.Fatal("guarded or unsupported mutation was sent")
	}
	divergent := `{"api_version":1,"resource":"vlan","action":"update","vlan":{"vlan_id":42,"name":"rename"}}`
	envelope, printed, err := callAPI(t, "apply", divergent, append(flags, "--apply")...)
	expectAPIError(t, "apply_uncertain", envelope, err)
	if switchFixture.writeCount() != 1 || strings.Contains(printed, "fixture-session-token") {
		t.Fatalf("expected one write and no token in output: %s", printed)
	}
}

func TestAPITRENDnetInterfaceApplyReturnsActualReadback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	switchFixture := newAPITRENDnet(t)
	server := httptest.NewServer(switchFixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http", "--input", "-"}
	request := `{"api_version":1,"resource":"interface","action":"update","interface":{"port":"7","enabled":false}}`

	result, _, err := callAPI(t, "plan", request, flags...)
	if err != nil || switchFixture.writeCount() != 0 {
		t.Fatalf("interface plan: %v / %v", result, err)
	}
	preview := result["data"].(map[string]any)["after"].(map[string]any)
	if preview["enabled"] != false || preview["link_up"] != false {
		t.Fatalf("incorrect interface preview: %v", preview)
	}
	result, _, err = callAPI(t, "apply", request, append(flags, "--apply")...)
	if err != nil || switchFixture.writeCount() != 1 {
		t.Fatalf("interface apply: %v / %v", result, err)
	}
	readback := result["data"].(map[string]any)["after"].(map[string]any)
	if readback["enabled"] != false || readback["link_up"] != true || readback["pvid"] != float64(1) || readback["description"] != "" {
		t.Fatalf("expected verified values and actual link state, got %v", readback)
	}
}

func TestAPITRENDnetConflictAndAbsentVLAN(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	switchFixture := newAPITRENDnet(t)
	server := httptest.NewServer(switchFixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http", "--input", "-"}
	create := `{"api_version":1,"resource":"vlan","action":"create","vlan":{"vlan_id":42,"name":"Lab"}}`
	envelope, _, err := callAPI(t, "plan", create, flags...)
	expectAPIError(t, "conflict", envelope, err)

	update := `{"api_version":1,"resource":"vlan","action":"update","vlan":{"vlan_id":43,"name":"Absent"}}`
	envelope, _, err = callAPI(t, "plan", update, flags...)
	expectAPIError(t, "not_found", envelope, err)

	deleteVLAN := `{"api_version":1,"resource":"vlan","action":"delete","vlan":{"vlan_id":43}}`
	envelope, _, err = callAPI(t, "apply", deleteVLAN, append(flags, "--apply")...)
	want := map[string]any{"changed": false, "before": nil, "after": nil}
	if err != nil || !reflect.DeepEqual(envelope["data"], want) || switchFixture.writeCount() != 0 {
		t.Fatalf("deleting an absent VLAN must be a no-op: %v / %v", envelope, err)
	}
}

func TestAPITRENDnetPortSetChecksFinalLinkStatus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		name string
		link any
	}{
		{"comes up", 1},
		{"missing", nil},
		{"unknown code", 9},
		{"unrecognized value", "down-ish"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newAPITRENDnet(t)
			fixture.portLinkChangeAt, fixture.changedPortLink = 4, tc.link
			server := httptest.NewServer(fixture)
			defer server.Close()
			request := `{"api_version":1,"resource":"interface","action":"update","interface":{"port":"7","enabled":false}}`
			envelope, _, err := callAPI(t, "apply", request, "--host", server.URL, "--username", "admin", "--allow-http", "--input", "-", "--apply")
			expectAPIError(t, "conflict", envelope, err)
			if fixture.writeCount() != 0 {
				t.Fatal("sent Port_Set without a final known-down link")
			}
		})
	}
}

func TestAPITRENDnetFinalLinkConflictAfterPVIDWriteIsUncertain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	fixture.allowPVIDChange = true
	fixture.portLinkChangeAt, fixture.changedPortLink = 6, 1
	server := httptest.NewServer(fixture)
	defer server.Close()

	request := `{"api_version":1,"resource":"interface","action":"update","interface":{"port":"7","pvid":42,"enabled":false}}`
	envelope, _, err := callAPI(t, "apply", request, "--host", server.URL, "--username", "admin", "--allow-http", "--input", "-", "--apply")
	expectAPIError(t, "apply_uncertain", envelope, err)
	if fixture.writeCount() != 1 {
		t.Fatal("expected the PVID write followed by a blocked Port_Set")
	}
}

func TestAPITRENDnetWriteCapabilitiesRequireQualifiedUI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	fixture.unqualifiedUI = true
	server := httptest.NewServer(fixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	envelope, _, err := callAPI(t, "snapshot", "", flags...)
	if err != nil {
		t.Fatalf("unsupported UI should still allow inventory: %v / %v", envelope, err)
	}
	snapshot := envelope["data"].(map[string]any)
	caps := snapshot["capabilities"].(map[string]any)
	if caps["vlan_write"] != false || caps["interface_write"] != false ||
		caps["vlans"] != true || caps["interfaces"] != true || caps["lags"] != true ||
		len(snapshot["interfaces"].([]any)) != 28 {
		t.Fatalf("unsupported UI returned incorrect inventory or capabilities: %v", caps)
	}
	request := `{"api_version":1,"resource":"interface","action":"update","interface":{"port":"7"}}`
	envelope, _, err = callAPI(t, "plan", request, append(flags, "--input", "-")...)
	expectAPIError(t, "unsupported", envelope, err)
	if fixture.writeCount() != 0 {
		t.Fatal("unqualified firmware received a native write")
	}
}

func TestAPITRENDnetUnavailableUIProbeDoesNotReportUnsupported(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/main.html" {
			http.Error(w, "fixture-private-response", http.StatusServiceUnavailable)
			return
		}
		fixture.ServeHTTP(w, r)
	}))
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	request := `{"api_version":1,"resource":"vlan","action":"update","vlan":{"vlan_id":42,"name":"rename"}}`
	for _, tc := range []struct {
		operation string
		input     string
		extra     []string
	}{
		{operation: "snapshot"},
		{operation: "plan", input: request, extra: []string{"--input", "-"}},
		{operation: "apply", input: request, extra: []string{"--input", "-", "--apply"}},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			envelope, printed, err := callAPI(t, tc.operation, tc.input, append(flags, tc.extra...)...)
			expectAPIError(t, "unavailable", envelope, err)
			if strings.Contains(printed, "fixture-private-response") {
				t.Fatalf("UI probe leaked the native response: %s", printed)
			}
		})
	}
	for _, operation := range []string{"device", "vlans", "interfaces", "lags"} {
		t.Run(operation, func(t *testing.T) {
			envelope, _, err := callAPI(t, operation, "", flags...)
			if err != nil || envelope["data"] == nil {
				t.Fatalf("individual RPC read should still work: %v / %v", envelope, err)
			}
		})
	}
	if fixture.writeCount() != 0 {
		t.Fatal("sent a native write without qualifying the web UI")
	}
}

func TestAPITRENDnetProbeOnlyFallsThroughForAbsentLoginSurfaces(t *testing.T) {
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		status int
		code   string
	}{
		{http.StatusNotFound, "unsupported"},
		{http.StatusMethodNotAllowed, "unsupported"},
		{http.StatusGone, "unsupported"},
		{http.StatusBadRequest, "unavailable"},
		{http.StatusUnauthorized, "unavailable"},
		{http.StatusForbidden, "unavailable"},
		{http.StatusRequestTimeout, "unavailable"},
		{http.StatusTooManyRequests, "unavailable"},
		{http.StatusServiceUnavailable, "unavailable"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/iss/specific/web_pub_key_data.js" {
					http.Error(w, "fixture-private-response", tc.status)
					return
				}
				if r.URL.Path == "/iss/specific/web_login_data.js" {
					t.Error("sent credentials without identifying the login surface")
				}
				http.NotFound(w, r)
			}))
			defer server.Close()
			envelope, printed, err := callAPI(t, "device", "", "--host", server.URL, "--username", "admin", "--allow-http")
			expectAPIError(t, tc.code, envelope, err)
			if strings.Contains(printed, "fixture-private-response") {
				t.Fatalf("probe leaked native response: %s", printed)
			}
		})
	}
}

func TestAPITRENDnetPVIDDistinguishesMissingVLANFromMissingMembership(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	server := httptest.NewServer(fixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http", "--input", "-"}
	for _, tc := range []struct {
		id   int
		code string
	}{
		{42, "conflict"},
		{43, "not_found"},
	} {
		request := fmt.Sprintf(`{"api_version":1,"resource":"interface","action":"update","interface":{"port":"7","pvid":%d}}`, tc.id)
		envelope, _, err := callAPI(t, "plan", request, flags...)
		expectAPIError(t, tc.code, envelope, err)
		envelope, _, err = callAPI(t, "apply", request, append(flags, "--apply")...)
		expectAPIError(t, tc.code, envelope, err)
	}
	if fixture.writeCount() != 0 {
		t.Fatal("sent a PVID write without a valid untagged target")
	}
}

type apiTRENDnet struct {
	key              []byte
	mu               sync.Mutex
	name             string
	tagged           string
	writes           int
	ignoreWrite      bool
	portSevenChanged bool
	unqualifiedUI    bool
	physicalReads    int
	portLinkChangeAt int
	changedPortLink  any // nil omits port 7 link status from the selected lookup.
	allowPVIDChange  bool
	pvidChanged      bool
}

func newAPITRENDnet(t *testing.T) *apiTRENDnet {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return &apiTRENDnet{key: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), name: "Lab", tagged: "02:00:00:00:00:00:00:00"}
}

func (s *apiTRENDnet) writeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes
}

func (s *apiTRENDnet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := func(data any) {
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": data})
	}
	switch r.URL.Path {
	case "/iss/specific/web_pub_key_data.js":
		w.Write(s.key)
	case "/iss/specific/web_login_data.js":
		if r.URL.Query().Get("pelican") == "" || r.URL.Query().Get("pinkpanther") == "" {
			http.Error(w, "missing encrypted credentials", http.StatusForbidden)
			return
		}
		io.WriteString(w, `{"error":{"code":0},"gambit":"fixture-session-token"}`)
	case "/wmi/logout":
		io.WriteString(w, "OK")
	case "/main.html":
		if s.unqualifiedUI {
			io.WriteString(w, `<script src="/static/js/app.unknown.gzip.js"></script>`)
		} else {
			io.WriteString(w, `<script src="/static/js/app.d38fe595.gzip.js"></script>`)
		}
	case "/iss1.conf":
		image := make([]byte, 56)
		copy(image, "TEG-3284WS")
		copy(image[48:], "CKSUM:\x1c\x25")
		w.Write(image)
	case "/iss/specific/phyInfEntry.js":
		s.physicalReads++
		ports := make([]map[string]any, 0, 28)
		for i := 1; i <= 28; i++ {
			admin, link := 1, 2
			if i == 7 && s.portSevenChanged {
				admin, link = 2, 1
			}
			row := map[string]any{"phyInfIndex": i, "phyInfportDescription": "", "phyInfAdminStatus": admin, "phyInfLinkStatus": link, "phyInfMediaType": "1"}
			if i == 7 && s.physicalReads == s.portLinkChangeAt {
				if s.changedPortLink == nil {
					delete(row, "phyInfLinkStatus")
				} else {
					row["phyInfLinkStatus"] = s.changedPortLink
				}
			}
			ports = append(ports, row)
		}
		result(ports)
	case "/iss/specific/rpc.js":
		var rpc struct {
			Method string
			Params json.RawMessage
		}
		raw, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(raw))
		if err != nil || form.Get("Gambit") != "fixture-session-token" || json.Unmarshal([]byte(form.Get("RPC")), &rpc) != nil {
			http.Error(w, "invalid RPC request", http.StatusBadRequest)
			return
		}
		switch rpc.Method {
		case "CommonGet":
			var params struct{ Template string }
			json.Unmarshal(rpc.Params, &params)
			switch params.Template {
			case "sysSystemInfo":
				result(map[string]string{"sysInfoDescr": "TRENDnet TEG-3284WS", "sysInfoFirmwareVersion": "1.00.003"})
			case "sysConfig":
				result(map[string]int{"configCurrStartUpConfigID": 1})
			case "dot1qVlanStaticEntry":
				untagged := "00:00:00:00:00:00:00:00"
				if s.allowPVIDChange {
					untagged = "02:00:00:00:00:00:00:00"
				}
				result([]map[string]any{
					{"Count": 2, "dot1qVlanStaticVlanId": 1, "dot1qVlanStaticName": "Default", "dot1qVlanStaticEgressPorts": "ff:ff:ff:f0:00:00:00:00", "dot1qVlanStaticUntaggedPorts": "ff:ff:ff:f0:00:00:00:00"},
					{"Count": 2, "dot1qVlanStaticVlanId": 42, "dot1qVlanStaticName": s.name, "dot1qVlanStaticEgressPorts": s.tagged, "dot1qVlanStaticUntaggedPorts": untagged},
				})
			case "dot1qPortVlanEntry":
				ports := make([]map[string]string, 0, 28)
				for i := 1; i <= 28; i++ {
					pvid := "1"
					if i == 7 && s.pvidChanged {
						pvid = "42"
					}
					ports = append(ports, map[string]string{"dot1qPortIndex": fmt.Sprint(i), "dot1qPvid": pvid})
				}
				result(ports)
			case "laPortChannelEntry":
				lags := make([]map[string]any, 0, 8)
				for i := 29; i <= 36; i++ {
					lags = append(lags, map[string]any{"laPortChannelIfIndex": i, "laPortChannelMemberList": "00:00:00:00:00:00:00:00"})
				}
				result(lags)
			default:
				http.NotFound(w, r)
			}
		case "BatchPost":
			s.writes++
			var rows []map[string]string
			if json.Unmarshal(rpc.Params, &rows) != nil || len(rows) != 1 {
				http.Error(w, "unexpected write", http.StatusBadRequest)
				return
			}
			if rows[0]["FuncName"] == "Port_Set" && rows[0]["phyInfIndex"] == "7" && rows[0]["phyInfAdminStatus"] == "2" {
				s.portSevenChanged = true
				result(nil)
				return
			}
			if rows[0]["FuncName"] == "TaggedVLAN_PVID" && s.allowPVIDChange &&
				rows[0]["dot1qPortIndex"] == "7" && rows[0]["dot1qPvid"] == "42" {
				s.pvidChanged = true
				result(nil)
				return
			}
			if rows[0]["FuncName"] != "TaggedVLAN_Mod" {
				http.Error(w, "unexpected write", http.StatusBadRequest)
				return
			}
			if !s.ignoreWrite {
				s.name = rows[0]["dot1qVlanStaticName"]
				bitmap := rows[0]["dot1qVlanStaticEgressPorts"]
				var parts []string
				for i := 0; i < len(bitmap); i += 2 {
					parts = append(parts, bitmap[i:i+2])
				}
				s.tagged = strings.Join(parts, ":")
			}
			result(nil)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}
