package wificli

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

type scopedSecretConfigAP struct {
	*secretConfigAP
	scopedReads int
	requested   string
}

func (*scopedSecretConfigAP) SupportsRunningWLANConfigSecrets() bool { return true }
func (a *scopedSecretConfigAP) RunningWLANConfigWithSecrets(_ context.Context, ssid string) (wireless.RunningConfig, error) {
	a.scopedReads++
	a.requested = ssid
	return a.config, a.err
}

func TestNamedWLANProtectedDisplayUsesScopedRead(t *testing.T) {
	client := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_SCOPE_KEY\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_SCOPE_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{29}, 64)))
	ap := &scopedSecretConfigAP{secretConfigAP: &secretConfigAP{runningConfigAP: &runningConfigAP{config: exampleCredentialConfig()}}}
	console := console{backend: ap, interactive: true}
	ssid := "Guest"
	body, err := console.runningConfigDisplay(t.Context(), []string{"--key-profile", "fixture"}, false, &ssid)
	if err != nil || ap.secretReads != 0 || ap.scopedReads != 1 || ap.requested != ssid ||
		!strings.Contains(body, "ascii 7 siv-v1:") || strings.Contains(body, "canary") || strings.Contains(body, "\nradio ") {
		t.Fatalf("protected display did not use the exact scoped read: %v", err)
	}
	for _, args := range [][]string{nil, {"plaintext"}, {"--key-profile", "unavailable"}} {
		body, err := console.runningConfigDisplay(t.Context(), args, false, &ssid)
		if err == nil || body != "" || ap.secretReads != 0 || ap.scopedReads != 1 {
			t.Fatal("unprotected or unresolvable scoped display reached the credential reader")
		}
	}
	forbidden := exampleCredentialConfig().WLANs[0]
	forbidden.SSID = "Other"
	ap.config.WLANs = append(ap.config.WLANs, forbidden)
	if body, err := console.runningConfigDisplay(t.Context(), []string{"--key-profile", "fixture"}, false, &ssid); err == nil || body != "" || ap.secretReads != 0 {
		t.Fatal("off-scope private response produced configuration output")
	}
	console.backend = ap.secretConfigAP
	if body, err := console.runningConfigDisplay(t.Context(), []string{"--key-profile", "fixture"}, false, &ssid); err == nil || body != "" || ap.secretReads != 0 {
		t.Fatal("unsupported scoped display fell back to whole-device credential reader")
	}
}
