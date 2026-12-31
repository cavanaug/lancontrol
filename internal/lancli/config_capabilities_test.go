package lancli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

type displayOnlyAP struct{ reads int }

func (*displayOnlyAP) Close() {}
func (*displayOnlyAP) Device(context.Context) (wireless.Device, error) {
	return wireless.Device{Vendor: "Aruba", Model: "AP-515"}, nil
}
func (*displayOnlyAP) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{}, nil
}
func (*displayOnlyAP) SupportsRunningConfig() bool { return true }
func (ap *displayOnlyAP) RunningConfig(context.Context) (wireless.RunningConfig, error) {
	ap.reads++
	return wireless.RunningConfig{Radios: []wireless.RunningRadioConfig{{ID: "radio0", Band: wireless.Band5GHz}}}, nil
}

func TestDisplayOnlyRunningConfigDoesNotAdvertiseOrAttemptCopy(t *testing.T) {
	ap := &displayOnlyAP{}
	var out bytes.Buffer
	console, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{Host: "fixture", VerifiedOnly: true}, nil, &out, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer console.Close()
	s := bindSession(&device{Wireless: console}, &out, io.Discard)
	if !slices.Contains(s.commands(), "show running-config") {
		t.Fatal("display not advertised")
	}
	for _, name := range s.commands() {
		if strings.HasPrefix(name, "copy ") {
			t.Errorf("advertised unavailable copy: %s", name)
		}
	}
	path := filepath.Join(t.TempDir(), "existing.cfg")
	if err := os.WriteFile(path, []byte("preserve me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range [][]string{
		{"copy", "running-config", "client:" + path},
		{"copy", "client:" + path, "running-config", "--apply"},
	} {
		if err := s.execute(t.Context(), cmd); err == nil || out.Len() != 0 || ap.reads != 0 {
			t.Fatalf("unsupported copy was not rejected before reads: %v; output=%q reads=%d", err, out.String(), ap.reads)
		}
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != "preserve me\n" {
		t.Fatalf("rejected copy modified the backup: %v", err)
	}
	for _, cmd := range []string{"show running-config", "show running-config sanitized"} {
		out.Reset()
		if err := s.execute(t.Context(), strings.Fields(cmd)); err != nil || !strings.Contains(out.String(), "radio 5ghz") {
			t.Errorf("%s: output=%q err=%v", cmd, out.String(), err)
		}
	}
	out.Reset()
	if err := s.execute(t.Context(), []string{"show", "running-config", "--key-profile", "unavailable"}); err == nil || !strings.Contains(err.Error(), "credential") || out.Len() != 0 || ap.reads != 2 {
		t.Fatalf("unguarded profile request: output=%q reads=%d err=%v", out.String(), ap.reads, err)
	}
}
