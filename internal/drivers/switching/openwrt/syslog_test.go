package openwrt

import (
	"crypto/sha256"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestOpenWrtSyslogRespectsNativeDefaultsAndExistingDestinations(t *testing.T) {
	const input = `system.cfg01=system
system.cfg01.log_ip='192.0.2.10'
system.named=system
system.named.log_ip='collector.example'
system.named.log_port='1514'
system.named.log_proto='tcp'
system.named.log_remote='0'
system.ntp=timeserver
system.ntp.enabled='1'`
	state, err := decodeSyslogUCI(input)
	want := switches.SyslogConfig{Destinations: []switches.SyslogDestination{
		{Host: "192.0.2.10", Port: 514, Transport: "udp", Enabled: new(true)},
		{Host: "collector.example", Port: 1514, Transport: "tcp", Enabled: new(false)},
	}}
	if err != nil || !reflect.DeepEqual(state.config, want) {
		t.Fatalf("syslog = %+v, %v; want %+v", state.config, err, want)
	}
	if _, err := state.plan("delete", switches.SyslogIntent{Host: "192.0.2.10"}); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("multi-destination delete: %v", err)
	}
}

func TestOpenWrtSyslogTransactionStagesAndVerifiesOnlyLoggingChange(t *testing.T) {
	for _, tc := range []struct {
		name, action, interference, wantStatus string
	}{
		{"add destination", "create", "", "committed"},
		{"remove destination", "delete", "", "committed"},
		{"replace destination in one write", "replace", "", "committed"},
		{"reject replacement after native drift", "replace", "stale", "stale"},
		{"reject stale live state", "create", "stale", "stale"},
		{"reject unrelated pending updates", "create", "pending", "stale"},
		{"preserve a racing pending update", "create", "racing", ""},
		{"report reload failure", "create", "reload", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const withoutHost = "system.cfg01=system\nsystem.cfg01.hostname='fixture'\nsystem.cfg01.log_port='1514'"
			const withHost = withoutHost + "\nsystem.cfg01.log_ip='collector.example'"
			original, updated := withoutHost, withHost
			operation := "set"
			if tc.action == "delete" {
				original, updated = withHost, withoutHost
				operation = "delete"
			}
			host := "collector.example"
			if tc.action == "replace" {
				host = "replacement.example"
				original, updated = withHost, withoutHost+"\nsystem.cfg01.log_ip='replacement.example'"
			}
			dir := t.TempDir()
			lock := filepath.Join(dir, "lock")
			committed := filepath.Join(dir, "system")
			pending := filepath.Join(dir, "pending")
			input := original
			if tc.interference == "stale" {
				input = strings.Replace(original, "'fixture'", "'changed'", 1)
			}
			if err := os.WriteFile(committed, []byte(input+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			state, err := decodeSyslogUCI(original)
			if err != nil {
				t.Fatal(err)
			}
			state.digest = sha256.Sum256([]byte(original))
			var after switches.SyslogConfig
			if tc.action == "replace" {
				after = switches.SyslogConfig{Enabled: new(true), Destinations: []switches.SyslogDestination{
					{Host: host, Port: 1514, Transport: "udp", Enabled: new(true)},
				}}
			} else {
				result, err := state.plan(tc.action, switches.SyslogIntent{Host: host})
				if err != nil {
					t.Fatal(err)
				}
				after = result.After.(switches.SyslogConfig)
			}
			script := strings.NewReplacer(
				"/var/lock/switchctl-syslog", lock,
				"/etc/config/", dir+"/",
				"/tmp/.uci/system", pending,
				"/var/run/uci/system", filepath.Join(dir, "runtime-pending"),
				"/etc/init.d/log reload", "fixture_reload",
			).Replace(state.writeScript(after))
			const stubs = `
report() { printf '%s\n' "$1"; }
sha256sum() {
  if command -v shasum >/dev/null 2>&1; then shasum -a 256; else command sha256sum; fi
}
uci() {
  case "$*" in
    '-q changes system')
      if [ "$FIXTURE_MODE" = pending ]; then echo "system.cfg01.hostname='pending'"; fi;;
    "-q -C  -X show $FIXTURE_DIR/"*) cat "$6";;
    "-q -C  $FIXTURE_OPERATION $FIXTURE_DIR/"*/system.cfg01.log_ip*)
      [ "$FIXTURE_OPERATION" != set ] || [ "${5##*=}" = "$FIXTURE_HOST" ] || return 1
      printf '%s\n' "$FIXTURE_OPERATION" >> "$FIXTURE_DIR/staged"
      printf '%s\n' "$FIXTURE_UPDATED" > "${5%.cfg01.log_ip*}";;
    *) return 1;;
  esac
}
flock() { [ "$*" = "-xn 9" ]; }
mv() {
  if [ "$FIXTURE_MODE" = racing ]; then
    printf '%s\n' "system.cfg01.hostname='pending'" > "$FIXTURE_PENDING"
  fi
  command mv "$@"
}
fixture_reload() { [ "$FIXTURE_MODE" != reload ]; }
`
			cmd := exec.CommandContext(t.Context(), "sh", "-s")
			cmd.Stdin = strings.NewReader(stubs + script)
			cmd.Env = append(os.Environ(), "FIXTURE_UPDATED="+updated, "FIXTURE_DIR="+dir,
				"FIXTURE_PENDING="+pending, "FIXTURE_OPERATION="+operation, "FIXTURE_MODE="+tc.interference, "FIXTURE_HOST="+host)
			output, err := cmd.CombinedOutput()
			if strings.TrimSpace(string(output)) != tc.wantStatus || (err != nil) != (tc.wantStatus == "") {
				t.Fatalf("status=%q, err=%v; want status %q", output, err, tc.wantStatus)
			}
			data, err := os.ReadFile(committed)
			want := updated
			if tc.wantStatus == "stale" {
				want = input
			}
			if err != nil || strings.TrimSpace(string(data)) != want {
				t.Fatalf("committed state = %q, %v; want %q", data, err, want)
			}
			staged, err := os.ReadFile(filepath.Join(dir, "staged"))
			if tc.wantStatus == "stale" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("stale transaction staged a write: %q, %v", staged, err)
				}
			} else if err != nil || string(staged) != operation+"\n" {
				t.Fatalf("staged edits = %q, %v; want one %s", staged, err, operation)
			}
			if tc.interference == "racing" {
				data, err := os.ReadFile(pending)
				if err != nil || strings.TrimSpace(string(data)) != "system.cfg01.hostname='pending'" {
					t.Fatalf("racing update was lost: %q, %v", data, err)
				}
			}
		})
	}
}

func TestOpenWrtSyslogRuntimeMustMatchHostPortAndTransport(t *testing.T) {
	const runtime = `{"log":{"instances":{"logd":{"running":true},
		"logremote":{"running":true,"command":["/sbin/logread","-f","-h","fixture","-r","collector.example","514","-p","/var/run/logread.2.pid","-u"]}}}}`
	expected := switches.SyslogConfig{Destinations: []switches.SyslogDestination{
		{Host: "collector.example", Port: 514, Transport: "udp"},
	}}
	if !syslogServiceMatches(runtime, expected) {
		t.Fatal("matching live forwarding instance was not recognized")
	}
	for _, live := range []string{
		strings.Replace(runtime, "collector.example", "other.example", 1),
		strings.Replace(runtime, `"514"`, `"1514"`, 1),
		strings.Replace(runtime, `,"-u"`, ``, 1),
		strings.ReplaceAll(runtime, `"running":true`, `"running":false`),
	} {
		if syslogServiceMatches(live, expected) {
			t.Fatalf("accepted divergent runtime: %s", live)
		}
	}
	if syslogServiceMatches(runtime, switches.SyslogConfig{}) {
		t.Fatal("reported deletion despite retaining the forwarding instance")
	}
	expected.Destinations[0].Transport = "tcp"
	tcp := strings.Replace(runtime, `,"-u"`, `,"-P","-u"`, 1)
	tcp = strings.Replace(tcp, `"-h","fixture"`, `"-h","-r"`, 1)
	if !syslogServiceMatches(tcp, expected) {
		t.Fatal("treated a hostname or prefix as a logread flag")
	}
}

func TestOpenWrtSyslogUsesOnlyQualifiedSystemOptions(t *testing.T) {
	const input = `system.cfg01=system
system.cfg01.hostname='fixture'
system.cfg01.log_port='1514'
system.cfg01.log_proto='tcp'
system.cfg01.log_remote='off'`
	state, err := decodeSyslogUCI(input)
	if err != nil {
		t.Fatal(err)
	}
	result, err := state.plan("create", switches.SyslogIntent{Host: "collector.example"})
	want := switches.SyslogConfig{Enabled: new(true), Destinations: []switches.SyslogDestination{
		{Host: "collector.example", Port: 1514, Transport: "tcp", Enabled: new(true)},
	}}
	if err != nil || !result.Changed || !reflect.DeepEqual(result.After, want) {
		t.Fatalf("create = %+v, %v; want %+v", result, err, want)
	}
	changed, err := decodeSyslogUCI(strings.Replace(input, "'1514'", "'1515'", 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := changed.plan("create", switches.SyslogIntent{Host: "collector.example",
		Expected: &state.config, ExpectedAfter: &want}); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("changed port after preview: %v", err)
	}
}

func TestOpenWrtSyslogValidatorDefaultsAndHostSyntax(t *testing.T) {
	const input = `system.cfg01=system
system.cfg01.log_port=''
system.cfg01.log_proto=''
system.cfg01.log_remote='disabled'`
	state, err := decodeSyslogUCI(input)
	if err != nil || *state.config.Enabled || state.defaults.Port != 514 || state.defaults.Transport != "udp" {
		t.Fatalf("stock validator settings = %+v, %v", state, err)
	}
	if _, err := state.plan("create", switches.SyslogIntent{Host: "collector.example."}); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("stock OpenWrt rejects a trailing DNS dot, preview returned %v", err)
	}
}
