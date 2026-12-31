package inventory

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBackupKeySelectsSoleProfile(t *testing.T) {
	writeSplitFiles(t, `
backup_keys:
  home-wifi: {env: TEST_LANCONTROL_BACKUP_KEY}
`, "")
	t.Setenv("TEST_LANCONTROL_BACKUP_KEY", "fixture-not-an-encoded-key")
	key, err := BackupKey(t.Context(), "")
	if err != nil || key != "fixture-not-an-encoded-key" {
		t.Fatalf("sole backup profile did not return the provider value unchanged: %v", err)
	}
}

func TestBackupKeyUsesExplicitRoleMapping(t *testing.T) {
	const aliases = "secrets:\n  home: {env: TEST_LANCONTROL_HOME}\n  old: {env: TEST_LANCONTROL_OLD}\n"
	for _, tc := range []struct{ name, yaml, override, want string }{
		{"configured alias", aliases + "backup_key: home\n", "", "home-fixture"},
		{"explicit alias overrides default", aliases + "backup_key: home\n", "old", "old-fixture"},
		{"explicit alias without default", aliases, "old", "old-fixture"},
		{"unmapped aliases not selected", aliases, "", ""},
		{"single secret not selected automatically", "secrets: {home: {env: TEST_LANCONTROL_HOME}}\n", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeSplitFiles(t, tc.yaml, "")
			t.Setenv("TEST_LANCONTROL_HOME", "home-fixture")
			t.Setenv("TEST_LANCONTROL_OLD", "old-fixture")
			if key, err := BackupKey(t.Context(), tc.override); err != nil || key != tc.want {
				t.Fatalf("unexpected backup key selection (value matches: %t): %v", key == tc.want, err)
			}
		})
	}
}

func TestBackupKeyAliasConfigurationFailsClosed(t *testing.T) {
	const aliases = "secrets: {home: {env: TEST_LANCONTROL_HOME}}\n"
	for _, tc := range []struct{ name, yaml, override string }{
		{"unknown mapped alias", aliases + "backup_key: missing\n", "home"},
		{"alias refers only to auth", "auth: {home: {env: TEST_LANCONTROL_HOME}}\nbackup_key: home\n", ""},
		{"empty mapped alias", aliases + "backup_key: ''\n", ""},
		{"null mapped alias", aliases + "backup_key: null\n", ""},
		{"scalar must be a string", "secrets: {'1': {env: TEST_LANCONTROL_HOME}}\nbackup_key: 1\n", ""},
		{"invalid secret alias", "secrets: {null: {env: TEST_LANCONTROL_HOME}}\n", ""},
		{"invalid provider", "secrets: {home: {env: TEST_LANCONTROL_HOME, password: fixture-private}}\nbackup_key: home\n", ""},
		{"mixing namespaces", aliases + "backup_keys: {old: {env: TEST_LANCONTROL_HOME}}\nbackup_key: home\n", ""},
		{"unknown explicit alias", aliases + "backup_key: home\n", "missing"},
		{"configured provider fails", aliases + "backup_key: home\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeSplitFiles(t, tc.yaml, "")
			t.Setenv("TEST_LANCONTROL_HOME", "")
			if key, err := BackupKey(t.Context(), tc.override); err == nil || key != "" || strings.Contains(err.Error(), "fixture-private") {
				t.Fatal("backup key must reject invalid configuration without exposing provider values")
			}
		})
	}
}

func TestBackupKeyRejectsMalformedProfilesBeforeResolving(t *testing.T) {
	for _, tc := range []struct{ name, profile, provider string }{
		{"invalid profile name", "Fixture-Private", `{env: TEST_LANCONTROL_BACKUP_KEY}`},
		{"null profile name", "null", `{env: TEST_LANCONTROL_BACKUP_KEY}`},
		{"multiple providers", "bad", `{env: TEST_LANCONTROL_BACKUP_KEY, command: [fixture-private]}`},
		{"no provider", "bad", `{}`},
		{"null profile", "bad", `null`},
		{"empty command argument", "bad", `{command: [fixture-private, ""]}`},
		{"invalid env", "bad", `{env: "fixture-private invalid"}`},
		{"incomplete sops", "bad", `{sops: {file: fixture-private}}`},
		{"username", "bad", `{env: TEST_LANCONTROL_BACKUP_KEY, username: fixture-private}`},
		{"empty allowed hosts", "bad", `{env: TEST_LANCONTROL_BACKUP_KEY, allowed_hosts: []}`},
		{"null username", "bad", `{env: TEST_LANCONTROL_BACKUP_KEY, username: null}`},
		{"unknown setting", "bad", `{env: TEST_LANCONTROL_BACKUP_KEY, key: fixture-private}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeSplitFiles(t, "backup_keys:\n  good: {env: TEST_LANCONTROL_BACKUP_KEY}\n  "+tc.profile+": "+tc.provider+"\n", "")
			t.Setenv("TEST_LANCONTROL_BACKUP_KEY", "fixture-private")
			key, err := BackupKey(t.Context(), "good")
			if key != "" || err == nil {
				t.Fatal("malformed backup provider was accepted")
			}
			if strings.Contains(strings.ToLower(err.Error()), "fixture-private") {
				t.Fatal("error disclosed an unvalidated config value")
			}
		})
	}
}

func TestBackupKeyRejectsDanglingConfiguredDefault(t *testing.T) {
	writeSplitFiles(t, `
backup_key_profile: missing
backup_keys:
  good: {env: TEST_LANCONTROL_BACKUP_KEY}
`, "")
	t.Setenv("TEST_LANCONTROL_BACKUP_KEY", "fixture-key")
	for _, profile := range []string{"", "good"} {
		if key, err := BackupKey(t.Context(), profile); key != "" || err == nil {
			t.Fatal("dangling default accepted")
		}
	}
}

func TestBackupKeySelection(t *testing.T) {
	const profiles = `
backup_keys:
  home-wifi: {env: TEST_LANCONTROL_BACKUP_HOME}
  lab-wifi: {env: TEST_LANCONTROL_BACKUP_LAB}
`
	for _, tc := range []struct {
		name, config, profile, want string
		wantErr                     bool
	}{
		{name: "no client config"},
		{name: "device auth does not supply a key", config: "auth: {home-wifi: {env: TEST_LANCONTROL_BACKUP_HOME}}"},
		{name: "explicit profile cannot select device auth", config: "auth: {home-wifi: {env: TEST_LANCONTROL_BACKUP_HOME}}", profile: "home-wifi", wantErr: true},
		{name: "configured default", config: profiles + "backup_key_profile: home-wifi\n", want: "home-fixture"},
		{name: "explicit override", config: profiles + "backup_key_profile: home-wifi\n", profile: "lab-wifi", want: "lab-fixture"},
		{name: "explicit selection without default", config: profiles, profile: "lab-wifi", want: "lab-fixture"},
		{name: "ambiguous without default", config: profiles, wantErr: true},
		{name: "unknown explicit profile", config: profiles + "backup_key_profile: home-wifi\n", profile: "missing", wantErr: true},
		{name: "malformed explicit profile", config: profiles, profile: " lab-wifi", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeSplitFiles(t, tc.config, "")
			t.Setenv("TEST_LANCONTROL_BACKUP_HOME", "home-fixture")
			t.Setenv("TEST_LANCONTROL_BACKUP_LAB", "lab-fixture")
			key, err := BackupKey(t.Context(), tc.profile)
			if key != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("selection mismatch (key matches expectation: %t): %v", key == tc.want, err)
			}
		})
	}
}

func TestBackupKeyReadsOnlyLocalClientYAML(t *testing.T) {
	writeSplitFiles(t, "backup_keys: {local: {env: TEST_LANCONTROL_BACKUP_KEY}}", "")
	t.Setenv("LANCONTROL_INVENTORY", "not-an-absolute-path")
	t.Setenv("TEST_LANCONTROL_BACKUP_KEY", "local-fixture")
	if key, err := BackupKey(t.Context(), ""); key != "local-fixture" || err != nil {
		t.Fatalf("device inventory affected backup key resolution: %v", err)
	}
}

func TestBackupKeyRejectsMissingExplicitConfig(t *testing.T) {
	config, _ := writeSplitFiles(t, "", "")
	t.Setenv("LANCONTROL_CONFIG", config)
	if key, err := BackupKey(t.Context(), ""); key != "" || err == nil {
		t.Fatal("missing explicitly configured YAML was treated as no selected key")
	}
}

func TestBackupKeyCommandProvider(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command fixture")
	}
	script := filepath.Join(t.TempDir(), "fake-pass")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n[ \"$*\" = 'show -o network/wifi-backup' ] || exit 1\nprintf 'opaque-fixture\\r\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	writeSplitFiles(t, `backup_key_profile: home-wifi
backup_keys: {home-wifi: {command: ["`+script+`", show, -o, network/wifi-backup]}}
`, "")
	if key, err := BackupKey(t.Context(), ""); key != "opaque-fixture" || err != nil {
		t.Fatalf("command backup provider did not return its value: %v", err)
	}
}

func TestBackupKeySOPSProvider(t *testing.T) {
	config, _ := writeSplitFiles(t, `backup_keys:
  home-wifi: {sops: {file: keys.sops.yaml, key: wifi.backup}}
`, "")
	const raw = "wifi:\n  backup: ENC[fixture]\nsops:\n  mac: ENC[fixture-mac]\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(config), "keys.sops.yaml"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	captured := fakeSOPS(t, "wifi:\n  backup: opaque-fixture\n", true)
	if key, err := BackupKey(t.Context(), ""); key != "opaque-fixture" || err != nil {
		t.Fatalf("SOPS backup provider did not return its value: %v", err)
	}
	if data, err := os.ReadFile(captured); err != nil || string(data) != raw {
		t.Fatal("the provider did not pass the configured local encrypted file to SOPS")
	}
}

func TestBackupKeyProviderFailuresAreRedacted(t *testing.T) {
	for _, tc := range []struct{ name, provider string }{
		{"empty env", `{env: TEST_LANCONTROL_BACKUP_KEY}`},
		{"unavailable command", `{command: [fixture-private]}`},
		{"failed command output", `{command: [/bin/sh, -c, 'printf fixture-private; printf fixture-private >&2; exit 1']}`},
		{"empty command output", `{command: [/bin/sh, -c, 'printf "\r\n"']}`},
		{"unavailable sops file", `{sops: {file: fixture-private, key: fixture-private}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(tc.provider, "/bin/sh") {
				t.Skip("POSIX command fixture")
			}
			writeSplitFiles(t, "backup_keys: {local: "+tc.provider+"}", "")
			t.Setenv("PATH", t.TempDir())
			t.Setenv("TEST_LANCONTROL_BACKUP_KEY", "")
			key, err := BackupKey(t.Context(), "")
			if key != "" || err == nil || strings.Contains(err.Error(), "fixture-private") {
				t.Fatal("failed backup provider returned no error or disclosed private data")
			}
		})
	}
}
