package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckConfigDoesNotBindOrWriteState(t *testing.T) {
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "snmpd.json")
	t.Setenv("FIXTURE_SWITCH_PASSWORD", "fixture-password")
	t.Setenv("FIXTURE_COMMUNITY", "fixture-only")
	data := fmt.Sprintf(`{
  "state_dir": %q,
  "targets": [{
    "id": "test",
    "listen": %q,
    "switch": {"host": "switch.invalid", "password_env": "FIXTURE_SWITCH_PASSWORD"},
    "snmp": {"v2c": {"enabled": true, "community_env": "FIXTURE_COMMUNITY"}}
  }]
}`, dir, socket.LocalAddr().String())
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	status := run(t.Context(), []string{"--check-config", "--config", path}, &stdout, &stderr)
	if status != 0 || !strings.Contains(stdout.String(), "configuration valid (1 targets)") {
		t.Fatalf("check-config status=%d, output=%q, error=%q", status, stdout.String(), stderr.String())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("check-config modified the state directory: %v, %v", entries, err)
	}
}
