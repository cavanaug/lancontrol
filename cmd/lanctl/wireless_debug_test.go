package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/lancli"
)

func TestDebugLogsRejectedOpenWrtConnectionWithoutCredentials(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var out, stderr bytes.Buffer
	args := []string{"--debug", "1", "api", "get", "/device", "--schema", "wireless-v1", "--host", "ssh://fixture-user:fixture-password@ap.example:2222"}
	if status := lancli.Run(t.Context(), args, nil, &out, &stderr, "fixture"); status != 1 || !json.Valid(out.Bytes()) {
		t.Fatalf("expected a JSON error, status %d, stdout %s", status, &out)
	}
	path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
	log, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(log), "ssh/qualify") ||
		!strings.Contains(string(log), `driver="OpenWrt wireless" outcome=failed`) ||
		strings.Contains(string(log), "fixture-") || strings.Contains(string(log), "ap.example") {
		t.Fatalf("unexpected connection log: %s, %v", log, err)
	}
}

func TestDebugLogsAPModelBoardAndFirmware(t *testing.T) {
	var out, stderr bytes.Buffer
	replay := filepath.Join("..", "..", "internal", "drivers", "wireless", "omada", "testdata", "eap773-v2")
	args := []string{"--debug", "1", "--debug-output", "stderr", "api", "get", "/device", "--schema", "wireless-v1", "--replay", replay}
	if status := lancli.Run(t.Context(), args, nil, &out, &stderr, "fixture"); status != 0 || !json.Valid(out.Bytes()) {
		t.Fatalf("expected a JSON reply, status %d, stdout %s, stderr %s", status, &out, &stderr)
	}
	if !strings.Contains(stderr.String(), `driver="Omada replay" vendor="TP-Link" model="EAP773" board="2.0" firmware="1.0.0 Build 20251203 Rel. 57193(5553)"`) ||
		strings.Contains(stderr.String(), "boot=") {
		t.Fatalf("unexpected identity in debug log: %s", &stderr)
	}
}
