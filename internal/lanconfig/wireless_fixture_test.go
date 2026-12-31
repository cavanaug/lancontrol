package lanconfig_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestWirelessSectionImportsProtectedWLANWithoutDisclosure(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_TEST_BACKUP_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_TEST_BACKUP_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{57}, 64)))
	const canary = `synthetic "WLAN secret" canary`
	source := &wirelessConfigFixture{credential: canary, vlan: 50}
	target := &wirelessConfigFixture{credential: canary, vlan: 30}
	bind := func(ap *wirelessConfigFixture) []lanconfig.Domain {
		t.Helper()
		c, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{Host: "fixture"}, nil, io.Discard, io.Discard, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return []lanconfig.Domain{c.RunningConfigDomain("")}
	}
	from, to := bind(source), bind(target)
	var out, stderr bytes.Buffer
	if err := lanconfig.Show(t.Context(), &out, from); err != nil || source.secretReads != 0 ||
		strings.Contains(out.String(), "canary") || !strings.Contains(out.String(), "<redacted>") {
		t.Fatalf("sanitized display failed or read secrets: %v", err)
	}
	path := filepath.Join(dir, "wifi.conf")
	out.Reset()
	if err := lanconfig.Export(t.Context(), &out, &stderr, path, from); err != nil || stderr.Len() != 0 || source.secretReads != 1 {
		t.Fatalf("protected export failed: %v %s", err, &stderr)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("ascii 7 siv-v1:")) || bytes.Contains(data, []byte("canary")) || bytes.Contains(data, []byte("wireless backup v3")) {
		t.Fatal("protected export leaked the credential or legacy wrapper")
	}
	out.Reset()
	if err := lanconfig.Restore(t.Context(), &out, path, to, false); err != nil || target.vlan != 30 || target.writes != 0 || strings.Contains(out.String(), "canary") || !strings.Contains(out.String(), "planned") {
		t.Fatalf("nonmutating preview failed or disclosed secrets: %v %s", err, &out)
	}
	if err := lanconfig.Restore(t.Context(), io.Discard, path, to, true); err != nil || target.vlan != 50 || target.credential != canary || target.writes != 1 {
		t.Fatalf("guarded restore failed: %v", err)
	}
	out.Reset()
	if err := lanconfig.Restore(t.Context(), &out, path, to, true); err != nil || target.writes != 1 || !strings.Contains(out.String(), "No changes") {
		t.Fatalf("reapply was not a no-op: %v %s", err, &out)
	}
}

func TestUnifiedDisplayDefaultsToProtectedWhenConfigured(t *testing.T) {
	client := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_TEST_SHOW_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_TEST_SHOW_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{32}, 64)))
	ap := &wirelessConfigFixture{credential: "synthetic display secret", vlan: 40}
	var out bytes.Buffer
	console, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{Host: "fixture"}, nil, &out, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer console.Close()
	show := func(args ...string) error {
		out.Reset()
		return lanconfig.Show(t.Context(), &out, []lanconfig.Domain{console.RunningConfigDisplayDomain(args)})
	}
	if err := show(); err != nil || ap.secretReads != 1 || !strings.Contains(out.String(), "ascii 7 siv-v1:") || strings.Contains(out.String(), ap.credential) {
		t.Fatalf("default display did not protect the key: %v", err)
	}
	if err := show("sanitized"); err != nil || ap.secretReads != 1 || !strings.Contains(out.String(), "<redacted>") {
		t.Fatalf("sanitized display did not avoid the key read: %v", err)
	}
	if err := show("plaintext"); err == nil || ap.secretReads != 1 || out.Len() != 0 {
		t.Fatal("noninteractive plaintext display was not rejected before reading")
	}
	showWLAN := func(args ...string) error {
		out.Reset()
		return lanconfig.Show(t.Context(), &out, []lanconfig.Domain{console.RunningWLANConfigDisplayDomain(args, "Guest")})
	}
	if err := showWLAN("sanitized"); err != nil || ap.secretReads != 1 || !strings.Contains(out.String(), "<redacted>") || strings.Contains(out.String(), "\nradio ") {
		t.Fatalf("sanitized WLAN selector did not isolate the WLAN without fetching credentials: %v", err)
	}
	if err := showWLAN("plaintext"); err == nil || ap.secretReads != 1 || out.Len() != 0 {
		t.Fatal("WLAN selector bypassed the interactive plaintext guard")
	}
	if err := showWLAN("--key-profile", "fixture"); err == nil || ap.secretReads != 1 || out.Len() != 0 {
		t.Fatal("WLAN selector fell back to a whole-device key read without a scoped reader")
	}
}

func TestProtectedDualBandBackupRestoresOneProfile(t *testing.T) {
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_TEST_DUAL_BAND_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_TEST_DUAL_BAND_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{63}, 64)))
	const canary = "synthetic dual band fixture key"
	source := &wirelessConfigFixture{credential: canary, vlan: 50, twoRadios: true, dualBand: true}
	target := &wirelessConfigFixture{credential: canary, vlan: 50, twoRadios: true}
	bind := func(ap *wirelessConfigFixture) []lanconfig.Domain {
		t.Helper()
		console, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{}, nil, io.Discard, io.Discard, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(console.Close)
		return []lanconfig.Domain{console.RunningConfigDomain("")}
	}
	path := filepath.Join(dir, "dual-band.cfg")
	if err := lanconfig.Export(t.Context(), io.Discard, io.Discard, path, bind(source)); err != nil {
		t.Fatal(err)
	}
	artifact, err := os.ReadFile(path)
	if err != nil || bytes.Count(artifact, []byte("\nwlan ")) != 1 || bytes.Count(artifact, []byte("set-key ascii 7 ")) != 1 || bytes.Contains(artifact, []byte(canary)) {
		t.Fatal("backup did not preserve one protected WLAN policy")
	}
	to := bind(target)
	var out bytes.Buffer
	if err := lanconfig.Restore(t.Context(), &out, path, to, false); err != nil || target.writes != 0 || target.dualBand || !strings.Contains(out.String(), "2.4ghz,5ghz") || strings.Contains(out.String(), canary) {
		t.Fatalf("dual-band dry run did not describe both bands without changing anything: %v", err)
	}
	if err := lanconfig.Restore(t.Context(), io.Discard, path, to, true); err != nil || !target.dualBand || target.writes != 1 || target.vlan != 50 || target.credential != canary {
		t.Fatalf("dual-band fixture restore did not converge: %v", err)
	}
	out.Reset()
	if err := lanconfig.Restore(t.Context(), &out, path, to, true); err != nil || target.writes != 1 || !strings.Contains(out.String(), "No changes") {
		t.Fatalf("dual-band fixture reapply was not a no-op: %v", err)
	}
	if err := lanconfig.Export(t.Context(), io.Discard, io.Discard, path, to); err != nil {
		t.Fatal(err)
	}
	readback, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(artifact, readback) {
		t.Fatal("restored dual-band fixture did not produce the same backup")
	}
}

type wirelessConfigFixture struct {
	credential  string
	vlan        int
	secretReads int
	writes      int
	twoRadios   bool
	dualBand    bool
}

func (*wirelessConfigFixture) Close() {}
func (*wirelessConfigFixture) Device(context.Context) (wireless.Device, error) {
	return wireless.Device{Model: "Fixture"}, nil
}

func (a *wirelessConfigFixture) Capabilities(context.Context) (wireless.Capabilities, error) {
	caps := wireless.Capabilities{ChangeSetWrite: true, WLANWrite: true, Bands: []wireless.Band{wireless.Band5GHz}}
	if a.twoRadios {
		caps.Bands = append(caps.Bands, wireless.Band2GHz)
	}
	return caps, nil
}

func (*wirelessConfigFixture) SupportsRunningConfig() bool { return true }

func (a *wirelessConfigFixture) RunningConfig(context.Context) (wireless.RunningConfig, error) {
	config := wireless.RunningConfig{
		Radios: []wireless.RunningRadioConfig{{ID: "radio1", Band: wireless.Band5GHz}},
		WLANs: []wireless.RunningWLANConfig{{ID: "guest", SSID: "Guest", RadioID: "radio1", Security: wireless.WPA2, VLAN: new(a.vlan),
			CredentialCount: new(1), CredentialPolicyKnown: true}},
	}
	if a.twoRadios {
		config.Radios = append(config.Radios, wireless.RunningRadioConfig{ID: "radio0", Band: wireless.Band2GHz})
	}
	if a.dualBand {
		other := config.WLANs[0]
		other.RadioID = "radio0"
		config.WLANs = append(config.WLANs, other)
	}
	return config, nil
}

func (a *wirelessConfigFixture) RunningConfigWithSecrets(ctx context.Context) (wireless.RunningConfig, error) {
	a.secretReads++
	config, err := a.RunningConfig(ctx)
	for i := range config.WLANs {
		config.WLANs[i].Credentials = []wireless.RunningCredential{{ID: "shared", Passphrase: a.credential}}
	}
	return config, err
}

func (a *wirelessConfigFixture) PreviewChangeSet(_ context.Context, ops []changeset.Operation[wireless.Mutation]) (changeset.Preview, error) {
	if len(ops) != 1 || ops[0].Mutation.Operation != wireless.UpdateWLAN {
		return changeset.Preview{}, wireless.OperationFailed("fixture expected a single WLAN update")
	}
	wlan := ops[0].Mutation.WLAN
	if *wlan.VLAN == a.vlan && wlan.Credentials[0].Passphrase == a.credential && (len(wlan.Bands) == 2) == a.dualBand {
		return changeset.Preview{Baseline: a.vlan, Steps: []changeset.Step{{Step: ops[0].Step, Status: "unchanged"}}}, nil
	}
	return changeset.Preview{Baseline: a.vlan, Steps: []changeset.Step{{Step: ops[0].Step, Status: "planned"}}}, nil
}

func (a *wirelessConfigFixture) CommitChangeSet(_ context.Context, ops []changeset.Operation[wireless.Mutation], plan *changeset.Preview) (changeset.Result, error) {
	if plan.Baseline != a.vlan || len(ops) != 1 || plan.Steps[0].Status != "planned" {
		return changeset.Result{}, wireless.Conflict("stale_fixture", "fixture preview is stale")
	}
	a.writes++
	wlan := ops[0].Mutation.WLAN
	a.vlan, a.credential = *wlan.VLAN, wlan.Credentials[0].Passphrase
	a.dualBand = len(wlan.Bands) == 2
	return changeset.Result{Attempted: true, Steps: []changeset.Step{{Step: ops[0].Step, Status: "verified"}}}, nil
}
