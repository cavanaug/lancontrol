package wificli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestCLIResolvesInventoryTargets(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("PATH", t.TempDir())
	if err := os.Mkdir(filepath.Join(config, "lancontrol"), 0700); err != nil {
		t.Fatal(err)
	}
	const body = `devices:
  office:
    host: ssh://root@ap.example.test:2222
  switch:
    host: https://switch.example.test
    password: ENC[fixture]
sops:
  mac: ENC[fixture]
`
	if err := os.WriteFile(filepath.Join(config, "lancontrol", "config.yaml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"connect", "office", "operator"},
		{"command", "--host", "office", "--username", "operator", "show", "device"},
		{"api", "GET", "/device", "--host", "office", "--username", "operator"},
	} {
		cli := CLI{Connect: func(_ context.Context, target Target) (wireless.Backend, error) {
			want := Target{Host: "ssh://operator@ap.example.test:2222", Username: "operator"}
			if target != want {
				t.Fatalf("%v: got target %+v, want %+v", args, target, want)
			}
			return &consoleAP{}, nil
		}}
		var out, stderr bytes.Buffer
		if status := cli.Run(t.Context(), args, strings.NewReader("exit\n"), &out, &stderr); status != 0 {
			t.Fatalf("%v failed: %d: %s %s", args, status, &out, &stderr)
		}
	}
}
