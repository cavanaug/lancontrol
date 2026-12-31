package openwrt

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestCatalystRadioSessionUsesGuardedOpenWrtApply(t *testing.T) {
	config := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(config, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", config)
	d, f := newRadioFixture(t)
	f.saved = strings.ReplaceAll(strings.ReplaceAll(f.config, `"channel":"36"`, `"channel":"40"`), `"HE80"`, `"HE40","txpower":"18"`)
	f.actual = "\ttxpower 18.00 dBm\n"
	ap := catalystRadioFixture{catalystRadioDevice: d}
	cli := wificli.CLI{Connect: func(context.Context, wificli.Target) (wireless.Backend, error) { return ap, nil }}
	const commands = "connect fixture\nconfigure session\nradio 5ghz\nchannel 40\nchannel width 40\ntx-power 18\nexit\n"
	run := func(t *testing.T, end string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		if rc := cli.Run(t.Context(), []string{"shell"}, strings.NewReader(commands+end), &out, &stderr); rc != 0 {
			t.Fatalf("radio session failed: %s", stderr.String())
		}
		return out.String()
	}
	preview := run(t, "commit --dry-run\nabort\nexit\n")
	if f.writeCommand != "" || !strings.Contains(preview, "channel 40, width 40 MHz, power 18 dBm") {
		t.Fatal("radio preview did not describe the complete edit or attempted a native write")
	}
	applied := run(t, "commit\nexit\n")
	for _, option := range []string{`"radio1", "channel", "40"`, `"radio1", "htmode", "HE40"`, `"radio1", "txpower", "18"`} {
		if !strings.Contains(f.writeCommand, option) {
			t.Fatalf("guarded native write omitted %s", option)
		}
	}
	if !strings.Contains(applied, "Change committed.") || strings.Contains(f.writeCommand, `c.set("wireless", "radio0"`) ||
		!strings.Contains(f.iw, "40 (5200 MHz), width: 40 MHz") || !strings.Contains(f.iw, "11 (2462 MHz), width: 20 MHz") {
		t.Fatal("applied state or unaffected radio did not match the native fixture readback")
	}
	f.config, f.writeCommand = f.saved, ""
	if reapplied := run(t, "commit\nexit\n"); f.writeCommand != "" || !strings.Contains(reapplied, "No changes needed.") {
		t.Fatal("reapplying the same radio configuration was not a no-op")
	}
}

// Expose the radio inventory used to select a band while leaving preview,
// guarded apply, and independent saved/running verification to the driver.
type catalystRadioDevice = Device

type catalystRadioFixture struct{ *catalystRadioDevice }

func (f catalystRadioFixture) Capabilities(ctx context.Context) (wireless.Capabilities, error) {
	caps, err := f.catalystRadioDevice.Capabilities(ctx)
	caps.WLANs, caps.Clients, caps.Survey = false, false, false
	return caps, err
}

func (catalystRadioFixture) Radios(context.Context) ([]wireless.Radio, error) {
	return []wireless.Radio{{ID: "radio0", Band: wireless.Band2GHz}, {ID: "radio1", Band: wireless.Band5GHz}}, nil
}
