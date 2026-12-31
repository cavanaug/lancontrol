package openwrt

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestShellEditorWLANCommitsThroughNativeReadback(t *testing.T) {
	d, native := newMutationFixture(t)
	d.bands = []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}
	native.config[0] = fixtureManagedConfig(mutationFixtureKey, "guest")
	native.runtime[0] = fixtureManagedRuntime("guest")
	f := &editorWLANFixture{mutationFixture: native}
	d.session = f
	cli := wificli.CLI{Connect: func(context.Context, wificli.Target) (wireless.Backend, error) {
		// Use the actual write and inventory services without the ancillary
		// connect visual's station, survey, or release lookups.
		return struct {
			wireless.Backend
			wireless.WLANReader
			wireless.Mutator
		}{d, d, d}, nil
	}}
	invoke := func(input string) (string, string, int) {
		var out, stderr bytes.Buffer
		rc := cli.Run(t.Context(), []string{"shell", "connect", "fixture"}, strings.NewReader(input), &out, &stderr)
		return out.String(), stderr.String(), rc
	}
	const stage = "configure session\nwlan \"fixture's guest\"\nvlan 40\nexit\nend\nshow pending\n"
	out, diagnostic, rc := invoke(stage + "commit --dry-run\nabort\nexit\n")
	if rc != 0 || f.writes != 0 || !strings.Contains(out, "Pending: wlan.update fixture's guest;") ||
		!strings.Contains(out, "Preview: wlan.update fixture's guest;") || !strings.Contains(out, "VLAN 40; passphrase: preserve") {
		t.Fatalf("preview failed or sent a write: %s", diagnostic)
	}
	_, diagnostic, rc = invoke(stage + "commit\ncommit\n")
	if rc != 1 || f.writes != 1 || !strings.Contains(diagnostic, "no pending change") {
		t.Fatalf("commit did not apply once and consume the draft: %s", diagnostic)
	}
	if payload := f.payload(); !slices.Equal(payload, []wlanEdit{{Section: fixtureBSS, Option: "network", Value: "iot"}}) {
		t.Fatal("transaction touched settings other than the WLAN network binding")
	}
	wlans, err := d.WLANs(t.Context())
	if err != nil || len(wlans) != 1 || wlans[0].VLAN == nil || *wlans[0].VLAN != 40 ||
		wlans[0].Security != wireless.WPA2 || !slices.Equal(wlans[0].Bands, []wireless.Band{wireless.Band5GHz}) {
		t.Fatalf("typed native readback did not report the scoped VLAN change: %v", err)
	}
	out, diagnostic, rc = invoke(stage + "commit\nexit\n")
	if rc != 0 || f.writes != 1 || !strings.Contains(out, "No changes needed.") || strings.Contains(out+diagnostic, mutationFixtureKey) {
		t.Fatalf("reapply was not a redacted no-op: %s", diagnostic)
	}
}

type editorWLANFixture struct {
	*mutationFixture
	writes int
}

func (f *editorWLANFixture) Command(ctx context.Context, label, command string) (string, error) {
	switch command {
	case snapshotCommand:
		network := "guest"
		if f.writes != 0 {
			network = "iot"
		}
		return `{"config":{"radio1":{"type":"wifi-device","band":"5g"},"` + fixtureBSS +
			`":{"type":"wifi-iface","device":"radio1","mode":"ap","ssid":"fixture's guest","encryption":"psk2","credential_count":1,"network":["` + network +
			`"]}},"status":` + f.runtime[0] + `}`, nil
	case "LC_ALL=C iw dev":
		return radioFixtureIW, nil
	case vlanObservationCommand:
		return "br-lan.40 | 40 | br-lan\nbr-lan.50 | 50 | br-lan\n" + vlanObservationSeparator +
			`{"interface":[{"interface":"iot","up":true,"device":"br-lan.40"},{"interface":"guest","up":true,"device":"br-lan.50"}]}`, nil
	}
	return f.mutationFixture.Command(ctx, label, command)
}

func (f *editorWLANFixture) RunTransaction(ctx context.Context, label, bootID, command string, verify func(context.Context, string)) (string, error) {
	f.writes++
	// Independent fixture replies are consumed by the driver's in-transaction
	// saved and running readbacks (not by the mutation request generator).
	f.config = []string{fixtureManagedConfig(mutationFixtureKey, "iot")}
	f.runtime = []string{fixtureManagedRuntime("iot")}
	return f.mutationFixture.RunTransaction(ctx, label, bootID, command, verify)
}

func TestShellEditorRadioUsesNativeGuardAndReadback(t *testing.T) {
	d, native := newRadioFixture(t)
	d.bands = []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}
	d.radioIDs = []string{"radio0", "radio1"}
	f := &editorRadioFixture{radioFixture: native}
	d.session = f
	cli := wificli.CLI{Connect: func(context.Context, wificli.Target) (wireless.Backend, error) {
		return struct {
			wireless.Backend
			wireless.RadioReader
			wireless.Mutator
		}{d, d, d}, nil
	}}
	invoke := func(input string) (string, string, int) {
		var out, stderr bytes.Buffer
		rc := cli.Run(t.Context(), []string{"shell", "connect", "fixture"}, strings.NewReader(input), &out, &stderr)
		return out.String(), stderr.String(), rc
	}
	const enter = "configure session\nradio 5ghz\n"
	_, diagnostic, rc := invoke(enter + "channel auto\ncommit\n")
	if rc != 1 || f.writeCommand != "" || !strings.Contains(diagnostic, "outside the supported write scope") {
		t.Fatalf("unsupported auto channel did not stop at the driver: %s", diagnostic)
	}
	const stage = enter + "channel 40\nchannel width 40\nend\nshow pending\n"
	out, diagnostic, rc := invoke(stage + "commit --dry-run\nabort\nexit\n")
	if rc != 0 || f.writeCommand != "" || !strings.Contains(out, "Preview: radio.update radio1; channel 40, width 40 MHz") {
		t.Fatalf("radio preview failed or sent a write: %s", diagnostic)
	}
	f.saved = strings.Replace(radioFixtureConfig, `"channel":"36","htmode":"HE80"`, `"channel":"40","htmode":"HE40"`, 1)
	out, diagnostic, rc = invoke(stage + "commit\ncommit\n")
	if rc != 1 || !strings.Contains(diagnostic, "no pending change") || !strings.Contains(out, "Change committed.") ||
		!strings.Contains(f.writeCommand, `"radio1", "channel", "40"`) || !strings.Contains(f.writeCommand, `"radio1", "htmode", "HE40"`) ||
		strings.Contains(f.writeCommand, `"radio0", "channel"`) {
		t.Fatalf("radio apply did not write the scoped change and consume the draft: %s", diagnostic)
	}
	radios, err := d.Radios(t.Context())
	if err != nil || len(radios) != 2 || radios[0].Config.Channel != "11" || radios[0].Config.Width != "HE20" ||
		radios[1].Config.Channel != "40" || radios[1].Config.Width != "HE40" || radios[1].Channel == nil || *radios[1].Channel != 40 ||
		radios[1].WidthMHz == nil || *radios[1].WidthMHz != 40 {
		t.Fatalf("native radio readback did not match intended settings: %+v, %v", radios, err)
	}
}

type editorRadioFixture struct{ *radioFixture }

func (f *editorRadioFixture) Command(ctx context.Context, label, command string) (string, error) {
	switch command {
	case snapshotCommand:
		config := f.config
		if f.writeCommand != "" {
			config = f.saved
		}
		return `{"config":` + config + `,"status":` + f.runtime + `}`, nil
	case phyInfoCommand("phy0"):
		return "		* 2462 MHz [11] (20.0 dBm)", nil
	case phyInfoCommand("phy1"):
		return f.channels, nil
	}
	return f.radioFixture.Command(ctx, label, command)
}
