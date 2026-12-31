package config_test

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/snmpadapter"
	"github.com/cavanaug/lancontrol/internal/snmpadapter/config"
)

const v3Target = `{
	"id": "Core-1",
	"listen": "127.0.0.1:1161",
	"switch": {
		"host": "switch-a.invalid",
		"username": "monitor",
		"password_env": "TEST_SNMPD_SWITCH"
	},
	"snmp": {
		"v3": {
			"enabled": true,
			"users": [{
				"username": "reader",
				"access": "read",
				"auth_protocol": "SHA256",
				"auth_passphrase_env": "TEST_SNMPD_AUTH",
				"privacy_protocol": "AES128",
				"privacy_passphrase_env": "TEST_SNMPD_PRIVACY"
			}]
		}
	}
}`

const testEnterpriseField = `"engine_enterprise":32473,`

func setDummySecrets(t *testing.T) {
	t.Helper()
	t.Setenv("TEST_SNMPD_SWITCH", " test-switch-secret ")
	t.Setenv("TEST_SNMPD_AUTH", "test-auth-secret")
	t.Setenv("TEST_SNMPD_PRIVACY", "test-privacy-secret")
	t.Setenv("TEST_SNMPD_COMMUNITY", "test-community")
}

func document(t *testing.T, stateDir, poll, targets string) string {
	t.Helper()
	state, err := json.Marshal(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	return `{` + testEnterpriseField + `"state_dir":` + string(state) + `,"poll":` + poll + `,"targets":[` + targets + `]}`
}

func writeConfig(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snmpd.json")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadDefaultsWithoutNetworkOrStateWrites(t *testing.T) {
	setDummySecrets(t)
	stateDir := t.TempDir()
	got, err := config.Load(writeConfig(t, document(t, stateDir, `{}`, v3Target)))
	if err != nil {
		t.Fatal(err)
	}
	if got.StateDir != stateDir || len(got.Targets) != 1 || got.AllowNativeSNMPTargets {
		t.Fatal("wrong state directory, target count, or native SNMP default")
	}
	target := got.Targets[0]
	if target.ID != "Core-1" || target.Listen != netip.MustParseAddrPort("127.0.0.1:1161") {
		t.Fatal("wrong target identity or listener")
	}
	if target.Switch.Host != "switch-a.invalid" || target.Switch.Username != "monitor" ||
		target.Switch.Password != " test-switch-secret " || !target.Switch.VerifiedOnly || target.Switch.AllowHTTP {
		t.Fatal("wrong backend settings")
	}
	if target.SNMP.Community != "" || len(target.SNMP.Users) != 1 || target.SNMP.Users[0] != (config.User{
		Name: "reader", AuthPassphrase: "test-auth-secret", PrivacyPassphrase: "test-privacy-secret",
	}) {
		t.Fatal("wrong SNMP settings")
	}
	if target.Refresh != snmpadapter.DefaultRefreshOptions() {
		t.Fatal("wrong refresh defaults")
	}
	entries, err := os.ReadDir(stateDir)
	if err != nil || len(entries) != 0 {
		t.Fatal("load must leave the state directory empty")
	}
}

func TestLoadExplicitV2cAndPollOverrides(t *testing.T) {
	setDummySecrets(t)
	first := strings.Replace(v3Target, `"host": "switch-a.invalid",`, `"host": "http://switch-a.invalid:8080", "allow_http": true, "verified_only": false,`, 1)
	first = first[:strings.Index(first, `"snmp":`)] +
		`"snmp":{"v2c":{"enabled":true,"community_env":"TEST_SNMPD_COMMUNITY"}}}`
	second := strings.NewReplacer("Core-1", "Aux-2", "127.0.0.1", "127.0.0.2",
		"switch-a.invalid", "switch-b.invalid", `"SHA256"`, `"SHA-256"`, `"AES128"`, `"AES-128"`).Replace(v3Target)
	poll := `{"port_interval":"6s","port_max_age":"45s","system_interval":"6s","system_max_age":"5m","timeout":"1.5s"}`
	raw := document(t, t.TempDir(), poll, first+","+second)
	got, err := config.Load(writeConfig(t, `{"allow_native_snmp_targets":true,`+raw[1:]))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Targets) != 2 || !got.AllowNativeSNMPTargets {
		t.Fatal("wrong target count or native SNMP opt-in not applied")
	}
	legacy := got.Targets[0]
	if legacy.SNMP.Community != "test-community" || len(legacy.SNMP.Users) != 0 ||
		legacy.Switch.VerifiedOnly || !legacy.Switch.AllowHTTP {
		t.Fatal("explicit v2c, HTTP, or draft setting not applied")
	}
	want := snmpadapter.RefreshOptions{
		PortInterval: 6 * time.Second, PortMaxAge: 45 * time.Second,
		SystemInterval: 6 * time.Second, SystemMaxAge: 5 * time.Minute, Timeout: 1500 * time.Millisecond,
	}
	for _, target := range got.Targets {
		if target.Refresh != want {
			t.Fatal("poll settings not applied to both targets")
		}
	}
}

func TestLoadEngineEnterpriseBounds(t *testing.T) {
	setDummySecrets(t)
	base := document(t, t.TempDir(), `{}`, v3Target)
	for _, tt := range []struct {
		name, field string
		want        uint32
	}{
		{name: "missing"},
		{name: "zero", field: `"engine_enterprise":0,`},
		{name: "negative", field: `"engine_enterprise":-1,`},
		{name: "high bit set", field: `"engine_enterprise":2147483648,`},
		{name: "uint32 overflow", field: `"engine_enterprise":4294967296,`},
		{name: "fraction", field: `"engine_enterprise":1.5,`},
		{name: "string", field: `"engine_enterprise":"32473",`},
		{name: "lower boundary", field: `"engine_enterprise":1,`, want: 1},
		{name: "upper boundary", field: `"engine_enterprise":2147483647,`, want: 2147483647},
	} {
		t.Run(tt.name, func(t *testing.T) {
			text := strings.Replace(base, testEnterpriseField, tt.field, 1)
			resolved, err := config.Load(writeConfig(t, text))
			if tt.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "engine_enterprise") {
					t.Fatalf("wanted an engine_enterprise error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if resolved.EngineEnterprise != tt.want {
				t.Fatalf("engine enterprise = %d, want %d", resolved.EngineEnterprise, tt.want)
			}
		})
	}
}

func TestLoadEngineEnterpriseRequiredOnlyWithV3Users(t *testing.T) {
	setDummySecrets(t)
	legacy := `{
		"id": "legacy",
		"listen": "127.0.0.2:1161",
		"switch":{"host":"switch-b.invalid","password_env":"TEST_SNMPD_SWITCH"},
		"snmp":{"v2c":{"enabled":true,"community_env":"TEST_SNMPD_COMMUNITY"}}
	}`
	stateDir := t.TempDir()
	text := strings.Replace(document(t, stateDir, `{}`, legacy), testEnterpriseField, "", 1)
	resolved, err := config.Load(writeConfig(t, text))
	if err != nil || resolved.EngineEnterprise != 0 {
		t.Fatalf("v2c-only config without enterprise: value = %d, error = %v", resolved.EngineEnterprise, err)
	}

	text = strings.Replace(document(t, stateDir, `{}`, legacy+","+v3Target), testEnterpriseField, "", 1)
	if _, err = config.Load(writeConfig(t, text)); err == nil || !strings.Contains(err.Error(), "engine_enterprise") {
		t.Fatalf("wanted an engine_enterprise error for mixed targets, got %v", err)
	}
}

func TestLoadOpenWrtUsesKeyAuthenticationWithoutPassword(t *testing.T) {
	setDummySecrets(t)
	base := `{
		"id": "openwrt",
		"listen": "127.0.0.1:1161",
		"switch":{"host":"ssh://monitor@switch.invalid:2222/br-lan","verified_only":false},
		"snmp":{"v2c":{"enabled":true,"community_env":"TEST_SNMPD_COMMUNITY"}}
	}`
	dir := t.TempDir()
	got, err := config.Load(writeConfig(t, document(t, dir, `{}`, base)))
	if err != nil {
		t.Fatal(err)
	}
	if backend := got.Targets[0].Switch; backend.Host != "ssh://monitor@switch.invalid:2222/br-lan" || backend.Password != "" {
		t.Fatalf("unexpected OpenWrt config: host=%s, password set=%t", backend.Host, backend.Password != "")
	}
	for _, invalid := range []string{
		strings.Replace(base, "monitor@", "monitor:fixture-secret@", 1),
		strings.Replace(base, `"verified_only":false`, `"verified_only":false,"password_env":"TEST_SNMPD_SWITCH"`, 1),
		strings.Replace(base, `"verified_only":false`, `"verified_only":false,"username":"other"`, 1),
		strings.Replace(base, `,"verified_only":false`, "", 1),
	} {
		if _, err := config.Load(writeConfig(t, document(t, dir, `{}`, invalid))); err == nil || strings.Contains(err.Error(), "fixture-secret") {
			t.Fatalf("invalid OpenWrt configuration: got error %v", err)
		}
	}
}

func TestLoadDoesNotResolveDisabledV2cCommunity(t *testing.T) {
	setDummySecrets(t)
	t.Setenv("TEST_SNMPD_COMMUNITY", "")
	for _, enabled := range []string{"", `"enabled":false,`} {
		target := strings.Replace(v3Target, `"v3":`, `"v2c":{`+enabled+`"community_env":"TEST_SNMPD_COMMUNITY"},"v3":`, 1)
		got, err := config.Load(writeConfig(t, document(t, t.TempDir(), `{}`, target)))
		if err != nil {
			t.Fatal(err)
		}
		if got.Targets[0].SNMP.Community != "" {
			t.Fatal("implicit or disabled v2c must remain off")
		}
	}
}

func TestLoadBothProtocolsWithIPv6Listener(t *testing.T) {
	setDummySecrets(t)
	target := `{
		"id": "office",
		"listen": "[::1]:1161",
		"switch": {"host":"192.0.2.10","password_env":"TEST_SNMPD_SWITCH"},
		"snmp": {
			"v2c": {"enabled":true,"community_env":"TEST_SNMPD_COMMUNITY"},
			"v3": {"users":[{
				"username":"reader",
				"auth_passphrase_env":"TEST_SNMPD_AUTH",
				"privacy_passphrase_env":"TEST_SNMPD_PRIVACY"
			}]}
		}
	}`
	got, err := config.Load(writeConfig(t, document(t, t.TempDir(), `{}`, target)))
	if err != nil {
		t.Fatal(err)
	}
	resolved := got.Targets[0]
	if resolved.Listen != netip.MustParseAddrPort("[::1]:1161") || resolved.SNMP.Community == "" || len(resolved.SNMP.Users) != 1 {
		t.Fatal("wrong listener or explicit v2c / implicit v3 settings")
	}
}

func TestLoadRejectsInvalidTargets(t *testing.T) {
	setDummySecrets(t)
	stateDir := t.TempDir()
	for _, tt := range []struct {
		name, old, replacement, diagnostic string
	}{
		{"path traversal", "Core-1", "../core", ".id"},
		{"Windows separator", "Core-1", `x\\y`, ".id"},
		{"reserved filename", "Core-1", "CoM2", ".id"},
		{"empty id", "Core-1", "", ".id"},
		{"listener port missing", "127.0.0.1:1161", "127.0.0.1", ".listen"},
		{"listener port zero", "127.0.0.1:1161", "127.0.0.1:0", ".listen"},
		{"listener port out of range", "127.0.0.1:1161", "127.0.0.1:65536", ".listen"},
		{"listener hostname", "127.0.0.1:1161", "localhost:1161", ".listen"},
		{"listener port name", "127.0.0.1:1161", "127.0.0.1:snmp", ".listen"},
		{"invalid backend port", "switch-a.invalid", "switch-a.invalid:99999", ".switch.host"},
		{"inline backend credentials", "switch-a.invalid", "https://monitor:test-auth-secret@switch-a.invalid", ".switch.host"},
		{"HTTP without opt-in", "switch-a.invalid", "http://switch-a.invalid", ".switch.host"},
		{"missing switch password env", `"password_env": "TEST_SNMPD_SWITCH"`, `"verified_only": true`, ".password_env"},
		{"inline switch password", `"password_env": "TEST_SNMPD_SWITCH"`, `"password": "test-auth-secret"`, "unknown field"},
		{"missing auth secret", "TEST_SNMPD_AUTH", "TEST_SNMPD_MISSING", ".auth_passphrase_env"},
		{"short privacy secret", "TEST_SNMPD_PRIVACY", "TEST_SNMPD_SHORT", ".privacy_passphrase_env"},
		{"empty privacy secret", "TEST_SNMPD_PRIVACY", "TEST_SNMPD_EMPTY", ".privacy_passphrase_env"},
		{"SHA-1", "SHA256", "SHA", ".auth_protocol"},
		{"explicit empty authentication algorithm", "SHA256", "", ".auth_protocol"},
		{"AES-256", "AES128", "AES256", ".privacy_protocol"},
		{"write access", `"access": "read"`, `"access": "write"`, ".access"},
		{"write flag", `"snmp": {`, `"snmp": {"writes_enabled": false,`, "unknown field"},
		{"empty username", `"username": "reader"`, `"username": ""`, ".username"},
		{"v3 disabled with users", `"enabled": true`, `"enabled": false`, ".v3"},
		{"no enabled version", v3Target[strings.Index(v3Target, `"snmp":`):], `"snmp": {}}`, ".snmp"},
		{"v2c enabled without community", `"v3":`, `"v2c":{"enabled":true},"v3":`, ".community_env"},
		{"duplicate v3 user", "}]", "}, {\"username\":\"reader\"}]", ".username"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TEST_SNMPD_EMPTY", "")
			t.Setenv("TEST_SNMPD_SHORT", "secret")
			target := strings.Replace(v3Target, tt.old, tt.replacement, 1)
			_, err := config.Load(writeConfig(t, document(t, stateDir, `{}`, target)))
			if err == nil || !strings.Contains(err.Error(), tt.diagnostic) {
				t.Fatalf("wanted error about %s; got %v", tt.diagnostic, err)
			}
			for _, secret := range []string{"test-switch-secret", "test-auth-secret", "test-privacy-secret"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatal("configuration error disclosed a secret")
				}
			}
		})
	}
}

func TestLoadRejectsCollisions(t *testing.T) {
	setDummySecrets(t)
	for _, tt := range []struct {
		name, firstListen, secondListen, secondID, secondHost, diagnostic string
	}{
		{"exact ID", "127.0.0.1:1161", "127.0.0.2:1161", "Core-1", "switch-b.invalid", ".id"},
		{"case-folded ID", "127.0.0.1:1161", "127.0.0.2:1161", "core-1", "switch-b.invalid", ".id"},
		{"same listener", "127.0.0.1:1161", "127.0.0.1:1161", "second", "switch-b.invalid", ".listen"},
		{"IPv4-mapped listener", "127.0.0.1:1161", "[::ffff:127.0.0.1]:1161", "second", "switch-b.invalid", ".listen"},
		{"IPv4 wildcard after specific", "127.0.0.1:1161", "0.0.0.0:1161", "second", "switch-b.invalid", ".listen"},
		{"IPv6 wildcard before IPv6", "[::]:1161", "[::1]:1161", "second", "switch-b.invalid", ".listen"},
		{"dual-stack wildcard before IPv4", "[::]:1161", "127.0.0.1:1161", "second", "switch-b.invalid", ".listen"},
		{"same backend different listener", "127.0.0.1:1161", "127.0.0.1:1162", "second", "switch-a.invalid", ".switch.host"},
		{"equivalent backend", "127.0.0.1:1161", "127.0.0.1:1162", "second", "https://SWITCH-A.INVALID:443/", ".switch.host"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			first := strings.Replace(v3Target, "127.0.0.1:1161", tt.firstListen, 1)
			second := strings.NewReplacer("Core-1", tt.secondID, "127.0.0.1:1161", tt.secondListen, "switch-a.invalid", tt.secondHost).Replace(v3Target)
			_, err := config.Load(writeConfig(t, document(t, t.TempDir(), `{}`, first+","+second)))
			if err == nil || !strings.Contains(err.Error(), tt.diagnostic) {
				t.Fatalf("wanted collision on %s; got %v", tt.diagnostic, err)
			}
		})
	}
}

func TestLoadRejectsMalformedOrAmbiguousJSON(t *testing.T) {
	setDummySecrets(t)
	valid := document(t, t.TempDir(), `{}`, v3Target)
	for _, tt := range []struct {
		name, text string
	}{
		{"YAML", "state_dir: /var/lib/snmpd\n"},
		{"trailing document", valid + `{}`},
		{"trailing junk", valid + `;`},
		{"unknown root field", strings.Replace(valid, `"poll":`, `"unexpected":true,"poll":`, 1)},
		{"uppercase field", strings.Replace(valid, `"password_env"`, `"PASSWORD_ENV"`, 1)},
		{"duplicate field", strings.Replace(valid, `"enabled": true`, `"enabled": false, "enabled": true`, 1)},
		{"escaped duplicate field", strings.Replace(valid, `"enabled": true`, `"enabl\u0065d": false, "enabled": true`, 1)},
		{"null optional field", strings.Replace(valid, `"poll":{}`, `"poll":null`, 1)},
		{"incorrect boolean type", strings.Replace(valid, `"enabled": true`, `"enabled": "true"`, 1)},
		{"empty targets", document(t, t.TempDir(), `{}`, "")},
		{"secret entered as key", strings.Replace(valid, `"password_env"`, `"test-auth-secret"`, 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Load(writeConfig(t, tt.text))
			if err == nil {
				t.Fatal("accepted malformed or ambiguous config")
			}
			if strings.Contains(err.Error(), "test-auth-secret") {
				t.Fatal("configuration error disclosed a secret")
			}
		})
	}
}

func TestLoadRejectsInvalidPollingBounds(t *testing.T) {
	setDummySecrets(t)
	for _, tt := range []struct {
		poll, diagnostic string
	}{
		{`{"timeout":"-1s"}`, "poll.timeout"},
		{`{"timeout":"0s"}`, "poll.timeout"},
		{`{"timeout":""}`, "poll.timeout"},
		{`{"timeout":"5"}`, "poll.timeout"},
		{`{"timeout":5000}`, "poll.timeout"},
		{`{"timeout":"100000000000000h"}`, "poll.timeout"},
		{`{"port_interval":"250ms"}`, "poll.port_interval must be at least 6s"},
		{`{"system_interval":"5999ms"}`, "poll.system_interval must be at least 6s"},
		{`{"port_max_age":"59s"}`, "poll.port_max_age"},
		{`{"system_interval":"20m"}`, "poll.system_max_age"},
	} {
		t.Run(tt.poll, func(t *testing.T) {
			_, err := config.Load(writeConfig(t, document(t, t.TempDir(), tt.poll, v3Target)))
			if err == nil || !strings.Contains(err.Error(), tt.diagnostic) {
				t.Fatalf("wanted error about %s; got %v", tt.diagnostic, err)
			}
		})
	}
}

func TestLoadRequiresProvisionedStateDirectory(t *testing.T) {
	setDummySecrets(t)
	missing := filepath.Join(t.TempDir(), "missing")
	file := writeConfig(t, "")
	for _, state := range []string{"", missing, file} {
		_, err := config.Load(writeConfig(t, document(t, state, `{}`, v3Target)))
		if err == nil || !strings.Contains(err.Error(), "state_dir") {
			t.Fatalf("wanted state_dir error; got %v", err)
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("load must not create a missing state directory")
	}
}

func TestLoadRejectsSymlinkStateDirectory(t *testing.T) {
	setDummySecrets(t)
	link := filepath.Join(t.TempDir(), "state-link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skipf("cannot create a symlink: %v", err)
	}
	_, err := config.Load(writeConfig(t, document(t, link+string(os.PathSeparator), `{}`, v3Target)))
	if err == nil || !strings.Contains(err.Error(), "state_dir") {
		t.Fatalf("wanted state_dir error for a symlink; got %v", err)
	}
}
