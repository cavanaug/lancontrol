package wificli

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const backupTestPassphrase = `synthetic Wi-Fi "canary"`

func TestProtectedConfigStabilityAndCredentialBinding(t *testing.T) {
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{35}, 64))
	cipher, err := newConfigCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	a, err := cipher.seal("guest", "shared", backupTestPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	b, err := cipher.seal("guest", "shared", backupTestPassphrase)
	if err != nil || a != b || strings.Contains(a, "canary") {
		t.Fatal("unstable or exposed credential")
	}
	got, err := cipher.open("guest", "shared", a)
	if err != nil || got != backupTestPassphrase {
		t.Fatal("protected credential did not round trip")
	}
	for _, scenario := range [][3]string{{"other", "shared", a}, {"guest", "other", a}, {"guest", "shared", a + "AB"}} {
		if _, err := cipher.open(scenario[0], scenario[1], scenario[2]); err == nil {
			t.Fatal("accepted moved or modified credential")
		}
	}
	if _, err := newConfigCipher("a human password"); err == nil {
		t.Fatal("accepted non-random-key input format")
	}
}

func TestCopyPlaintextWarnsAndCreatesPrivateFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not allow plaintext backup export")
	}
	client := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(client, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	path := filepath.Join(t.TempDir(), "backup.cfg")
	ap := &secretConfigAP{runningConfigAP: &runningConfigAP{consoleAP: &consoleAP{}, config: exampleCredentialConfig()}}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	var stdout, stderr bytes.Buffer
	status := cli.Run(t.Context(), []string{"command", "--host", "fixture", "copy", "running-config", "client:" + path}, strings.NewReader(""), &stdout, &stderr)
	if status != 0 || !strings.Contains(stderr.String(), "plaintext Wi-Fi credentials") || strings.Contains(stdout.String()+stderr.String(), "canary") {
		t.Fatalf("copy exit %d; missing warning or response was unsafe", status)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("backup was not created with mode 0600")
	}
	body, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(body), "! lancontrol wireless backup v3\n") || !strings.Contains(string(body), "\nwlan \"Guest\"\n") || !strings.Contains(string(body), "ascii 0") || !strings.Contains(string(body), "canary") {
		t.Fatal("plaintext backup did not include the configured credential")
	}
}

func TestWindowsCopyRejectsPlaintextBackupBeforeReadingCredentials(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows backup policy")
	}
	client := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(client, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	for _, tc := range []struct {
		name     string
		existing bool
	}{{"new", false}, {"existing", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "backup.cfg")
			const old = "existing backup"
			if tc.existing {
				if err := os.WriteFile(path, []byte(old), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ap := &secretConfigAP{runningConfigAP: &runningConfigAP{consoleAP: &consoleAP{}, config: exampleCredentialConfig()}}
			cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
			var stdout, stderr bytes.Buffer
			status := cli.Run(t.Context(), []string{"command", "--host", "fixture", "copy", "running-config", "client:" + path}, strings.NewReader(""), &stdout, &stderr)
			if status != 1 || !strings.Contains(stderr.String(), "Windows") || !strings.Contains(stderr.String(), "--key-profile") {
				t.Error("expected a Windows plaintext backup error with backup-key guidance")
			}
			if ap.secretReads != 0 || stdout.Len() != 0 || strings.Contains(stderr.String(), "Warning:") || strings.Contains(stderr.String(), "canary") {
				t.Error("rejected backup read or exposed credentials or reported a write")
			}
			entries, err := os.ReadDir(dir)
			if err != nil || !tc.existing && len(entries) != 0 || tc.existing && len(entries) != 1 {
				t.Fatal("rejected backup left an unexpected file")
			}
			if tc.existing {
				if body, err := os.ReadFile(path); err != nil || string(body) != old {
					t.Fatal("rejected backup changed the existing destination")
				}
			}
		})
	}
}

type secretConfigAP struct {
	*runningConfigAP
	secretReads int
}

func (a *secretConfigAP) RunningConfigWithSecrets(context.Context) (wireless.RunningConfig, error) {
	a.secretReads++
	return a.config, a.err
}

func exampleCredentialConfig() wireless.RunningConfig {
	return wireless.RunningConfig{
		Radios: []wireless.RunningRadioConfig{{ID: "radio1", Band: wireless.Band5GHz}},
		WLANs: []wireless.RunningWLANConfig{{ID: "fixture_bss", SSID: "Guest", RadioID: "radio1", Security: wireless.WPA2, VLAN: new(50),
			CredentialCount: new(1), CredentialPolicyKnown: true,
			Credentials: []wireless.RunningCredential{{ID: "shared", Passphrase: backupTestPassphrase}}}},
	}
}

func TestProtectedBackupKeepsOnlyExpectedDiff(t *testing.T) {
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{42}, 64))
	cipher, err := newConfigCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	defer cipher.close()
	config := exampleCredentialConfig()
	before, err := renderRunningConfig(config, cipher, false, true)
	if err != nil {
		t.Fatal(err)
	}
	*config.WLANs[0].VLAN = 70
	after, err := renderRunningConfig(config, cipher, false, true)
	if err != nil || backupCredentialLines(after) != backupCredentialLines(before) || strings.Contains(after, "canary") {
		t.Fatal("the VLAN edit changed a protected token or exposed a credential")
	}
	decoded, err := parseWirelessBackup([]byte(after), cipher)
	if err != nil || len(decoded.WLANs) != 1 || len(decoded.WLANs[0].Credentials) != 1 ||
		decoded.WLANs[0].Credentials[0].Passphrase != backupTestPassphrase {
		t.Fatal("could not parse and authenticate the protected export", err)
	}
	moved := strings.ReplaceAll(after, `"Guest"`, `"Other"`)
	if _, err := parseWirelessBackup([]byte(moved), cipher); err == nil {
		t.Fatal("accepted a credential from another WLAN")
	}
}

func TestShowCredentialModesAndProviderFailure(t *testing.T) {
	dir := t.TempDir()
	provider := filepath.Join(dir, "key-client.yaml")
	noProvider := filepath.Join(dir, "plain-client.yaml")
	if err := os.WriteFile(provider, []byte("secrets:\n  fixture:\n    env: LANCTL_MODE_KEY\nbackup_key: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(noProvider, []byte("secrets:\n  other-purpose:\n    env: LANCTL_MODE_KEY\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", provider)
	t.Setenv("LANCTL_MODE_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 64)))
	ap := &secretConfigAP{runningConfigAP: &runningConfigAP{consoleAP: &consoleAP{}, config: exampleCredentialConfig()}}
	cli := CLI{Connect: func(context.Context, Target) (wireless.Backend, error) { return ap, nil }}
	var out, stderr bytes.Buffer
	run := func(args ...string) int {
		out.Reset()
		stderr.Reset()
		return cli.Run(t.Context(), append([]string{"command", "--host", "fixture"}, args...), strings.NewReader(""), &out, &stderr)
	}
	if run("show", "running-config") != 0 || !strings.Contains(out.String(), "ascii 7 siv-v1:") || strings.Contains(out.String()+stderr.String(), "canary") || ap.secretReads != 1 {
		t.Fatal("default did not use the configured key")
	}
	path := filepath.Join(dir, "fixture.cfg")
	if run("copy", "running-config", "client:"+path) != 0 || stderr.Len() != 0 || ap.secretReads != 2 {
		t.Fatal("protected backup was not written without a plaintext warning")
	}
	before, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(before, []byte("ascii 7 siv-v1:")) || bytes.Contains(before, []byte("canary")) {
		t.Fatal("protected backup leaked credentials")
	}
	t.Setenv("LANCTL_MODE_KEY", "")
	if run("copy", "running-config", "client:"+path) != 1 || ap.secretReads != 2 {
		t.Fatal("unavailable provider did not abort before reading credentials")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("unavailable provider changed the previous backup")
	}
	if run("show", "running-config", "sanitized") != 0 || !strings.Contains(out.String(), "<redacted>") || !strings.Contains(out.String(), "\nwlan \"Guest\"\n") || ap.secretReads != 2 {
		t.Fatal("sanitized output required a key or read credentials")
	}
	t.Setenv("LANCONTROL_CONFIG", noProvider)
	if run("show", "running-config") != 1 || ap.secretReads != 2 || out.Len() != 0 {
		t.Fatal("noninteractive show exposed plaintext")
	}
	s := console{backend: ap, out: &out, interactive: true, plaintextPrompt: func(context.Context) bool { return false }}
	if err := s.showRunningConfig(t.Context(), []string{"plaintext"}); err == nil || ap.secretReads != 2 {
		t.Fatal("canceled plaintext confirmation fetched credentials")
	}
	if err := s.showRunningConfig(t.Context(), nil); err != nil || !strings.Contains(out.String(), "ascii 0") || ap.secretReads != 3 {
		t.Fatal("interactive plaintext default is not available without a key")
	}
	t.Setenv("LANCTL_MODE_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{7}, 64)))
	legacy := filepath.Join(dir, "legacy-client.yaml")
	if err := os.WriteFile(legacy, []byte("backup_keys:\n  fixture:\n    env: LANCTL_MODE_KEY\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, invocation := range []struct{ path, alias string }{{legacy, ""}, {noProvider, "other-purpose"}} {
		t.Setenv("LANCONTROL_CONFIG", invocation.path)
		args := []string{"copy", "running-config", "client:" + path}
		if invocation.alias != "" {
			args = append(args, "--key-profile", invocation.alias)
		}
		if run(args...) != 0 {
			t.Fatal("legacy configuration or explicit alias did not resolve the same key")
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
			t.Fatal("migrating the provider changed the backup")
		}
	}
}

func TestGenerateBackupKeyProducesUsableDifferentKeys(t *testing.T) {
	var a, b bytes.Buffer
	for _, out := range []*bytes.Buffer{&a, &b} {
		if err := generateBackupKey(out); err != nil {
			t.Fatal(err)
		}
		cipher, err := newConfigCipher(strings.TrimSuffix(out.String(), "\n"))
		if err != nil {
			t.Fatal(err)
		}
		cipher.close()
	}
	if bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("key generation repeated a key")
	}
}

func backupCredentialLines(text string) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "set-key ascii ") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func TestBackupV3RejectsInvalidSyntaxAndCredentialPolicy(t *testing.T) {
	const body = `! lancontrol wireless backup v3
radio 5ghz
!
wlan "Guest"
   radio policy dot11 5ghz
   no security wpa akm dot1x
   security wpa wpa2
   security wpa akm psk
   security wpa wpa2 ppsk
      key 1 vlan 40 set-key ascii 0 "test-first-passphrase"
      key 2 vlan 50 set-key ascii 0 "test-second-passphrase"
!
`
	if _, err := parseWirelessBackup([]byte(body), nil); err != nil {
		t.Fatalf("v3 backup did not parse: %v", err)
	}
	for _, tc := range []struct{ name, old, replacement string }{
		{"legacy v1", "backup v3", "backup v1"},
		{"legacy v2", "backup v3", "backup v2"},
		{"old radio header", "radio 5ghz", `radio "radio0"`},
		{"missing radio selector", "   radio policy dot11 5ghz\n", ""},
		{"unknown destination band", "dot11 5ghz", "dot11 24ghz"},
		{"duplicate radio", "radio 5ghz\n!", "radio 5ghz\n!\nradio 5ghz\n!"},
		{"old BSS stanza", `wlan "Guest"`, "wlan \"native_bss\"\n   ssid \"Guest\""},
		{"unquoted profile", `wlan "Guest"`, `wlan Guest`},
		{"partial header", `wlan "Guest"`, `wlan "Guest" 42`},
		{"profile SSID mismatch", `wlan "Guest"`, `wlan "Guest" 42 "Next"`},
		{"plaintext with numeric ID", `wlan "Guest"`, `wlan "Guest" 42 "Guest"`},
		{"legacy PPSK grammar", "security wpa wpa2 ppsk", "security wpa ppsk"},
		{"duplicate AKM flag", "   security wpa akm psk\n", "   security wpa akm psk\n   security wpa akm psk\n"},
		{"missing dot1x flag", "   no security wpa akm dot1x\n", ""},
		{"PPSK with WPA3", "   security wpa akm psk\n", "   security wpa akm psk\n   security wpa wpa3\n   security wpa akm sae\n"},
		{"key outside submenu", "      key 1", "   key 1"},
		{"close PPSK before key", "      key 1", "   exit\n      key 1"},
		{"duplicate row number", "key 2", "key 1"},
		{"skipped row number", "key 2", "key 3"},
		{"noncanonical row number", "key 2", "key 02"},
		{"nonnumeric row number", "key 2", "key native_station"},
		{"duplicate passphrase", "test-second-passphrase", "test-first-passphrase"},
		{"unquoted plaintext", `"test-first-passphrase"`, `test-first-passphrase`},
		{"missing VLAN", " vlan 40", ""},
		{"out of range VLAN", "vlan 40", "vlan 4095"},
		{"missing set-key", "vlan 40 set-key", "vlan 40"},
		{"single PPSK", "      key 2 vlan 50 set-key ascii 0 \"test-second-passphrase\"\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := strings.Replace(body, tc.old, tc.replacement, 1)
			if text == body {
				t.Fatal("invalid fixture edit")
			}
			if _, err := parseWirelessBackup([]byte(text), nil); err == nil || strings.Contains(err.Error(), "test-first-passphrase") {
				t.Fatal("invalid syntax or credential policy was accepted or exposed a passphrase")
			}
		})
	}
}

func TestRunningAndBackupPPSKNumberKeysInNativeOrder(t *testing.T) {
	cipher, err := newConfigCipher(base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{77}, 64)))
	if err != nil {
		t.Fatal(err)
	}
	defer cipher.close()
	config := exampleCredentialConfig()
	wlan := &config.WLANs[0]
	wlan.PPSK, wlan.CredentialCount, wlan.VLAN = true, new(3), nil
	wlan.Credentials = []wireless.RunningCredential{
		{ID: "a-native-50", Passphrase: "synthetic third canary", VLAN: new(50)},
		{ID: "b-native-40", Passphrase: "synthetic second canary", VLAN: new(40)},
		{ID: "c-native-40", Passphrase: "synthetic first canary", VLAN: new(40)},
	}
	for _, backup := range []bool{false, true} {
		for _, encrypt := range []*configCipher{nil, cipher} {
			text, err := renderRunningConfig(config, encrypt, false, backup)
			lines := strings.Split(backupCredentialLines(text), "\n")
			if err != nil || len(lines) != 3 || !strings.HasPrefix(lines[0], "      key 1 vlan 50 set-key ") ||
				!strings.HasPrefix(lines[1], "      key 2 vlan 40 set-key ") || !strings.HasPrefix(lines[2], "      key 3 vlan 40 set-key ") {
				t.Fatalf("backup=%t protected=%t: expected PPSK row numbers in native order: %v", backup, encrypt != nil, err)
			}
		}
	}
	before, err := renderRunningConfig(config, cipher, false, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := range wlan.Credentials {
		wlan.Credentials[i].ID = "new-native-" + strconv.Itoa(i+1)
	}
	wlan.ID, wlan.RadioID, config.Radios[0].ID = "other-bss", "other-radio", "other-radio"
	config.Radios[0].Band = wireless.Band2GHz
	after, err := renderRunningConfig(config, cipher, false, true)
	if err != nil || backupCredentialLines(after) != backupCredentialLines(before) {
		t.Fatalf("native rename or radio change changed the token lines: %v", err)
	}
	slices.Reverse(wlan.Credentials)
	after, err = renderRunningConfig(config, cipher, false, true)
	lines := strings.Split(backupCredentialLines(after), "\n")
	if err != nil || len(lines) != 3 || !strings.HasPrefix(lines[0], "      key 1 vlan 40 set-key ") ||
		!strings.HasPrefix(lines[2], "      key 3 vlan 50 set-key ") {
		t.Fatalf("export ignored a change in native row order: %v", err)
	}
	for _, line := range strings.Split(after, "\n") {
		if strings.HasPrefix(line, "wlan ") {
			alt := `wlan "Guest" 512 "Guest"`
			if line == alt {
				alt = `wlan "Guest" 1 "Guest"`
			}
			after = strings.Replace(after, line, alt, 1)
			break
		}
	}
	decoded, err := parseWirelessBackup([]byte(after), cipher)
	if err != nil || len(decoded.WLANs) != 1 || len(decoded.WLANs[0].Credentials) != 3 {
		t.Fatalf("portable credentials did not decode after revision ID change: %v", err)
	}
	wantVLAN := map[string]int{"synthetic first canary": 40, "synthetic second canary": 40, "synthetic third canary": 50}
	for i, c := range decoded.WLANs[0].Credentials {
		if c.VLAN == nil || wantVLAN[c.Passphrase] != *c.VLAN || c.Passphrase != wlan.Credentials[i].Passphrase {
			t.Fatal("backup changed a credential, its position, or its VLAN")
		}
		delete(wantVLAN, c.Passphrase)
	}
	a, b := strings.Fields(lines[0])[7], strings.Fields(lines[1])[7]
	bad := strings.NewReplacer(a, b, b, a).Replace(after)
	if _, err := parseWirelessBackup([]byte(bad), cipher); err == nil {
		t.Fatal("a token authenticated under another row number")
	}
}

func TestBackupRestoreMatchesBandWithoutRewritingRF(t *testing.T) {
	config := exampleCredentialConfig()
	config.Radios[0].Channel, config.Radios[0].ChannelMode, config.Radios[0].Country = "40", "HE40", "US"
	text, err := renderRunningConfig(config, nil, false, true)
	if err != nil {
		t.Fatal(err)
	}
	desired, err := parseWirelessBackup([]byte(text), nil)
	if err != nil {
		t.Fatal(err)
	}
	caps := wireless.Capabilities{WLANWrite: true, Bands: []wireless.Band{wireless.Band5GHz}}
	config.Radios[0].ID, config.WLANs[0].RadioID = "destination-radio", "destination-radio"
	ops, err := backupWLANOperations(desired, config, caps)
	if err != nil || len(ops) != 1 || ops[0].Mutation.Operation != wireless.UpdateWLAN || ops[0].Mutation.WLAN.Bands[0] != wireless.Band5GHz {
		t.Fatalf("restore did not target the matching native radio by band: %v", err)
	}
	config.Radios[0].Channel = "44"
	if ops, err := backupWLANOperations(desired, config, caps); err == nil || len(ops) != 0 {
		t.Fatal("RF mismatch did not stop the restore")
	}
	config.Radios[0].Channel, config.Radios[0].ChannelMode = "40", "HE40+"
	if ops, err := backupWLANOperations(desired, config, caps); err == nil || len(ops) != 0 {
		t.Fatal("an RF sideband change with the same width did not stop the restore")
	}
	config.Radios[0].ChannelMode = "HE40"
	config.Radios = append(config.Radios, wireless.RunningRadioConfig{ID: "other-radio", Band: wireless.Band5GHz})
	if ops, err := backupWLANOperations(desired, config, caps); err == nil || len(ops) != 0 {
		t.Fatal("ambiguous band did not stop the restore")
	}
}

func TestBackupValidatesNumericWLANIDs(t *testing.T) {
	const body = `! lancontrol wireless backup v3
radio 5ghz
!
wlan "One" 1 "One"
   radio policy dot11 5ghz
!
wlan "Two" 512 "Two"
   radio policy dot11 5ghz
!
`
	if _, err := parseWirelessBackup([]byte(body), nil); err != nil {
		t.Fatalf("valid boundary IDs did not parse: %v", err)
	}
	for _, header := range []string{`wlan "Two" 0 "Two"`, `wlan "Two" 513 "Two"`, `wlan "Two" 1 "Two"`,
		`wlan "Two" -3 "Two"`, `wlan "Two" 02 "Two"`, `wlan "Two" "512" "Two"`, `wlan "Two"`, `wlan "One" 512 "One"`} {
		text := strings.Replace(body, `wlan "Two" 512 "Two"`, header, 1)
		if _, err := parseWirelessBackup([]byte(text), nil); err == nil {
			t.Errorf("accepted invalid WLAN header %q", header)
		}
	}
}

func TestBackupPreservesPersonalSecurity(t *testing.T) {
	for _, tc := range []struct {
		mode         wireless.Security
		want, reject string
	}{
		{wireless.WPA2, "   security wpa akm psk\n", "   security wpa akm sae\n"},
		{wireless.WPA3, "   no security wpa wpa2\n   security wpa wpa3\n   security wpa akm sae\n", "   security wpa akm psk\n"},
		{wireless.Transition, "   security wpa wpa2\n   security wpa wpa3\n   security wpa akm psk\n   security wpa akm sae\n", "   no security wpa wpa2\n"},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			config := exampleCredentialConfig()
			config.WLANs[0].Security = tc.mode
			text, err := renderRunningConfig(config, nil, false, true)
			if err != nil || !strings.Contains(text, tc.want) || strings.Contains(text, tc.reject) {
				t.Fatalf("missing or conflicting security flags: %v", err)
			}
			decoded, err := parseWirelessBackup([]byte(text), nil)
			if err != nil || len(decoded.WLANs) != 1 || decoded.WLANs[0].Security != tc.mode {
				t.Fatalf("did not round-trip typed personal security: %v", err)
			}
		})
	}
}

func TestBackupPreservesInheritedCredentialVLAN(t *testing.T) {
	config := exampleCredentialConfig()
	w := &config.WLANs[0]
	w.PPSK, w.CredentialCount = true, new(2)
	w.Credentials = append(w.Credentials, wireless.RunningCredential{ID: "second_station", Passphrase: "second key for fixture"})
	text, err := renderRunningConfig(config, nil, false, true)
	if err != nil || strings.Contains(text, "key 1 vlan ") || !strings.Contains(text, "key 1 set-key ascii 0 ") {
		t.Fatalf("PPSK export did not represent the inherited VLAN: %v", err)
	}
	backup, err := parseWirelessBackup([]byte(text), nil)
	if err != nil || len(backup.WLANs) != 1 || backup.WLANs[0].VLAN == nil || *backup.WLANs[0].VLAN != 50 {
		t.Fatalf("backup did not retain default WLAN VLAN: %v", err)
	}
	for _, c := range backup.WLANs[0].Credentials {
		if c.VLAN != nil {
			t.Fatal("backup turned an inherited VLAN into an explicit key VLAN")
		}
	}
}

func TestBackupSeparatesPhysicalModeAndChannelWidth(t *testing.T) {
	for _, tc := range []struct{ native, lines string }{
		{"HT40", "   phy-mode ht\n   channel width 40\n"},
		{"VHT80", "   phy-mode vht\n   channel width 80\n"},
		{"HE40", "   phy-mode he\n   channel width 40\n"},
		{"EHT320", "   phy-mode eht\n   channel width 320\n"},
		{"HT40+", "   channel-mode HT40+\n"},
		{"VHT80+80", "   channel-mode VHT80+80\n"},
		{"NOHT", "   channel-mode NOHT\n"},
		{"future mode", "   channel-mode \"future mode\"\n"},
	} {
		t.Run(tc.native, func(t *testing.T) {
			config := exampleCredentialConfig()
			config.Radios[0].Channel, config.Radios[0].ChannelMode = "44", tc.native
			text, err := renderRunningConfig(config, nil, false, true)
			if err != nil || !strings.Contains(text, "   channel 44\n"+tc.lines) {
				t.Fatalf("unexpected rendered radio syntax: %v", err)
			}
			backup, err := parseWirelessBackup([]byte(text), nil)
			if err != nil || len(backup.Radios) != 1 || backup.Radios[0].Channel != "44" || backup.Radios[0].ChannelMode != tc.native {
				t.Fatalf("backup did not preserve the exact radio channel and mode: %v", err)
			}
		})
	}
}

func TestBackupRejectsConflictingOrIncompleteRadioModes(t *testing.T) {
	const prefix = "! lancontrol wireless backup v3\nradio 5ghz\n   channel 44\n"
	const valid = "   channel width 40\n   phy-mode he\n"
	if _, err := parseWirelessBackup([]byte(prefix+valid), nil); err != nil {
		t.Fatalf("a fixed channel, width, and PHY mode should be independent clauses: %v", err)
	}
	for _, invalid := range []string{
		"   phy-mode he\n", "   channel width 40\n", "   phy-mode next\n   channel width 40\n",
		"   phy-mode ht\n   channel width 160\n", "   phy-mode eht\n   channel width 040\n",
		valid + "   channel width 20\n", valid + "   channel 46\n", valid + "   phy-mode vht\n",
		valid + "   channel-mode HT40+\n", "   channel-mode HT40+\n" + valid, "   channel-mode HE40\n",
	} {
		if _, err := parseWirelessBackup([]byte(prefix+invalid), nil); err == nil {
			t.Errorf("accepted invalid radio mode clauses %q", invalid)
		}
	}
}
