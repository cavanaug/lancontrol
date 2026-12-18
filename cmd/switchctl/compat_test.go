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

func TestSwitchctlV033Compatibility(t *testing.T) {
	installDir := t.TempDir()
	install := exec.CommandContext(t.Context(), "go", "install", ".")
	install.Env = append(install.Environ(), "GOBIN="+installDir, "GOWORK=off", "CGO_ENABLED=0")
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install switchctl: %v\n%s", err, output)
	}
	binary := filepath.Join(installDir, "switchctl")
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
	baseline, err := os.ReadFile(filepath.Join(repoRoot, "testdata/switchctl-v0.3.3/sg2008-snapshot.json"))
	if err != nil {
		t.Fatal(err)
	}
	var wantSnapshot map[string]any
	if err := json.Unmarshal(baseline, &wantSnapshot); err != nil {
		t.Fatal(err)
	}

	runAPI := func(t *testing.T, wantExit int, operation, input string, flags ...string) map[string]any {
		t.Helper()
		args := append([]string{"api", operation, "--host", host}, flags...)
		cmd := exec.CommandContext(t.Context(), binary, args...)
		cmd.Env = append(cmd.Environ(), "SWITCHCTL_PASSWORD=")
		cmd.Stdin = strings.NewReader(input)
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
		if envelope["api_version"] != float64(1) || len(envelope) != 2 {
			t.Fatalf("invalid API v1 response: %v", envelope)
		}
		return envelope
	}

	t.Run("device", func(t *testing.T) {
		got := runAPI(t, 0, "device", "")
		wantDevice := wantSnapshot["data"].(map[string]any)["device"]
		if !reflect.DeepEqual(got["data"], wantDevice) {
			t.Fatalf("device = %v, want %v", got["data"], wantDevice)
		}
	})
	t.Run("snapshot", func(t *testing.T) {
		got := runAPI(t, 0, "snapshot", "")
		// Keep the released fixture and account for additive v1 capabilities.
		capabilities := wantSnapshot["data"].(map[string]any)["capabilities"].(map[string]any)
		capabilities["interface_status"] = true
		capabilities["system_info"] = true
		if !reflect.DeepEqual(got, wantSnapshot) {
			t.Fatalf("snapshot differs from v0.3.3:\ngot  %v\nwant %v", got, wantSnapshot)
		}
	})
	t.Run("unsupported request version", func(t *testing.T) {
		const input = `{"api_version":2,"resource":"interface","action":"update","interface":{"port":"1/0/7","pvid":30}}`
		got := runAPI(t, 1, "plan", input, "--input", "-")
		detail, ok := got["error"].(map[string]any)
		message, hasMessage := detail["message"].(string)
		if !ok || detail["code"] != "invalid_request" || !hasMessage || message == "" {
			t.Fatalf("expected invalid_request with a message, got %v", got)
		}
	})
	t.Run("resource first preview", func(t *testing.T) {
		const input = `{"api_version":1,"resource":"vlan","action":"create","vlan":{"vlan_id":42,"name":"Fixture"}}`
		result := runAPI(t, 0, "vlans", input, "-X", "POST", "--input", "-", "--dry-run")
		if !result["data"].(map[string]any)["changed"].(bool) {
			t.Fatalf("expected a VLAN change: %v", result)
		}
		for _, flags := range [][]string{
			{"-X", "PATCH", "--input", "-", "--apply"},
			{"-X", "POST", "--input", "-"},
		} {
			result := runAPI(t, 1, "vlans", input, flags...)
			if result["error"].(map[string]any)["code"] != "invalid_request" {
				t.Fatalf("expected invalid_request for %v: %v", flags, result)
			}
		}
	})
}
