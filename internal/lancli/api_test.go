package lancli

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/wificli"
)

func TestAPIRoutesFixtureResources(t *testing.T) {
	switchTarget, wirelessTarget := apiFixtureTargets(t)
	result := invokeAPI(t, 0, "", append([]string{"get", "/interfaces/1%2F0%2F7"}, switchTarget...)...)
	if port := result.Data; !bytes.Contains(port, []byte(`"port":"1/0/7"`)) || !bytes.Contains(port, []byte(`"pvid":20`)) {
		t.Fatalf("unexpected JetStream interface: %s", port)
	}
	result = invokeAPI(t, 0, "", append([]string{"get", "/wlans"}, wirelessTarget...)...)
	if len(result.Data) == 0 || result.Data[0] != '[' || !bytes.Contains(result.Data, []byte(`"ssid":`)) {
		t.Fatalf("unexpected Omada WLANs: %s", result.Data)
	}
}

func TestAPIPreviewsJetStreamMutation(t *testing.T) {
	switchTarget, _ := apiFixtureTargets(t)
	args := append([]string{"patch", "/interfaces/1%2F0%2F7", "--dry-run", "--data-file", "-"}, switchTarget...)
	in := apiFixtureInput(t, `{"pvid":30}`)
	var out, stderr bytes.Buffer
	if status := runAPI(t.Context(), args, in, &out, &stderr, "fixture"); status != 0 || stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %s, stderr %s", status, &out, &stderr)
	}
	var reply apiTestResponse
	if json.Unmarshal(out.Bytes(), &reply) != nil || reply.Version != 1 || reply.Error != nil {
		t.Fatalf("invalid preview envelope: %s", &out)
	}
	var preview struct {
		DryRun        bool  `json:"dry_run"`
		WouldChange   bool  `json:"would_change"`
		Changed       *bool `json:"changed"`
		Before, After struct{ PVID int }
	}
	if json.Unmarshal(reply.Data, &preview) != nil || !preview.DryRun || !preview.WouldChange ||
		preview.Changed == nil || *preview.Changed || preview.Before.PVID != 20 || preview.After.PVID != 30 {
		t.Fatalf("unexpected preview: %s", &out)
	}
}

func TestAPIPreservesLegacyOverlaps(t *testing.T) {
	switchTarget, wirelessTarget := apiFixtureTargets(t)
	for _, path := range []string{"/device", "/capabilities"} {
		invokeAPI(t, 1, "invalid_request", append([]string{"get", path}, switchTarget...)...)
		invokeAPI(t, 1, "invalid_request", append([]string{"get", path}, wirelessTarget...)...)
	}
	for _, tc := range []struct {
		schema, model string
		target        []string
	}{
		{"switch-v1", "SG2008", switchTarget},
		{"wireless-v1", "EAP773", wirelessTarget},
	} {
		result := invokeAPI(t, 0, "", append([]string{"get", "/device", "--schema", tc.schema}, tc.target...)...)
		var device struct{ Model string }
		if err := json.Unmarshal(result.Data, &device); err != nil || device.Model != tc.model {
			t.Fatalf("%s device = %s", tc.schema, result.Data)
		}
	}
	result := invokeAPI(t, 0, "", append([]string{"get", "/capabilities", "--schema", "wireless-v1"}, wirelessTarget...)...)
	if !bytes.Contains(result.Data, []byte(`"bands":[`)) {
		t.Fatalf("wireless capabilities lost typed bands: %s", result.Data)
	}
	result = invokeAPI(t, 0, "", append([]string{"get", "/capabilities", "--schema", "switch-v1"}, switchTarget...)...)
	var switchCaps map[string]bool
	if err := json.Unmarshal(result.Data, &switchCaps); err != nil || len(switchCaps) == 0 {
		t.Fatalf("switch capabilities are not the switch map: %s", result.Data)
	}
	invokeAPI(t, 1, "invalid_request", "get", "/wlans", "--schema", "switch-v1")
	invokeAPI(t, 1, "invalid_request", "get", "/device", "--schema=device")
}

func TestAPIFixtureRejections(t *testing.T) {
	switchTarget, wirelessTarget := apiFixtureTargets(t)
	invokeAPI(t, 1, "unavailable", append([]string{"get", "/neighbors"}, wirelessTarget...)...)
	invokeAPI(t, 1, "unavailable", append([]string{"delete", "/wlans/Fixture%2FLab", "--dry-run"}, wirelessTarget...)...)
	invokeAPI(t, 1, "unavailable", append([]string{"get", "/lldp/neighbors"}, switchTarget...)...)
	invokeAPI(t, 1, "not_found", append([]string{"get", "/vlans/4094"}, switchTarget...)...)
	invokeAPI(t, 1, "invalid_request", "get", "/vlans/002")
	invokeAPI(t, 1, "invalid_request", "get", "/interfaces/a%QQ")
	invokeAPI(t, 1, "method_not_allowed", "get", "/vlans/mode")
	invokeAPI(t, 1, "method_not_allowed", "get", "/vlans/mode", "--schema", "switch-v1")
	invokeAPI(t, 1, "method_not_allowed", "get", "/scan")
	invokeAPI(t, 1, "not_found", "get", "/bogus")
	invokeAPI(t, 1, "not_found", "get", "/bogus", "--schema", "switch-v1")
}

func TestAPISessionRequiresOneLegacySchema(t *testing.T) {
	switchTarget, _ := apiFixtureTargets(t)
	invokeAPI(t, 1, "invalid_request", append([]string{"session"}, switchTarget...)...)
	for _, tc := range []struct {
		schema, correct, wrong string
	}{
		{"switch-v1", `{"op":"stage","method":"patch","path":"/vlans/30","body":{"name":"Guest"}}`, `{"op":"stage","method":"delete","path":"/wlans/Guest"}`},
		{"wireless-v1", `{"op":"stage","method":"delete","path":"/wlans/Guest"}`, `{"op":"stage","method":"patch","path":"/vlans/30","body":{"name":"Guest"}}`},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			// Stage/exit do not connect; the only target is an explicit local fixture.
			in := apiFixtureInput(t, tc.correct+"\n"+tc.wrong+"\n"+`{"op":"exit"}`+"\n")
			var out, stderr bytes.Buffer
			args := append([]string{"session", "--schema", tc.schema}, switchTarget...)
			if status := runAPI(t.Context(), args, in, &out, &stderr, "fixture"); status != 0 || stderr.Len() != 0 {
				t.Fatalf("exit %d, stdout %s, stderr %s", status, &out, &stderr)
			}
			lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n"))
			if len(lines) != 3 {
				t.Fatalf("got %d replies: %s", len(lines), &out)
			}
			for i, line := range lines {
				var response apiTestResponse
				if err := json.Unmarshal(line, &response); err != nil || response.Version != 1 || (response.Error != nil) != (i == 1) {
					t.Fatalf("invalid reply %d: %s", i, line)
				}
			}
			if !bytes.Contains(lines[0], []byte(`"step":1`)) || !bytes.Contains(lines[2], []byte(`"exited":true`)) {
				t.Fatalf("original stage/exit framing not preserved: %s", &out)
			}
		})
	}
}

func TestAPIHelpStaysWithLanctl(t *testing.T) {
	for _, args := range [][]string{
		{"--help"}, {"openapi", "--help"}, {"session", "--help"},
		{"openapi", "--schema=switch-v1", "--help"}, {"session", "--schema", "switch-v1", "--help"},
	} {
		var out, stderr bytes.Buffer
		if status := runAPI(t.Context(), args, nil, &out, &stderr, "fixture"); status != 0 || stderr.Len() != 0 ||
			!bytes.Contains(out.Bytes(), []byte("lanctl api openapi")) {
			t.Fatalf("%v: exit %d, stdout %s, stderr %s", args, status, &out, &stderr)
		}
	}
}

func TestAPIOpenAPIAdvertisesSeparateUnchangedContracts(t *testing.T) {
	var index struct {
		Contracts []struct {
			Schema string
			Argv   []string
		}
	}
	readAPIOutput(t, &index, "openapi")
	if len(index.Contracts) != 2 || index.Contracts[0].Schema != "switch-v1" || index.Contracts[1].Schema != "wireless-v1" {
		t.Fatalf("wrong OpenAPI index: %+v", index)
	}
	switchTarget, wirelessTarget := apiFixtureTargets(t)
	for _, entry := range index.Contracts {
		if len(entry.Argv) != 4 || entry.Argv[0] != "api" {
			t.Fatalf("invalid contract invocation: %v", entry.Argv)
		}
		legacy, target := switchcli.LANOpenAPI, switchTarget
		if entry.Schema == "wireless-v1" {
			legacy, target = wificli.LANOpenAPI, wirelessTarget
		}
		var emitted, original map[string]json.RawMessage
		readAPIOutput(t, &emitted, entry.Argv[1:]...)
		legacyDocument, err := legacy()
		if err != nil || json.Unmarshal(legacyDocument, &original) != nil {
			t.Fatalf("cannot read original contract: %v", err)
		}
		for _, key := range []string{"paths", "components", "openapi"} {
			var got, want bytes.Buffer
			if json.Compact(&got, emitted[key]) != nil || json.Compact(&want, original[key]) != nil || !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("%s changed the legacy %s", entry.Schema, key)
			}
		}
		var transport struct {
			Executable string
			Argv       []string
			Session    struct{ Argv []string }
		}
		if err := json.Unmarshal(emitted["x-lanctl-transport"], &transport); err != nil || transport.Executable != "lanctl" || len(transport.Argv) != 5 {
			t.Fatalf("%s: bad process transport: %s", entry.Schema, emitted["x-lanctl-transport"])
		}
		if _, aliases := emitted["x-cli"]; aliases || !reflect.DeepEqual(transport.Session.Argv, []string{"api", "session", "--schema", entry.Schema, "--host", "{host}"}) {
			t.Fatalf("%s: unusable legacy metadata: %+v", entry.Schema, transport)
		}
		args := slices.Clone(transport.Argv[1:])
		args[0], args[1] = "get", "/device"
		invokeAPI(t, 0, "", append(args, target...)...)
	}
	invokeAPI(t, 1, "invalid_request", "openapi", "--schema", "switch-v1", "--host", switchTarget[1])
}

func readAPIOutput(t *testing.T, output any, args ...string) {
	t.Helper()
	var out, stderr bytes.Buffer
	if status := runAPI(t.Context(), args, nil, &out, &stderr, "fixture"); status != 0 || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), output) != nil {
		t.Fatalf("%v: exit %d, stdout %s, stderr %s", args, status, &out, &stderr)
	}
}

func apiFixtureInput(t *testing.T, body string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() })
	return in
}

func apiFixtureTargets(t *testing.T) (switchTarget, wirelessTarget []string) {
	t.Helper()
	switchDir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	wirelessDir, err := filepath.Abs("../drivers/wireless/omada/testdata/eap773-v2")
	if err != nil {
		t.Fatal(err)
	}
	return []string{"--host", (&url.URL{Scheme: "jetstream-fixture", Path: switchDir}).String()}, []string{"--replay", wirelessDir}
}

type apiTestResponse struct {
	Version int             `json:"api_version"`
	Data    json.RawMessage `json:"data"`
	Error   *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func invokeAPI(t *testing.T, want int, wantCode string, args ...string) apiTestResponse {
	t.Helper()
	var out, stderr bytes.Buffer
	status := runAPI(t.Context(), args, nil, &out, &stderr, "fixture")
	var result apiTestResponse
	if status != want || stderr.Len() != 0 || json.Unmarshal(out.Bytes(), &result) != nil || result.Version != 1 {
		t.Fatalf("%v: exit %d, stdout %s, stderr %s", args, status, &out, &stderr)
	}
	if wantCode == "" && (result.Error != nil || len(result.Data) == 0) ||
		wantCode != "" && (result.Error == nil || result.Error.Code != wantCode || len(result.Data) != 0) {
		t.Fatalf("%v: unexpected reply %s (wanted error %q)", args, &out, wantCode)
	}
	return result
}
