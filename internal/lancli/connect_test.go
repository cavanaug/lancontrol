//go:build !windows

package lancli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestOpenDeviceComposesSelectedBridgeAndWirelessOverOneSSHSession(t *testing.T) {
	count := useOpenWrtSSHFixture(t, "mixed")
	var out bytes.Buffer
	d, err := openDevice(t.Context(), target{Host: "ssh://root@192.0.2.2/br-lan"}, nil, &out, &out, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Wired == nil || d.Wireless == nil {
		t.Fatal("expected both qualified consoles")
	}
	if !slices.Contains(d.Wired.Commands(), "show vlan") || slices.Contains(d.Wired.Commands(), "show radios") ||
		!slices.Contains(d.Wireless.Commands(), "show radios") || slices.Contains(d.Wireless.Commands(), "show vlan") {
		t.Fatal("console help did not follow the qualified capability")
	}
	if err := d.Wired.Execute(t.Context(), []string{"show", "vlan"}); err != nil || !strings.Contains(out.String(), "42") {
		t.Fatalf("wired command output %q, err %v", out.String(), err)
	}
	out.Reset()
	if err := d.Wireless.Execute(t.Context(), []string{"show", "radios"}); err != nil || !strings.Contains(out.String(), "radio0") {
		t.Fatalf("wireless command output %q, err %v", out.String(), err)
	}
	if attempts, err := os.ReadFile(count); err != nil || string(attempts) != "login\n" {
		t.Fatalf("SSH process attempts %q, err %v", attempts, err)
	}
}

func TestVisualRequiresOneNamedPaneOnMixedDevice(t *testing.T) {
	useOpenWrtSSHFixture(t, "mixed")
	var out bytes.Buffer
	d, err := openDevice(t.Context(), target{Host: "ssh://root@192.0.2.2/br-lan"}, nil, &out, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := bindSession(d, &out, io.Discard)
	for _, name := range []string{"show visual ports", "show visual wireless", "show visual vlan", "show visual vlan all"} {
		if !slices.Contains(s.commands(), name) {
			t.Errorf("connected help missing %q", name)
		}
	}
	if slices.Contains(s.commands(), "show visual lag") || slices.Contains(s.commands(), "show visual") ||
		slices.Contains(s.commands(), "show visual poe") {
		t.Fatal("connected help advertised an unavailable or incomplete command")
	}
	if err := s.execute(t.Context(), []string{"show", "visual"}); err == nil || !strings.Contains(err.Error(), "show visual requires a pane") || out.Len() != 0 {
		t.Fatalf("bare visual output %q, err %v", out.String(), err)
	}
	for _, pane := range []struct{ name, title, other string }{
		{"ports", "Visual-Ports", "Visual-Wireless"},
		{"wireless", "Visual-Wireless", "Visual-Ports"},
	} {
		out.Reset()
		if err := s.execute(t.Context(), []string{"show", "visual", pane.name}); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		if !strings.Contains(text, pane.title) || strings.Contains(text, pane.other) {
			t.Fatalf("expected only %s:\n%s", pane.title, text)
		}
		if !strings.Contains(s.prompt(), "192.0.2.2") || strings.Contains(text, "192.0.2.2") {
			t.Fatal("the management address belongs in the prompt, not the visual pane")
		}
	}
}

type visualPoEFixture []switches.PoEPort

func (visualPoEFixture) Identity() switches.Identity { return switches.Identity{Model: "Fixture"} }
func (visualPoEFixture) Close()                      {}

func (f visualPoEFixture) PoE(context.Context) ([]switches.PoEPort, error) { return f, nil }

func (visualPoEFixture) PortStatus(context.Context) ([]switches.PortStatus, error) {
	return []switches.PortStatus{{Port: "1"}, {Port: "2"}, {Port: "3"}, {Port: "4"}, {Port: "5"}}, nil
}

func TestVisualPoEShowsCapablePortsEvenWhenIdle(t *testing.T) {
	f := visualPoEFixture{
		{PoEConfig: switches.PoEConfig{Port: "1", Enabled: true}, Status: "delivering", PowerDrawWatts: 7.2, Standard: switches.PoE8023at},
		{PoEConfig: switches.PoEConfig{Port: "2", Enabled: true}, Status: "delivering", PowerDrawWatts: 45, Standard: switches.PoE8023bt},
		{PoEConfig: switches.PoEConfig{Port: "3", Enabled: true}, Status: "searching", Standard: switches.PoE8023at},
		{PoEConfig: switches.PoEConfig{Port: "4", Enabled: true}, Status: "delivering", PowerDrawWatts: 3.2, Standard: switches.PoE8023af},
	}
	var out bytes.Buffer
	wired := switchcli.NewLanConsole(&switches.Connection{
		Session: f, Services: switches.Services{Status: f, PoERead: f},
	}, "", nil, &out, nil)
	s := &commandSession{wired: wired, out: &out}
	if !slices.Contains(s.commands(), "show visual poe") {
		t.Error("connected help does not list the PoE view")
	}
	if err := s.execute(t.Context(), []string{"show", "visual", "poe"}); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"Visual-PoE", "󰎩 01", "󱐋 02", "󰎩 03", "󰎦 04",
		"▌ 7W ▐ ▌45W ▐ ▌    ▐ ▌ 3W ▐ ▌    ▐",
		"󰎦 802.3af 15W PoE", "󰎩 802.3at 30W PoE+", "󰎬 802.3bt 60W PoE++", "󰎮 802.3bt 90W PoE++",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "󱐌 05") || strings.Contains(text, "󱐋 05") || strings.Contains(text, "▌ .") {
		t.Errorf("unexpected marker:\n%s", text)
	}
}

func TestWirelessVisualMovesManagementHostToPrompt(t *testing.T) {
	useOpenWrtSSHFixture(t, "wireless")
	var out bytes.Buffer
	d, err := openDevice(t.Context(), target{Host: "ssh://root@192.0.2.2"}, nil, &out, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := bindSession(d, &out, io.Discard)
	if err := s.execute(t.Context(), []string{"show", "visual", "wireless"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.prompt(), "192.0.2.2") || strings.Contains(out.String(), "192.0.2.2") || !strings.Contains(out.String(), "Visual-Wireless") {
		t.Fatal("wireless pane did not leave the management host to the prompt")
	}
}

func TestRunningConfigComposesWiredAndWirelessFromOneConnection(t *testing.T) {
	count := useOpenWrtSSHFixture(t, "mixedconfig")
	var out bytes.Buffer
	d, err := openDevice(t.Context(), target{Host: "ssh://root@[2001:db8::2]/br-lan"}, nil, &out, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := bindSession(d, &out, io.Discard)
	if err := s.execute(t.Context(), []string{"show", "running-config", "sanitized"}); err != nil {
		diagnostic := d.Wired.Execute(t.Context(), []string{"show", "running-config"})
		t.Fatalf("combined view: %v; wired fixture diagnostic: %v", err, diagnostic)
	}
	text := out.String()
	if !strings.HasPrefix(text, "! lanctl section switch\n") {
		t.Fatalf("expected running-config to start with the first section, got:\n%s", text)
	}
	for _, stanza := range []string{"\nhostname fixture\n", "\nvlan 42\n", "\nradio 24ghz\n", "\nwlan \"Fixture WiFi\"\n"} {
		if strings.Count(text, stanza) != 1 {
			t.Fatalf("expected one %q in composed output, got:\n%s", stanza, text)
		}
	}
	if attempts, err := os.ReadFile(count); err != nil || string(attempts) != "login\n" {
		t.Fatalf("SSH process attempts %q, err %v", attempts, err)
	}
}

func TestRunningConfigWLANSelectorOnMixedConnection(t *testing.T) {
	useOpenWrtSSHFixture(t, "mixedconfig")
	var out bytes.Buffer
	d, err := openDevice(t.Context(), target{Host: "ssh://root@[2001:db8::2]/br-lan"}, nil, &out, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := bindSession(d, &out, io.Discard)
	for _, selector := range []string{
		"show running-config interfaces [PORT]", "show running-config section COMMAND",
		"show running-config wlan [SSID]", "show running-config wlan SSID --key-profile ALIAS",
	} {
		if !slices.Contains(s.commands(), selector) {
			t.Errorf("connected help missing %q", selector)
		}
	}
	// There is no configured backup key and this is not a terminal. Reading
	// wireless as part of this wired selection would fail the display guard.
	if err := s.execute(t.Context(), []string{"show", "running-config", "section", "vlan", "42"}); err != nil ||
		!strings.Contains(out.String(), "\nvlan 42\n") || strings.Contains(out.String(), "\nwlan ") {
		t.Fatalf("wired selection consulted the wireless display: %v, %q", err, &out)
	}
	for _, args := range [][]string{{"wlan", "sanitized"}, {"wlan", "Fixture WiFi", "sanitized"}} {
		out.Reset()
		if err := s.execute(t.Context(), append([]string{"show", "running-config"}, args...)); err != nil {
			t.Fatal(err)
		}
		text := out.String()
		if !strings.Contains(text, "\nwlan \"Fixture WiFi\"\n   radio policy dot11 24ghz\n") ||
			strings.Contains(text, "\nradio ") || strings.Contains(text, "\nhostname ") || strings.Contains(text, "\ninterface ") {
			t.Fatalf("wrong WLAN selection: %s", text)
		}
		if strings.Contains(text, "\nwlan \"Other WiFi\"\n") != (len(args) == 2) {
			t.Fatalf("wrong scope for WLAN selector %v: %s", args, text)
		}
	}
	out.Reset()
	if err := s.execute(t.Context(), []string{"show", "running-config", "wlan", "fixture wifi", "sanitized"}); err == nil ||
		!strings.Contains(err.Error(), "no running WLAN matches") || out.Len() != 0 {
		t.Fatalf("case-mismatched selector returned %v, %q", err, &out)
	}
}

func TestWirelessAPIUsesTheSameExplicitBridgeURI(t *testing.T) {
	count := useOpenWrtSSHFixture(t, "mixed")
	var out, stderr bytes.Buffer
	if rc := runAPI(t.Context(), []string{"get", "/radios", "--host", "ssh://root@192.0.2.2/br-lan"}, nil, &out, &stderr, "test-version"); rc != 0 ||
		!strings.Contains(out.String(), `"id":"radio0"`) {
		t.Fatalf("expected wireless data at the unified SSH endpoint, exit %d: %s %s", rc, &out, &stderr)
	}
	if attempts, err := os.ReadFile(count); err != nil || string(attempts) != "login\n" {
		t.Fatalf("SSH process attempts %q, err %v", attempts, err)
	}
}

func TestOpenDeviceDetectsBothCapabilitiesAfterPublicLuCIFingerprint(t *testing.T) {
	count := useOpenWrtSSHFixture(t, "mixed")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" {
			t.Errorf("discovery sent credentials: %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Path == "/" {
			fmt.Fprint(w, `<a href="/cgi-bin/luci/">LuCI - Lua Configuration Interface</a>`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	config := filepath.Join(t.TempDir(), "config.yaml")
	endpoint := strings.TrimPrefix(server.URL, "http://")
	// Alias resolution supplies the endpoint and user without making an
	// inventory type or model hint authoritative for capability dispatch.
	content := fmt.Sprintf("devices:\n  fixture:\n    host: %q\n    type: wifi\n    vendor: NETGEAR\n    model: GS324T\n    username: root\n", endpoint)
	if err := os.WriteFile(config, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", config)
	d, err := openDevice(t.Context(), target{Host: "fixture"}, nil, io.Discard, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Wired == nil || d.Wireless == nil {
		t.Fatal("automatic SSH did not compose both capabilities")
	}
	if attempts, err := os.ReadFile(count); err != nil || string(attempts) != "login\n" {
		t.Fatalf("SSH attempts %q, err %v", attempts, err)
	}
}

func TestOpenDeviceDistinguishesCapabilityMissesFromFailures(t *testing.T) {
	for _, tc := range []struct {
		mode, bridge, wantError string
		wired, wireless         bool
	}{
		{mode: "wired", wired: true},
		{mode: "emptywireless", wired: true},
		{mode: "wireless", wireless: true},
		{mode: "none", wantError: "neither a qualifying DSA bridge nor wireless radios"},
		{mode: "wireless", bridge: "/br-absent", wantError: "is not a VLAN-filtering bridge"},
		{mode: "topologyfail", wantError: "DSA topology command failed"},
		{mode: "wirelessfail", wantError: "could not read OpenWrt wireless inventory"},
		{mode: "wirelessdrop", wantError: "could not read OpenWrt wireless inventory"},
		{mode: "authfail", wantError: "host key"},
	} {
		t.Run(tc.mode+tc.bridge, func(t *testing.T) {
			count := useOpenWrtSSHFixture(t, tc.mode)
			d, err := openDevice(t.Context(), target{Host: "ssh://192.0.2.2" + tc.bridge}, nil, io.Discard, io.Discard, nil)
			if d != nil {
				defer d.Close()
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || d != nil {
					t.Fatalf("expected terminal error containing %q without a session; got %v, %v", tc.wantError, d, err)
				}
			} else if err != nil || d == nil || (d.Wired != nil) != tc.wired || (d.Wireless != nil) != tc.wireless {
				t.Fatalf("want wired=%v wireless=%v; got %v, %v", tc.wired, tc.wireless, d, err)
			}
			if attempts, err := os.ReadFile(count); err != nil || string(attempts) != "login\n" {
				t.Fatalf("SSH attempts %q, err %v", attempts, err)
			}
		})
	}
}

func TestOpenDeviceDoesNotTrySSHAfterWebLoginFailure(t *testing.T) {
	count := useOpenWrtSSHFixture(t, "mixed")
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	logins := make(chan struct{}, 8)
	const login = `<title>SL-SWTGW218AS</title><form name="login" method="post" action="login.cgi"><input name="username"><input name="password"><input name="Response"></form>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/login.cgi":
			logins <- struct{}{}
			http.Error(w, "fixture login rejected", http.StatusUnauthorized)
		case r.Method == http.MethodGet && r.URL.Path == "/login.cgi":
			fmt.Fprint(w, login)
		case r.URL.Path == "/":
			t.Error("SSH fingerprint was requested after web login")
			fmt.Fprint(w, `<a href="/cgi-bin/luci/">LuCI - Lua Configuration Interface</a>`)
		default:
			t.Errorf("unexpected subsequent web probe: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	d, err := openDevice(t.Context(), target{Host: strings.TrimPrefix(server.URL, "http://"), Username: "fixture"}, nil, io.Discard, io.Discard, nil)
	if d != nil || err == nil || !strings.Contains(err.Error(), "switch login") || len(logins) != 1 {
		t.Fatalf("web auth failure returned %v, %v, posts=%d", d, err, len(logins))
	}
	if _, err := os.Stat(count); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("web auth failure launched SSH: %v", err)
	}
}

func TestOpenDeviceLocalReplaysDoNotDiscoverNetwork(t *testing.T) {
	count := useOpenWrtSSHFixture(t, "mixed")
	wired, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, want string
		target     target
	}{
		{"JetStream", "show vlan", target{Host: (&url.URL{Scheme: "jetstream-fixture", Path: wired, OmitHost: false}).String()}},
		{"Omada", "show wlans", target{Replay: "../drivers/wireless/omada/testdata/eap773-v2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			d, err := openDevice(t.Context(), tc.target, nil, &out, io.Discard, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if tc.target.Replay != "" {
				if d.Wired != nil || d.Wireless == nil || !slices.Contains(d.Wireless.Commands(), tc.want) || slices.Contains(d.Wireless.Commands(), "configure session") {
					t.Fatal("Omada replay advertised incorrect capabilities")
				}
			} else if d.Wireless != nil || d.Wired == nil || !slices.Contains(d.Wired.Commands(), tc.want) {
				t.Fatal("JetStream replay advertised incorrect capabilities")
			} else {
				if err := d.Wired.Execute(t.Context(), strings.Fields(tc.want)); err != nil {
					t.Fatal(err)
				}
				header, _, _ := strings.Cut(out.String(), "\n")
				if strings.Join(strings.Fields(header), " ") != "VLAN Name Status Ports" {
					t.Fatalf("JetStream replay did not use the EOS VLAN table: %s", &out)
				}
			}
		})
	}
	if d, err := openDevice(t.Context(), target{Host: "jetstream-fixture://device.example/absolute/dir"}, nil, io.Discard, io.Discard, nil); d != nil || !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("nonlocal fixture URI returned %v, %v", d, err)
	}
	if _, err := os.Stat(count); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local replay launched SSH: %v", err)
	}
}

func useOpenWrtSSHFixture(t *testing.T, mode string) string {
	t.Helper()
	dir := t.TempDir()
	count := filepath.Join(dir, "logins")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LANCTL_FIXTURE_LOGINS", count)
	t.Setenv("LANCTL_FIXTURE_MODE", mode)
	t.Setenv("LANCONTROL_CONFIG", "")
	t.Setenv("LANCONTROL_INVENTORY", "")
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("LANCONTROL_USERNAME", "")
	const fixture = `#!/bin/sh
if [ "$LANCTL_FIXTURE_MODE" = protectedconfig ]; then
  for remote; do :; done
  case " $* " in
    *' -T '*)
      case "$remote" in
        'test "$(cat /proc/sys/kernel/random/boot_id)" = '*"$LANCTL_FIXTURE_BOOT_ID"*' || exit 1'*) :;;
        *) exit 1;;
      esac
      script=${remote#*
}
      case "$script" in 'ucode -e '*) :;; *) exit 1;; esac
      printf 'private\n' >> "$LANCTL_FIXTURE_LOGINS"
      payload=${script#ucode }
      wire=$(eval 'ucode -L "$LANCTL_FIXTURE_UCODE_DIR" '"$payload") || exit 1
      case "$wire" in
        *unrelated-canary*|*Other\ WiFi*) printf 'scope escaped\n' >> "$LANCTL_FIXTURE_LOGINS"; exit 1;;
      esac
      printf '%s\n' "$wire"
      exit 0;;
  esac
fi
printf 'login\n' >> "$LANCTL_FIXTURE_LOGINS"
[ "$LANCTL_FIXTURE_MODE" != authfail ] || exit 255
printf 'root@fixture:~# '
while IFS= read -r input; do
  if [ -z "$input" ]; then printf '\nroot@fixture:~# '; continue; fi
  while [ "${input#*lanctl-end:}" = "$input" ]; do
    IFS= read -r more || exit 1
    input="$input $more"
  done
  status=0
  case "$input" in
    *'ubus call system board'*)
      model='Test OpenWrt'; board='test,board'; endpoints='192.0.2.1 50000 192.0.2.2 22'
      version='25.12.6'; revision='r33311-981c978eff'
      if [ "$LANCTL_FIXTURE_MODE" = mixedconfig ] || [ "$LANCTL_FIXTURE_MODE" = protectedconfig ]; then
        model='GL.iNet GL-MT6000'; board='glinet,gl-mt6000'; endpoints='2001:db8::1 50000 2001:db8::2 22'
      fi
      if [ "$LANCTL_FIXTURE_MODE" = protectedconfig ]; then
        version='25.12.7'; revision='r33553-be3d18fc70'
      fi
      data=$(printf '{"hostname":"fixture","model":"%s","board_name":"%s","release":{"distribution":"OpenWrt","version":"%s","revision":"%s"}}' "$model" "$board" "$version" "$revision")
      case "$input" in *SSH_CONNECTION*) data="$endpoints
$data";; esac;;
    *'ubus call system info'*) data='fixture
02:00:00:00:00:02
{"uptime":100,"memory":{"total":1024,"free":512}}';;
    *'uci -q get luci.sauth.sessiontime'*) data=900;;
    *'show /etc/config/system'*) data='f4232d62-4a75-45fe-8000-023f5a787390
clean
system.core=system';;
    *'function credential_policy'*)
      data='{"radio0":{"pending":false,"up":true,"config":{"band":"2g","channel":"1","htmode":"HE20"},"interfaces":[{"section":"fixture_wifi","config":{"mode":"ap","ssid":"Fixture WiFi","encryption":"none"}},{"section":"other_wifi","config":{"mode":"ap","ssid":"Other WiFi","encryption":"none"}}]}}';;
    *'cat /proc/sys/kernel/random/boot_id'*) data=$LANCTL_FIXTURE_BOOT_ID;;
    *'vlan_filtering'*)
      case "$LANCTL_FIXTURE_MODE" in
        wireless|none) data=;;
        topologyfail) data=; status=1;;
        *) data='lan1 br-lan 0 - -';;
      esac;;
    *'uci -q -X show network'*)
      data="network.lab=bridge-vlan
network.lab.device='br-lan'
network.lab.vlan='42'
network.lab.ports='lan1:u*'";;
    *'RTM_GETLINK'*) data='[["br-lan",[[42,0,null]]],["lan1",[[42,6,null]]]]';;
    *'ubus list'*)
      case "$LANCTL_FIXTURE_MODE" in
        wired|none) data=absent;;
        *) data=present;;
      esac;;
    *'function credential_summary'*)
      case "$LANCTL_FIXTURE_MODE" in
        wirelessfail) data=; status=1;;
        wirelessdrop) exit 1;;
        emptywireless) data='{"config":{},"status":{}}';;
        *) data='{"config":{"radio0":{"type":"wifi-device","band":"2g","channel":"1","htmode":"HE20"}},"status":{"radio0":{"up":true,"interfaces":[]}}}';;
      esac;;
    *'LC_ALL=C iw dev'*) data=;;
    *) data=; status=1;;
  esac
  tag=${input##*lanctl-end:}
  tag=${tag%%\%s*}
  printf '\nlanctl-begin%s\n%s\nlanctl-end:%s%s\nroot@fixture:~# ' "${tag%:}" "$data" "$tag" "$status"
done`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(fixture+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return count
}
