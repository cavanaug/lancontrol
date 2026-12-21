package inventory

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const encryptedFixture = `devices:
  core:
    host: https://core.example.test
    username: operator
    password: ENC[fixture]
  office:
    host: ssh://office.example.test
    username: root
sops:
  mac: ENC[fixture-mac]
`

const decryptedFixture = `devices:
  core:
    host: https://core.example.test
    username: operator
    password: fixture-secret
  office:
    host: ssh://office.example.test
    username: root
`

func writeConfig(t *testing.T, text string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "lancontrol", "config.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeSOPS(t *testing.T, output string, success bool) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the SOPS fixture uses a POSIX shell")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	captured := filepath.Join(dir, "input")
	t.Setenv("TEST_SOPS_INPUT", captured)
	t.Setenv("TEST_SOPS_OUTPUT", output)
	script := `#!/bin/sh
[ "$1" = decrypt ] || exit 99
/bin/cat > "$TEST_SOPS_INPUT"
printf '%s' "$TEST_SOPS_OUTPUT"
`
	if !success {
		script += `printf '%s' "$TEST_SOPS_OUTPUT" >&2
exit 1
`
	}
	if err := os.WriteFile(filepath.Join(dir, "sops"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return captured
}

func TestExplicitAliasUsernameOverridesEmbeddedSSHLogin(t *testing.T) {
	writeConfig(t, strings.Replace(encryptedFixture, "ssh://office.example.test", "ssh://root@office.example.test:2222", 1))
	target, err := Resolve("Office")
	if err != nil {
		t.Fatal(err)
	}
	host, username := target.Endpoint("operator")
	if host != "ssh://operator@office.example.test:2222" || username != "operator" {
		t.Fatalf("explicit login did not override the SSH URL: %s %s", host, username)
	}
}

func TestResolveAndListAliasesWithoutDecrypting(t *testing.T) {
	writeConfig(t, encryptedFixture)
	t.Setenv("PATH", t.TempDir())
	target, err := Resolve("office")
	if err != nil || target.Host != "ssh://office.example.test" || target.Username != "root" {
		t.Fatalf("SSH alias did not resolve without SOPS: %s, %s, %v", target.Host, target.Username, err)
	}
	aliases, err := Aliases()
	if err != nil || !slices.Equal(aliases, []string{"core", "office"}) {
		t.Fatalf("aliases = %v, %v", aliases, err)
	}
	completions := CompleteConnect(nil, []rune("connect of"), len("connect of"))
	if !slices.Contains(completions, "connect office") {
		t.Fatalf("missing office completion: %v", completions)
	}
	for _, direct := range []string{"unlisted", "other.example.test", "192.0.2.3", "ssh://admin@elsewhere.example.test:2222"} {
		target, err := Resolve(direct)
		if err != nil || target.Host != direct || target.Username != "" {
			t.Errorf("direct target changed: %s, %s, %v", target.Host, target.Username, err)
		}
	}
}

func TestSavedPasswordUsesTheSameVerifiedInventory(t *testing.T) {
	path := writeConfig(t, encryptedFixture)
	captured := fakeSOPS(t, decryptedFixture, true)
	target, err := Resolve("core")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("devices: {}"), 0600); err != nil {
		t.Fatal(err)
	}
	password, err := target.Password(t.Context())
	if err != nil || password != "fixture-secret" {
		t.Fatalf("the resolved inventory's saved password was not loaded: %v", err)
	}
	data, err := os.ReadFile(captured)
	if err != nil || string(data) != encryptedFixture {
		t.Fatal("SOPS did not receive the exact encrypted inventory used for alias resolution")
	}
}

func TestSavedPasswordsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name, input, output string
		success             bool
	}{
		{"SOPS error", encryptedFixture, decryptedFixture, false},
		{"changed host", encryptedFixture, strings.Replace(decryptedFixture, "core.example.test", "different.example.test", 1), true},
		{"changed username", encryptedFixture, strings.Replace(decryptedFixture, "operator", "another-user", 1), true},
		{"tampered record without password", strings.Replace(encryptedFixture, "    password: ENC[fixture]\n", "", 1), decryptedFixture, false},
		{"incomplete authentication", encryptedFixture + "  mac_only_encrypted: true\n", decryptedFixture, true},
		{"plaintext password", strings.Replace(encryptedFixture, "ENC[fixture]", "fixture-secret", 1), decryptedFixture, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeConfig(t, tc.input)
			fakeSOPS(t, tc.output, tc.success)
			target, err := Resolve("core")
			if err == nil {
				password, failure := target.Password(t.Context())
				if password != "" {
					t.Fatal("a password was returned for unverified data")
				}
				err = failure
			}
			if err == nil || strings.Contains(err.Error(), "fixture-secret") {
				t.Fatal("unverified inventory was accepted or exposed a password")
			}
		})
	}
}
