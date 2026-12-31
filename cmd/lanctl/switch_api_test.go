package main

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestBuiltSwitchAPI(t *testing.T) {
	installDir := t.TempDir()
	install := exec.CommandContext(t.Context(), "go", "install", ".")
	install.Env = append(install.Environ(), "GOBIN="+installDir, "GOWORK=off", "CGO_ENABLED=0")
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install lanctl: %v\n%s", err, output)
	}
	binary := filepath.Join(installDir, "lanctl")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}

	repoRoot := filepath.Join("..", "..")
	fixture, err := filepath.Abs(filepath.Join(repoRoot, "internal/drivers/switching/tplinkjetstream/testdata/sg2008"))
	if err != nil {
		t.Fatal(err)
	}
	fixture = filepath.ToSlash(fixture)
	if runtime.GOOS == "windows" {
		fixture = "/" + fixture
	}
	host := (&url.URL{Scheme: "jetstream-fixture", Path: fixture}).String()
	baseline, err := os.ReadFile(filepath.Join(repoRoot, "testdata/switch-v1/sg2008-snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wantSnapshot map[string]any
	if err := json.Unmarshal(baseline, &wantSnapshot); err != nil {
		t.Fatal(err)
	}

	runAPI := func(t *testing.T, wantExit int, args ...string) map[string]any {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, append([]string{"api"}, args...)...)
		cmd.Env = append(cmd.Environ(), "LANCONTROL_PASSWORD=")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantExit {
			t.Fatalf("want exit %d: %v; stdout %q, stderr %q", wantExit, err, stdout, stderr.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
		var envelope map[string]any
		if err := json.Unmarshal(stdout, &envelope); err != nil {
			t.Fatalf("expected one JSON response, got %q: %v", stdout, err)
		}
		return envelope
	}
	runDeviceAPI := func(t *testing.T, wantExit int, method, path string, flags ...string) map[string]any {
		t.Helper()
		envelope := runAPI(t, wantExit, append([]string{method, path, "--schema", "switch-v1", "--host", host}, flags...)...)
		if envelope["api_version"] != float64(1) || len(envelope) != 2 {
			t.Fatalf("invalid API v1 response: %v", envelope)
		}
		return envelope
	}

	t.Run("device", func(t *testing.T) {
		got := runDeviceAPI(t, 0, "get", "/device")
		wantDevice := wantSnapshot["data"].(map[string]any)["device"]
		if !reflect.DeepEqual(got["data"], wantDevice) {
			t.Fatalf("device = %v, want %v", got["data"], wantDevice)
		}
	})
	t.Run("snapshot", func(t *testing.T) {
		got := runDeviceAPI(t, 0, "get", "/snapshot")
		// The stored fixture predates these capabilities.
		capabilities := wantSnapshot["data"].(map[string]any)["capabilities"].(map[string]any)
		capabilities["change_set_write"] = true
		capabilities["interface_status"] = true
		capabilities["mirror_sessions"] = true
		capabilities["system_info"] = true
		capabilities["syslog"] = true
		capabilities["vlan_definitions"] = true
		if !reflect.DeepEqual(got, wantSnapshot) {
			t.Fatalf("snapshot differs from the SG2008 baseline:\ngot  %v\nwant %v", got, wantSnapshot)
		}
	})
	t.Run("rejects a body ID on an instance path", func(t *testing.T) {
		const input = `{"port":"1/0/8","pvid":30}`
		got := runDeviceAPI(t, 1, "patch", "/interfaces/1%2F0%2F7", "--dry-run", "-d", input)
		detail, ok := got["error"].(map[string]any)
		message, hasMessage := detail["message"].(string)
		if !ok || detail["code"] != "invalid_request" || !hasMessage || message == "" {
			t.Fatalf("expected invalid_request with a message, got %v", got)
		}
	})
	t.Run("VLAN preview from a data file", func(t *testing.T) {
		const input = `{"vlan_id":42,"name":"Fixture"}`
		path := filepath.Join(t.TempDir(), "vlan.json")
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		result := runDeviceAPI(t, 0, "post", "/vlans", "--data-file", path, "--dry-run")
		data, ok := result["data"].(map[string]any)
		after, hasAfter := data["after"].(map[string]any)
		before, hasBefore := data["before"]
		if !ok || data["changed"] != false || data["dry_run"] != true || data["would_change"] != true ||
			!hasBefore || before != nil || !hasAfter || after["vlan_id"] != float64(42) || after["name"] != "Fixture" {
			t.Fatalf("unexpected VLAN preview: %v", result)
		}
		for _, mode := range [][]string{
			nil,
			{"--dry-run", "--apply"},
		} {
			flags := append([]string{"--data-file", path}, mode...)
			result := runDeviceAPI(t, 1, "post", "/vlans", flags...)
			if result["error"].(map[string]any)["code"] != "invalid_request" {
				t.Fatalf("expected invalid_request for %v: %v", flags, result)
			}
		}
	})
	t.Run("offline OpenAPI", func(t *testing.T) {
		doc := runAPI(t, 0, "openapi", "--schema", "switch-v1")
		version, _ := doc["openapi"].(string)
		paths, _ := doc["paths"].(map[string]any)
		if !strings.HasPrefix(version, "3.") {
			t.Fatalf("expected an OpenAPI 3 document, got %q", version)
		}
		for path, method := range map[string]string{
			"/device":          "get",
			"/vlans":           "post",
			"/management/ipv4": "patch",
		} {
			operations, _ := paths[path].(map[string]any)
			if operations[method] == nil {
				t.Errorf("OpenAPI is missing %s %s", method, path)
			}
		}
	})
}
