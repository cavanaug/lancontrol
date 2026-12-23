package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/wificli"
)

func TestDebugLogsRejectedOpenWrtConnectionWithoutCredentials(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var out, stderr bytes.Buffer
	cli := wificli.CLI{Connect: connectAP}
	args := []string{"--debug", "1", "api", "get", "/device", "--host", "ssh://fixture-user:fixture-password@ap.example:2222"}
	if status := cli.Run(t.Context(), args, nil, &out, &stderr); status != 1 || !json.Valid(out.Bytes()) {
		t.Fatalf("expected a JSON error, status %d, stdout %s", status, &out)
	}
	path := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Debug log: "))
	log, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(log), `target=ssh://ap.example:2222 driver="OpenWrt wireless" outcome=failed`) ||
		strings.Contains(string(log), "fixture-") {
		t.Fatalf("unexpected connection log: %s, %v", log, err)
	}
}

func TestDebugLogsAPModelBoardAndFirmware(t *testing.T) {
	var out, stderr bytes.Buffer
	cli := wificli.CLI{Connect: connectAP}
	replay := filepath.Join("..", "..", "internal", "drivers", "wireless", "omada", "testdata", "eap773-v2")
	args := []string{"--debug", "1", "--debug-output", "stderr", "api", "get", "/device", "--replay", replay}
	if status := cli.Run(t.Context(), args, nil, &out, &stderr); status != 0 || !json.Valid(out.Bytes()) {
		t.Fatalf("expected a JSON reply, status %d, stdout %s, stderr %s", status, &out, &stderr)
	}
	if !strings.Contains(stderr.String(), `driver="Omada replay" vendor="TP-Link" model="EAP773" board="2.0" firmware="1.0.0 Build 20251203 Rel. 57193(5553)"`) ||
		strings.Contains(stderr.String(), "boot=") {
		t.Fatalf("unexpected identity in debug log: %s", &stderr)
	}
}
