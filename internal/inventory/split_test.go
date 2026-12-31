package inventory

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func writeSplitFiles(t *testing.T, configYAML, inventoryText string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("LANCONTROL_CONFIG", "")
	t.Setenv("LANCONTROL_INVENTORY", "")
	base := filepath.Join(dir, "lancontrol")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "config.yaml")
	invPath := filepath.Join(base, "inventory")
	if configYAML != "" {
		if err := os.WriteFile(cfgPath, []byte(configYAML), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if inventoryText != "" {
		if err := os.WriteFile(invPath, []byte(inventoryText), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return cfgPath, invPath
}

func TestSSHStyleHostUriWildcardsAndNegation(t *testing.T) {
	cfg := `
auth:
  switches:
    username: admin
    allowed_hosts:
      - 192.0.2.0/24
      - "*.lan"
    env: TEST_SWITCH_PASS
`
	inv := `
# Concrete switches
Host gwn7721p gwn7721p.lan 192.0.2.7
    Uri http://gwn7721p.lan

Host switch-core switch-core.lan 192.0.2.2
    Uri http://switch-core.lan
    Vendor NETGEAR
    Model GS324T

Host office openwrt-office 192.0.2.10
    Uri ssh://root@ap-office.lan
    WiFi yes

# Wildcard defaults (first-match-wins, negation excludes office even via its .lan Uri!)
Host 192.0.2.* *.lan !office !192.0.2.10
    Uri http://%h
    Auth switches
`
	writeSplitFiles(t, cfg, inv)
	t.Setenv("TEST_SWITCH_PASS", "from-env-secret")

	// Aliases() lists ONLY primary concrete aliases (skips wildcard Host block).
	aliases, err := Aliases()
	if err != nil || !slices.Equal(aliases, []string{"gwn7721p", "office", "switch-core"}) {
		t.Fatalf("Aliases() = %v, %v", aliases, err)
	}

	// Connecting by alias resolves Uri AND matches wildcard Auth via resolved hostname!
	byAlias, err := Resolve("gwn7721p")
	if err != nil || byAlias.Host != "http://gwn7721p.lan" || byAlias.Username != "admin" {
		t.Fatalf("Resolve(gwn7721p) = %+v, %v", byAlias, err)
	}
	if pw, err := byAlias.Password(t.Context()); err != nil || pw != "from-env-secret" {
		t.Fatalf("Password(byAlias) = %q, %v", pw, err)
	}

	// Connecting by bare IP dials that IP directly with inherited http:// scheme and Auth!
	byIP, err := Resolve("192.0.2.7")
	if err != nil || byIP.Host != "http://192.0.2.7" || byIP.Username != "admin" {
		t.Fatalf("Resolve(192.0.2.7) = %+v, %v", byIP, err)
	}
	if pw, err := byIP.Password(t.Context()); err != nil || pw != "from-env-secret" {
		t.Fatalf("Password(byIP) = %q, %v", pw, err)
	}

	// Explicit https:// scheme supplied by caller is preserved, not downgraded.
	byHTTPS, err := Resolve("https://192.0.2.7")
	if err != nil || byHTTPS.Host != "https://192.0.2.7" || byHTTPS.Username != "admin" {
		t.Fatalf("Resolve(https://192.0.2.7) = %+v, %v", byHTTPS, err)
	}

	// An unlisted switch inherits the wildcard Uri template and auth profile.
	wild, err := Resolve("192.0.2.99")
	if err != nil || wild.Host != "http://192.0.2.99" || wild.Username != "admin" {
		t.Fatalf("Resolve(192.0.2.99) = %+v, %v", wild, err)
	}
	if pw, err := wild.Password(t.Context()); err != nil || pw != "from-env-secret" {
		t.Fatalf("Password(wild) = %q, %v", pw, err)
	}

	// Negation excludes `office` from switch auth even though its Uri is `ap-office.lan`.
	ap, err := Resolve("office")
	if err != nil || !ap.WiFi || ap.Host != "ssh://root@ap-office.lan" || ap.authName != "" {
		t.Fatalf("Resolve(office) = %+v, %v", ap, err)
	}
	// `Auth none` explicitly opts a device out of a later wildcard `Auth` without `!` negation.
	writeSplitFiles(t, cfg, `
Host office openwrt-office 192.0.2.10
    Uri ssh://root@openwrt-office
    WiFi yes
    Auth none

Host 192.0.2.* *.lan
    Uri http://%h
    Auth switches
`)
	apNone, err := Resolve("office")
	if err != nil || !apNone.WiFi || apNone.Host != "ssh://root@openwrt-office" || apNone.authName != "" {
		t.Fatalf("Resolve(office with Auth none) = %+v, %v", apNone, err)
	}
	if pw, err := apNone.Password(t.Context()); err != nil || pw != "" {
		t.Fatalf("Password(office with Auth none) = %q, %v; want empty", pw, err)
	}
	apByIP, err := Resolve("192.0.2.10")
	if err != nil || apByIP.Host != "ssh://root@192.0.2.10" || apByIP.authName != "" {
		t.Fatalf("Resolve(192.0.2.10 with Auth none) = %+v, %v", apByIP, err)
	}
}

func TestRetiredInventoryEndpointDirectives(t *testing.T) {
	for _, tc := range []struct{ directive, replacement string }{
		{"Scheme http", "Uri"},
		{"User admin", "SSH Uri or Auth profile"},
	} {
		t.Run(tc.directive, func(t *testing.T) {
			writeSplitFiles(t, "", "Host bench\n    "+tc.directive+"\n")
			if _, err := Resolve("bench"); err == nil || !strings.Contains(err.Error(), tc.replacement) {
				t.Fatalf("retired inventory directive did not report its replacement: %v", err)
			}
		})
	}
}

func TestEndpointFromURIAndAuthProfile(t *testing.T) {
	writeSplitFiles(t, "auth:\n  admin:\n    username: web-admin\n    env: TEST_SWITCH_PASS\n", `
Host lab-ap 192.0.2.2
    Uri ssh://operator@192.0.2.2:2222
    Auth none

Host 192.0.2.* *.example.test 2001:db8:*
    Uri https://%h
    Auth admin
`)
	for _, tc := range []struct{ input, override, host, username string }{
		{"lab-ap", "", "ssh://operator@192.0.2.2:2222", "operator"},
		{"192.0.2.2", "", "ssh://operator@192.0.2.2:2222", "operator"},
		{"lab-ap", "technician", "ssh://technician@192.0.2.2:2222", "technician"},
		{"192.0.2.3", "", "https://192.0.2.3", "web-admin"},
		{"2001:db8::2", "", "https://[2001:db8::2]", "web-admin"},
		{"http://bench.example.test:8080", "", "http://bench.example.test:8080", "web-admin"},
	} {
		t.Run(tc.input+"/"+tc.override, func(t *testing.T) {
			target, err := Resolve(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			host, username := target.Endpoint(tc.override)
			if host != tc.host || username != tc.username {
				t.Fatalf("endpoint = %q, %q; want %q, %q", host, username, tc.host, tc.username)
			}
		})
	}
}

func TestIncludeAndURITokenExpansion(t *testing.T) {
	cfgPath, _ := writeSplitFiles(t, "", `
Include conf.d/*.inv

Host 192.0.2.*
    Uri http://%h:8080
`)
	subDir := filepath.Join(filepath.Dir(cfgPath), "conf.d")
	if err := os.MkdirAll(subDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "bench.inv"), []byte("Host bench 192.0.2.50\n  Uri http://192.0.2.50\n"), 0600); err != nil {
		t.Fatal(err)
	}

	bench, err := Resolve("bench")
	if err != nil || bench.Host != "http://192.0.2.50" {
		t.Fatalf("Resolve(bench) = %+v, %v", bench, err)
	}
	wild, err := Resolve("192.0.2.77")
	if err != nil || wild.Host != "http://192.0.2.77:8080" {
		t.Fatalf("Resolve(192.0.2.77) = %+v, %v", wild, err)
	}
}

func TestAuthAllowedHostsBlocksExfiltration(t *testing.T) {
	cfg := `
auth:
  switches:
    username: admin
    allowed_hosts:
      - 192.0.2.0/24
      - "*.lan"
    env: TEST_SWITCH_PASS
`
	inv := `
Host rogue
    Uri http://198.51.100.99
    Auth switches
`
	writeSplitFiles(t, cfg, inv)
	t.Setenv("TEST_SWITCH_PASS", "never-leak-me")

	target, err := Resolve("rogue")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Password(t.Context()); err == nil || !strings.Contains(err.Error(), "does not allow") {
		t.Fatalf("expected allowed_hosts rejection, got %v", err)
	}
}

func TestAuthCommandAndSOPSProviders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script fixture")
	}
	binDir := t.TempDir()
	fakePass := filepath.Join(binDir, "fake-pass")
	if err := os.WriteFile(fakePass, []byte("#!/bin/sh\nprintf 'cmd-secret-value\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := `
auth:
  cmd_profile:
    username: admin
    allowed_hosts: ["192.0.2.0/24"]
    command: ["` + fakePass + `", "switches"]
`
	inv := `
Host sw1 192.0.2.11
    Uri http://192.0.2.11
    Auth cmd_profile
`
	writeSplitFiles(t, cfg, inv)
	target, err := Resolve("sw1")
	if err != nil {
		t.Fatal(err)
	}
	pw, err := target.Password(t.Context())
	if err != nil || pw != "cmd-secret-value" {
		t.Fatalf("command provider password = %q, %v", pw, err)
	}

	cfg2, _ := writeSplitFiles(t, `
auth:
  sops_profile:
    username: admin
    allowed_hosts: ["192.0.2.0/24"]
    sops:
      file: credentials.sops.yaml
      key: switches.password
`, `
Host sw2 192.0.2.12
    Uri http://192.0.2.12
    Auth sops_profile
`)
	credPath := filepath.Join(filepath.Dir(cfg2), "credentials.sops.yaml")
	if err := os.WriteFile(credPath, []byte("switches:\n  password: ENC[cipher]\nsops:\n  mac: ENC[mac]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fakeSOPS(t, "switches:\n  password: sops-secret-value\n", true)
	target2, err := Resolve("sw2")
	if err != nil {
		t.Fatal(err)
	}
	pw2, err := target2.Password(t.Context())
	if err != nil || pw2 != "sops-secret-value" {
		t.Fatalf("sops provider password = %q, %v", pw2, err)
	}
}

func TestSSHInventoryRejectsInlinePasswords(t *testing.T) {
	writeSplitFiles(t, "", `
Host sw1
    Uri http://192.0.2.1
    Password secret
`)
	if _, err := Resolve("sw1"); err == nil {
		t.Fatal("inventory must reject inline Password directives")
	}
}
