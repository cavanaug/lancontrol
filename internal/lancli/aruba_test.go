package lancli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArubaHintRejectsBridgeSelectorBeforeAnyConnection(t *testing.T) {
	dir := t.TempDir()
	config, inv := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "inventory")
	if err := os.WriteFile(config, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inv, []byte("Host lab-ap\n    Uri ssh://admin@192.0.2.2/br-lan\n    Vendor Aruba\n    Model AP-515\n    Auth none\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", config)
	t.Setenv("LANCONTROL_INVENTORY", inv)
	t.Setenv("PATH", dir)
	for _, args := range [][]string{
		{"command", "--host", "lab-ap", "show", "device"},
		{"api", "get", "/device", "--schema", "wireless-v1", "--host", "lab-ap"},
		{"api", "get", "/interface-status", "--host", "lab-ap"},
	} {
		var out, stderr bytes.Buffer
		code := Run(t.Context(), args, nil, &out, &stderr, "test")
		got := out.String() + stderr.String()
		if code == 0 || !strings.Contains(got, "Aruba Instant requires a plain SSH URI") {
			t.Fatalf("%v: status=%d, %s", args, code, got)
		}
	}
}
