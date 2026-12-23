package switchcli

import (
	"bytes"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switchclient"
)

func TestBootSelectionRoutes(t *testing.T) {
	for _, tc := range []struct {
		path, command, resource, body string
	}{
		{"/boot/firmware", "system", "boot_firmware", `{"next_boot":"image2"}`},
		{"/boot/configuration", "startup-config", "boot_configuration", `{"next_boot":"config2"}`},
	} {
		if _, _, err := findAPIRoute("GET", tc.path); err != nil {
			t.Error(err)
		}
		request, err := decodeTestIntent("PATCH", tc.path, tc.body)
		if err != nil || request.Resource != tc.resource {
			t.Fatalf("patch %s: %v (%v)", tc.path, request, err)
		}
		if _, err := decodeTestIntent("PATCH", tc.path, `{"next_boot":"native/value"}`); err == nil {
			t.Errorf("patch %s accepted a native value", tc.path)
		}
		if _, err := parseSessionMutation("PATCH", tc.path, []byte(tc.body), false); !errors.Is(err, switchclient.ErrUnsupported) {
			t.Errorf("session stage %s: got %v, want unsupported", tc.path, err)
		}
		selection := "config2:"
		if tc.command == "system" {
			selection = "image2:"
		}
		parsed, err := parseCommandMutation([]string{"boot", tc.command, selection})
		if err != nil || parsed.Resource != request.Resource {
			t.Errorf("boot %s %s: %v (%v)", tc.command, selection, parsed, err)
		}
	}
	for _, words := range [][]string{
		{"boot", "system", "image2"},
		{"boot", "system", "image:"},
		{"boot", "system", "image2:/firmware.bin"},
		{"boot", "startup-config", "config2"},
		{"boot", "startup-config", "config:"},
		{"boot", "startup-config", "config2:/backup.cfg"},
	} {
		if _, err := parseBootCommand(words); err == nil {
			t.Errorf("shell accepted invalid boot target %q", words[2])
		}
	}
	for _, old := range []string{"slot1", "slot2"} {
		if _, err := parseBootCommand([]string{"boot", "startup-config", old + ":"}); err == nil {
			t.Errorf("shell accepted obsolete identifier %q", old)
		}
		if _, err := decodeTestIntent("PATCH", "/boot/configuration", `{"next_boot":"`+old+`"}`); err == nil {
			t.Errorf("API accepted obsolete identifier %q", old)
		}
	}
}

func TestConfigurationBootAPIAndConsole(t *testing.T) {
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	fixture.nextConfigSlot = "1"
	server := httptest.NewServer(fixture)
	defer server.Close()
	const path = "/boot/configuration"
	connection := []string{"--host", server.URL, "--username", "fixture"}
	body := `{"next_boot":"config2"}`
	response, _, err := callAPI(t, "patch", path, "", append(connection, "--data", body, "--dry-run")...)
	data, _ := response["data"].(map[string]any)
	if err != nil || data["would_change"] != true || fixture.writeCount() != 0 {
		t.Fatalf("configuration slot preview: %v, %v", response, err)
	}
	if _, _, err := callAPI(t, "get", path, "", append(connection, "--verified-only")...); err == nil {
		t.Fatal("verified-only exposes fixture-qualified boot selection")
	}
	var consoleOut bytes.Buffer
	args := append(append([]string{}, connection...), "show", "configuration", "slots")
	if err := runCommand(t.Context(), args, nil, &consoleOut, &consoleOut); err != nil ||
		!strings.Contains(consoleOut.String(), "Configuration slots: config1:, config2:\nCurrent slot: config1:\nNext-boot slot: config1:") {
		t.Fatalf("console read: %q, %v", &consoleOut, err)
	}
	consoleOut.Reset()
	if err := runCommand(t.Context(), append(connection, "show", "capabilities"), nil, &consoleOut, &consoleOut); err != nil ||
		!strings.Contains(consoleOut.String(), "boot startup-config {config1:|config2:} (switchctl extension)") {
		t.Fatalf("console help: %q, %v", &consoleOut, err)
	}
	response, _, err = callAPI(t, "patch", path, "", append(connection, "--data", body, "--apply")...)
	data, _ = response["data"].(map[string]any)
	after, _ := data["after"].(map[string]any)
	if err != nil || data["changed"] != true || after["next_boot"] != "config2" || after["current"] != "config1" || fixture.writeCount() != 1 {
		t.Fatalf("configuration slot apply: %v, %v", response, err)
	}
}
