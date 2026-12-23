package wificli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDebugFlagKeepsOfflineOpenAPIJSONClean(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "relative-state")
	var out, stderr bytes.Buffer
	cli := CLI{}
	if status := cli.Run(t.Context(), []string{"--debug=2", "api", "openapi"}, nil, &out, &stderr); status != 0 || !json.Valid(out.Bytes()) {
		t.Fatalf("expected OpenAPI JSON, status %d, stderr %q", status, &stderr)
	}
	path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
	if filepath.Dir(path) != filepath.Join(home, ".local", "state", "lancontrol", "logs") {
		t.Fatalf("missing debug log in the default state directory: %q", &stderr)
	}
	log, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(log), "outcome=ok") {
		t.Fatalf("debug log: %s, %v", log, err)
	}
	out.Reset()
	stderr.Reset()
	if status := cli.Run(t.Context(), []string{"--debug", "4", "api", "openapi"}, nil, &out, &stderr); status == 0 ||
		out.Len() != 0 || !strings.Contains(stderr.String(), "--debug requires a level") {
		t.Fatalf("invalid level: status %d, stdout %q, stderr %q", status, &out, &stderr)
	}
}

func TestDebugOutputWritesPrivateLogInRequestedDirectory(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	dir := filepath.Join(t.TempDir(), "custom logs", "wifictl")
	var out, stderr bytes.Buffer
	args := []string{"--debug=2", "--debug-output=" + dir, "api", "openapi"}
	if status := (CLI{}).Run(t.Context(), args, nil, &out, &stderr); status != 0 || !json.Valid(out.Bytes()) {
		t.Fatalf("expected clean OpenAPI JSON, status=%d, stderr=%q", status, &stderr)
	}
	path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
	if filepath.Dir(path) != dir {
		t.Fatalf("expected log in %q, got %q", dir, &stderr)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("log is not private: %v, %v", info, err)
	}
	log, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(log), "start program=wifictl command=api level=2") {
		t.Fatalf("unexpected custom log: %s, %v", log, err)
	}
	if _, err := os.Stat(filepath.Join(state, "lancontrol", "logs")); !os.IsNotExist(err) {
		t.Fatalf("custom output also created the default log directory: %v", err)
	}
}

func TestDebugOutputRequiresDebugLevel(t *testing.T) {
	var out, stderr bytes.Buffer
	args := []string{"--debug-output", "stderr", "api", "openapi"}
	if status := (CLI{}).Run(t.Context(), args, nil, &out, &stderr); status == 0 || out.Len() != 0 ||
		!strings.Contains(stderr.String(), "--debug-output requires --debug") {
		t.Fatalf("expected a debug option error, status=%d, stdout size=%d, stderr=%q", status, out.Len(), &stderr)
	}
}
