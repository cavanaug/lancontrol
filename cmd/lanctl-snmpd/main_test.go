package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/version"
)

func TestCommandName(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		status      int
		stdout      string
		stderrStart string
	}{
		{name: "version", args: []string{"--version"}, stdout: "lanctl-snmpd " + version.Current() + "\n"},
		{name: "help", args: []string{"--help"}, stderrStart: "Usage of lanctl-snmpd:\n"},
		{name: "extra argument", args: []string{"unexpected"}, status: 2, stderrStart: "lanctl-snmpd: invalid arguments\n"},
		{name: "missing config flag", status: 2, stderrStart: "lanctl-snmpd: --config is required\n"},
		{name: "unreadable config", args: []string{"--config", filepath.Join(t.TempDir(), "missing.json")}, status: 2, stderrStart: "lanctl-snmpd: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status := run(t.Context(), tc.args, &stdout, &stderr)
			if status != tc.status || stdout.String() != tc.stdout || !strings.HasPrefix(stderr.String(), tc.stderrStart) ||
				(tc.stderrStart == "" && stderr.Len() != 0) {
				t.Fatalf("run(%v) = %d, stdout %q, stderr %q; want %d, stdout %q, stderr prefix %q",
					tc.args, status, stdout.String(), stderr.String(), tc.status, tc.stdout, tc.stderrStart)
			}
		})
	}
}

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
