package arubainstant

import (
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/wificli"
)

func TestArubaRunningDisplayDefaultsToProtectedLocalMPSK(t *testing.T) {
	ap, f := keyStock(t)
	f.networks = strings.Replace(exampleNetworks, "2.4ghz,5ghz", "5ghz", 1)
	f.extra[runningProfileRead] = strings.NewReplacer(":all", ":5.0", ":wpa2-psk-aes", ":mpsk-local", "MPSK-local             :Disabled", "MPSK-local             :Enabled").Replace(runningDetails)
	f.extra[instantRunningWLANConfig] = "version " + instantConfigVersion + "\nwlan ssid-profile secure\n essid Test Lab\n opmode mpsk-local\n rf-band 5.0\n mpsk-local example"
	const filter = ` | include ^(wlan[[:blank:]]|[[:blank:]]+(essid|opmode|mpsk-local|mpsk-local-passphrase|wpa-passphrase|vlan|rf-band)[[:blank:]])`
	const native = "wlan ssid-profile secure\n essid Test Lab\n opmode mpsk-local\n rf-band 5.0\n mpsk-local example\nwlan access-rule lan\n vlan 1\nwlan access-rule iot\n vlan 40\nwlan mpsk-local example\n mpsk-local-passphrase k1 First-Synthetic-Key lan\n mpsk-local-passphrase k2 Second-Synthetic-Key iot"
	f.extra["show running-config no-encrypt"+filter] = native
	f.extra["show running-config"+filter] = strings.NewReplacer("First-Synthetic-Key", strings.Repeat("ab", 24), "Second-Synthetic-Key", strings.Repeat("cd", 32)).Replace(native)
	client := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_TEST_ARUBA_BACKUP_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_TEST_ARUBA_BACKUP_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{29}, 64)))
	console, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{VerifiedOnly: true}, nil, io.Discard, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(console.Close)
	var out bytes.Buffer
	f.commands = nil
	if err := lanconfig.Show(t.Context(), &out, []lanconfig.Domain{console.RunningConfigDisplayDomain(nil)}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.commands, []string{showMode, showAPs, showNetwork, "show running-config" + filter, runningRFAudit, "show running-config no-encrypt" + filter}) {
		t.Fatalf("protected running-config repeated native reads: %d commands", len(f.commands))
	}
	if !strings.Contains(out.String(), "security wpa wpa2 ppsk") || !strings.Contains(out.String(), "key 1 vlan 1 set-key ascii 7 ") || !strings.Contains(out.String(), "key 2 vlan 40 set-key ascii 7 ") || strings.Contains(out.String(), "Synthetic-Key") {
		t.Fatal("default display did not include the protected PPSK credentials and bindings")
	}
	f.commands = nil
	out.Reset()
	if err := lanconfig.Show(t.Context(), &out, []lanconfig.Domain{console.RunningConfigDisplayDomain([]string{"sanitized"})}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "security wpa wpa2 ppsk") || !strings.Contains(out.String(), "credential-vlan 40") || slices.Contains(f.commands, "show running-config no-encrypt"+filter) || strings.Contains(out.String(), "set-key") {
		t.Fatal("sanitized display omitted PPSK metadata or requested plaintext keys")
	}
	// A changed role or a masked value in the private view must not render
	// a plausible but wrong credential-bearing configuration.
	for _, variant := range []string{
		strings.Replace(native, "Second-Synthetic-Key iot", "Second-Synthetic-Key lan", 1),
		strings.Replace(native, "Second-Synthetic-Key", strings.Repeat("cd", 32), 1),
	} {
		f.extra["show running-config no-encrypt"+filter] = variant
		out.Reset()
		if err := lanconfig.Show(t.Context(), &out, []lanconfig.Domain{console.RunningConfigDisplayDomain(nil)}); err == nil || out.Len() != 0 || strings.Contains(err.Error(), "Synthetic-Key") {
			t.Fatal("inconsistent credential read did not fail closed")
		}
	}
}

func TestArubaPrivateProjectionThroughProtectedCopy(t *testing.T) {
	ap, f := keyStock(t)
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_TEST_ARUBA_BACKUP_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_TEST_ARUBA_BACKUP_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{29}, 64)))
	console, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{VerifiedOnly: true}, nil, io.Discard, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(console.Close)
	domains := []lanconfig.Domain{console.RunningConfigDomain("")}
	var display bytes.Buffer
	if err := lanconfig.Show(t.Context(), &display, domains); err != nil || slices.Contains(f.commands, keyView) || bytes.Contains(display.Bytes(), []byte(keyFixture)) {
		t.Fatal("sanitized display requested or exposed the private credential")
	}
	path := filepath.Join(dir, "running.cfg")
	copyFile := func() ([]byte, error) {
		if err := lanconfig.Export(t.Context(), io.Discard, io.Discard, path, domains); err != nil {
			return nil, err
		}
		return os.ReadFile(path)
	}
	first, err := copyFile()
	if err != nil || bytes.Count(first, []byte("set-key ascii 7 ")) != 1 || bytes.Contains(first, []byte(keyFixture)) ||
		!bytes.Contains(first, []byte("radio policy dot11 24ghz\n   radio policy dot11 5ghz\n")) {
		t.Fatal("protected artifact did not contain one encrypted key for both bands", err)
	}
	second, err := copyFile()
	if err != nil || !bytes.Equal(first, second) {
		t.Fatal("second protected export was not byte-identical", err)
	}
	f.extra[keyView] = strings.Replace(keyProjection, "vlan 3997", "vlan 3996", 1)
	if _, err := copyFile(); err == nil {
		t.Fatal("copy accepted inconsistent metadata")
	}
	preserved, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(first, preserved) {
		t.Fatal("a rejected copy replaced an existing backup", err)
	}
}

func TestArubaProtectedFileRoundTrip(t *testing.T) {
	for _, defaultOther := range []bool{true, false} {
		name := "with unchanged numeric VLAN WLAN"
		if defaultOther {
			name = "with unchanged default VLAN WLAN"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("restore bands", func(t *testing.T) { testArubaProtectedFileRoundTrip(t, "all", "5.0", keyFixture, defaultOther) })
			t.Run("recreate missing 5 GHz WLAN", func(t *testing.T) { testArubaProtectedFileRoundTrip(t, "5.0", "", keyFixture, defaultOther) })
			t.Run("restore passphrase", func(t *testing.T) {
				testArubaProtectedFileRoundTrip(t, "5.0", "5.0", replacementKeyFixture, defaultOther)
			})
		})
	}
}

func testArubaProtectedFileRoundTrip(t *testing.T, source, destination, sourceKey string, defaultOther bool) {
	t.Helper()
	ap, f := createAP(t)
	if !defaultOther {
		f.defaultOther = false
		f.networks = strings.Replace(f.networks, "Default VLAN", "VLAN 3997", 1)
	}
	if sourceKey != keyFixture {
		ap.ssh = &instantKeyUpdateFixture{instantRestoreFixture: f.instantRestoreFixture}
	}
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  fixture:\n    env: LANCTL_TEST_ARUBA_BACKUP_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_TEST_ARUBA_BACKUP_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{29}, 64)))
	console, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{VerifiedOnly: true}, nil, io.Discard, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(console.Close)
	domains := []lanconfig.Domain{console.RunningConfigDomain("")}
	path := filepath.Join(dir, "restore.cfg")
	if domains[0].Export == nil || domains[0].Preview == nil {
		t.Fatal("verified AP does not expose its qualified file copy path")
	}
	var display bytes.Buffer
	if err := lanconfig.Show(t.Context(), &display, []lanconfig.Domain{console.RunningConfigDisplayDomain([]string{"sanitized"})}); err != nil || slices.ContainsFunc(f.commands, func(cmd string) bool { return strings.Contains(cmd, "no-encrypt") }) || bytes.Contains(display.Bytes(), []byte(keyFixture)) {
		t.Fatal("sanitized display requested or exposed private credentials", err)
	}
	f.band, f.key = source, sourceKey
	if err := lanconfig.Export(t.Context(), io.Discard, io.Discard, path, domains); err != nil {
		t.Fatal("source copy failed", err)
	}
	backup, err := os.ReadFile(path)
	if err != nil || bytes.Count(backup, []byte("set-key ascii 7 ")) != 2 || bytes.Contains(backup, []byte("   vlan default\n")) != defaultOther || bytes.Contains(backup, []byte(sourceKey)) {
		t.Fatal("protected source artifact was missing or disclosed the test key")
	}
	f.band, f.key = destination, keyFixture
	if destination == "" {
		f.key = ""
	}
	var out bytes.Buffer
	f.otherKey = "unrelated-wlan-changed-key"
	if err := lanconfig.Restore(t.Context(), &out, path, domains, false); err == nil || len(f.writes) != 0 || strings.Contains(err.Error(), f.otherKey) ||
		(!defaultOther && !strings.Contains(err.Error(), "only one WLAN")) {
		t.Fatal("restore did not reject a second WLAN difference without writing")
	}
	f.otherKey = otherRestoreKey
	out.Reset()
	operation := "wlan.update"
	if destination == "" {
		operation = "wlan.create"
	}
	if err := lanconfig.Restore(t.Context(), &out, path, domains, false); err != nil || f.band != destination || (destination != "" && f.key != keyFixture) || len(f.writes) != 0 || !strings.Contains(out.String(), "planned: "+operation) || strings.Contains(out.String(), keyFixture) || strings.Contains(out.String(), sourceKey) {
		t.Fatal("file preview failed or changed the native state", err)
	}
	if sourceKey != keyFixture && !strings.Contains(out.String(), "replace the WLAN passphrase without changing its bands or VLAN") {
		t.Fatal("file preview did not identify the passphrase change")
	}
	if !defaultOther {
		plan, err := domains[0].Preview(t.Context(), string(backup))
		if err != nil || plan.Apply == nil {
			t.Fatal("file did not produce a guarded changing plan", err)
		}
		f.otherKey = "unrelated-key-changed-after-preview"
		if err := plan.Apply(t.Context(), io.Discard); err == nil || len(f.writes) != 0 || strings.Contains(err.Error(), f.otherKey) {
			t.Fatal("native apply did not guard the unchanged numeric VLAN WLAN")
		}
		f.otherKey = otherRestoreKey
	}
	if err := lanconfig.Restore(t.Context(), &out, path, domains, true); err != nil || f.band != source || f.commits != 1 || f.key != sourceKey || f.otherKey != otherRestoreKey || strings.Contains(out.String(), sourceKey) || strings.Contains(out.String(), keyFixture) {
		t.Fatal("file restore did not apply through the native driver", err)
	}
	if sourceKey != keyFixture {
		want := []string{"configure terminal", "wlan ssid-profile " + f.profile, "wpa-passphrase " + sourceKey, "exit", "exit"}
		if !slices.Equal(f.writes, want) {
			t.Fatal("passphrase restore staged a wider delta than necessary")
		}
	}
	writes := len(f.writes)
	out.Reset()
	if err := lanconfig.Restore(t.Context(), &out, path, domains, true); err != nil || f.commits != 1 || len(f.writes) != writes || !strings.Contains(out.String(), "No changes") {
		t.Fatal("file reapply was not a native no-op", err)
	}
	if err := lanconfig.Export(t.Context(), io.Discard, io.Discard, path, domains); err != nil {
		t.Fatal("re-export failed", err)
	}
	readback, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(backup, readback) {
		t.Fatal("re-export did not reproduce the protected artifact", err)
	}
}
