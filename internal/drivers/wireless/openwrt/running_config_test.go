package openwrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// These are SSH replies after projecting the native network.wireless status
// schema on the AP. The saved UCI and iw fixtures deliberately disagree.
const loadedWirelessBefore = `{
  "radio1":{"up":true,"pending":false,"config":{"band":"5g","channel":"auto","htmode":"HE80","txpower":"0","country":"US"},"interfaces":[
    {"section":"guest5","ifname":"ap-b","config":{"mode":"ap","ssid":"Guest","encryption":"psk2","network":["guest"]}},
    {"section":"split","ifname":"ap-split","config":{"mode":"ap","ssid":"Split","encryption":"psk2","network":["guest"],"dynamic_vlan":"2"}},
    {"section":"uplink","ifname":"sta-b","config":{"mode":"sta","ssid":"Uplink","encryption":"psk2"}}]},
  "radio0":{"up":false,"pending":false,"disabled":true,"config":{"band":"2g","channel":"6","country":"00"},"interfaces":[]}
}`

const loadedWirelessAfter = `{
  "radio1":{"up":true,"pending":false,"config":{"band":"5g","channel":"44","htmode":"HE40","txpower":"13","country":"CA"},"interfaces":[
    {"section":"guest5","ifname":"ap-b","config":{"mode":"ap","ssid":"Guest East","encryption":"sae","network":["visitor"]}},
    {"section":"split","ifname":"ap-split","config":{"mode":"ap","ssid":"Split","encryption":"psk2","network":["guest"],"dynamic_vlan":"2"}},
    {"section":"uplink","ifname":"sta-b","config":{"mode":"sta","ssid":"Uplink","encryption":"psk2"}}]},
  "radio0":{"up":false,"pending":false,"disabled":true,"config":{"band":"2g","channel":"6","country":"00"},"interfaces":[]}
}`

// Use the real driver and human command against an exact, offline AP profile.
// No qualification, readback, or renderer code is replaced by the fixture.
func TestRunningConfigFollowsNativeChanges(t *testing.T) {
	f := newReadFixture(t)
	f.outputs[vlanObservationCommand] = "lan.50 | 50 | lan\nlan.90 | 90 | lan" + vlanObservationSeparator +
		`{"interface":[{"interface":"guest","up":true,"device":"lan.50"},{"interface":"visitor","up":true,"device":"lan.90"}]}`
	for _, tc := range []struct {
		name, loaded string
		want         []string
	}{
		{"before", loadedWirelessBefore, []string{"channel auto", "phy-mode he", "channel width 80", "tx-power 0", "country US", `wlan "Guest"`, "security wpa akm psk", `network "guest"`, "vlan 50"}},
		{"after", loadedWirelessAfter, []string{"channel 44", "phy-mode he", "channel width 40", "tx-power 13", "country CA", `wlan "Guest East"`, "security wpa akm sae", "no security wpa wpa2", `network "visitor"`, "vlan 90"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := wificli.CLI{Connect: func(ctx context.Context, _ wificli.Target) (wireless.Backend, error) {
				d, err := qualify(ctx, &runningConfigFixture{wirelessFixtureRunner: f, loaded: tc.loaded}, false)
				if err != nil {
					return nil, err
				}
				return d, nil
			}}
			var out, stderr bytes.Buffer
			status := cli.Run(t.Context(), []string{"command", "--host", "fixture", "show", "running-config", "sanitized"}, strings.NewReader(""), &out, &stderr)
			if status != 0 || stderr.Len() != 0 {
				t.Fatalf("exit=%d stdout=%q stderr=%q", status, &out, &stderr)
			}
			config := out.String()
			for _, line := range append(tc.want, `radio 24ghz`, "shutdown", "country 00", "radio policy dot11 5ghz", `wlan "Split"`) {
				if !strings.Contains(config, "\n   "+line+"\n") && !strings.Contains(config, "\n"+line+"\n") {
					t.Errorf("missing %q in:\n%s", line, config)
				}
			}
			for _, absent := range []string{"Synthetic", "channel 36", "BSSID", "uplink", "tx-power 20", "ap-b", "passphrase", "radio0", "radio1", "guest5"} {
				if strings.Contains(config, absent) {
					t.Errorf("unexpected %q in:\n%s", absent, config)
				}
			}
			_, split, ok := strings.Cut(config, "\nwlan \"Split\"\n")
			if !ok || strings.Contains(split, "\n   vlan ") {
				t.Errorf("split VLAN must not render as a static VLAN:\n%s", config)
			}
			t.Logf("%s", config)
		})
	}
}

type runningConfigFixture struct {
	*wirelessFixtureRunner
	loaded string
}

func (f *runningConfigFixture) Command(ctx context.Context, label, command string) (string, error) {
	if label == "Read running WLAN config" {
		f.commands = append(f.commands, command)
		return f.loaded, nil
	}
	return f.wirelessFixtureRunner.Command(ctx, label, command)
}

func TestRunningConfigRejectsReconfiguringOrIncompleteNetifd(t *testing.T) {
	for _, loaded := range []string{
		strings.Replace(loadedWirelessBefore, `"pending":false`, `"pending":true`, 1),
		`{"radio1":{"config":{"band":"5g"},"interfaces":null}}`,
		`{"radio1":{"pending":false,"config":{"band":"5g"},"interfaces":[{"section":"guest5","config":null}]}}`,
		`{"radio1":{"pending":false,"config":{"band":"5g"},"interfaces":[{"section":"guest5","config":{"mode":"ap","ssid":"A"}},{"section":"guest5","config":{"mode":"ap","ssid":"B"}}]}}`,
	} {
		f := &runningConfigFixture{wirelessFixtureRunner: newReadFixture(t), loaded: loaded}
		d, err := qualify(t.Context(), f, false)
		if err != nil {
			t.Fatal(err)
		}
		reader, ok := any(d).(wireless.RunningConfigReader)
		if !ok {
			t.Fatal("missing running-config reader")
		}
		config, err := reader.RunningConfig(t.Context())
		if err == nil || len(config.Radios) != 0 || len(config.WLANs) != 0 {
			t.Fatalf("invalid running configuration accepted: %+v, %v", config, err)
		}
	}
}

func TestRunningConfigDoesNotFlattenExtraTaggedMembership(t *testing.T) {
	f := newReadFixture(t)
	f.outputs[vlanObservationCommand] = "lan.50 | 50 | lan" + vlanObservationSeparator +
		`{"interface":[{"interface":"guest","up":true,"device":"lan.50"}]}`
	loaded := strings.Replace(loadedWirelessBefore, `"encryption":"psk2","network":["guest"]`,
		`"encryption":"psk2","network":["guest"],"network_vlan":["guest:90"]`, 1)
	d, err := qualify(t.Context(), &runningConfigFixture{wirelessFixtureRunner: f, loaded: loaded}, false)
	if err != nil {
		t.Fatal(err)
	}
	config, err := d.RunningConfig(t.Context())
	if err != nil || len(config.WLANs) != 2 {
		t.Fatalf("running config = %+v, %v", config, err)
	}
	for _, wlan := range config.WLANs {
		if wlan.VLAN != nil {
			t.Errorf("%s flattened a non-static binding to VLAN %d", wlan.ID, *wlan.VLAN)
		}
	}
}

func TestRunningConfigIsGatedByDriverProfile(t *testing.T) {
	for _, tc := range []struct {
		name, board  string
		verifiedOnly bool
	}{
		{"verified-only", boardFixture, true},
		{"unknown board", strings.Replace(boardFixture, qualifiedBoard, "fixture,other", 1), false},
		{"unknown build", strings.Replace(boardFixture, "25.12.6", "24.10.0", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReadFixture(t)
			f.outputs["ubus call system board"] = tc.board
			d, err := qualify(t.Context(), f, tc.verifiedOnly)
			if err != nil {
				t.Fatal(err)
			}
			if d.SupportsRunningConfig() {
				t.Fatal("unqualified profile advertised running configuration")
			}
			if _, err := d.RunningConfig(t.Context()); err == nil {
				t.Fatal("unqualified running configuration read succeeded")
			}
			private := &privateRunningFixture{wirelessFixtureRunner: f}
			d.session = private
			if _, err := d.RunningConfigWithSecrets(t.Context()); err == nil || private.transfers != 0 {
				t.Fatal("unqualified private running configuration read passed its gate")
			}
		})
	}
}

func TestRunningConfigProjectionKeepsSecretsOnDevice(t *testing.T) {
	for i, line := range strings.Split(runningConfigCommand, "\n") {
		if len(line) > 440 {
			t.Fatalf("BusyBox input line %d is too long: %d bytes", i+1, len(line))
		}
	}
	const native = `{"radio1":{"up":true,"pending":false,"disabled":false,
  "config":{"band":"5g","txpower":0,"channel":44,"country_code":"CA","key":"synthetic-canary-radio"},
  "interfaces":[{"section":"guest5","ifname":"ap-b","config":{"mode":"ap","ssid":"Guest",
  "encryption":"psk2","network":"guest","network_vlan":["guest:90"],"key":"synthetic-canary-wlan"},
  "stations":[{"config":{"key":"synthetic-canary-station"}}]}]}}`
	output := runNativeWirelessProjection(t, runningConfigCommand, native)
	if strings.Contains(output, "synthetic-canary") || strings.Contains(output, `"stations"`) {
		t.Fatal("ucode projection sent sensitive fields over SSH")
	}
	var result map[string]loadedRadioConfig
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatal(err)
	}
	radio := result["radio1"]
	if radio.Config == nil || radio.Config.TxPower != "0" || radio.Config.Channel != "44" || radio.Config.Country != "CA" ||
		len(radio.Interfaces) != 1 || radio.Interfaces[0].Config == nil {
		t.Fatalf("unexpected projection: %s", output)
	}
	wlan := radio.Interfaces[0].Config
	if len(wlan.Networks) != 1 || wlan.Networks[0] != "guest" || len(wlan.NetworkVLAN) != 1 || wlan.NetworkVLAN[0] != "guest:90" {
		t.Fatalf("lost network or extra VLAN attachment: %s", output)
	}
}

func runNativeWirelessProjection(t *testing.T, command, native string) string {
	t.Helper()
	return runNativeWirelessProjectionWithVLANs(t, command, native, "", "")
}

func runNativeWirelessProjectionWithVLANs(t *testing.T, command, native, saved, vlans string) string {
	t.Helper()
	ucode, err := exec.LookPath("ucode")
	if err != nil {
		t.Skip("ucode is not installed for native projection execution")
	}
	dir := t.TempDir()
	const ubus = `export function connect() {
  return {call: function(object, method) {
    if (object == "network.wireless" && method == "status") return json(getenv("NATIVE_WIRELESS_FIXTURE"));
    if (object == "network.interface" && method == "dump") return json(getenv("NATIVE_ATTACHMENT_FIXTURE"));
    exit(9);
  }};
};`
	if err := os.WriteFile(filepath.Join(dir, "ubus.uc"), []byte(ubus), 0600); err != nil {
		t.Fatal(err)
	}
	const uci = `export function cursor(conf, save, override) {
  if (conf != "/etc/config" || save != "/tmp/.uci" || override != "") exit(9);
  return {get_all: function(pkg) {
    if (pkg != "wireless") exit(9);
    return json(getenv("SAVED_WIRELESS_FIXTURE")).wireless;
  }};
};`
	if saved != "" {
		if err := os.WriteFile(filepath.Join(dir, "uci.uc"), []byte(uci), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Execute the shell command with the fixture module added to ucode's path.
	proc, attachment, found := strings.Cut(vlans, vlanObservationSeparator)
	if !found {
		attachment = `{"interface":[]}`
	}
	command = strings.ReplaceAll(command, `readfile("/proc/net/vlan/config")`, `getenv("NATIVE_VLAN_FIXTURE")`)
	script := strings.Replace(command, "ucode ", `"$1" -L "$2" -L "$(dirname "$1")" `, 1)
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script, "test-ucode", ucode, dir)
	cmd.Env = append(os.Environ(), "NATIVE_WIRELESS_FIXTURE="+native, "SAVED_WIRELESS_FIXTURE="+saved,
		"NATIVE_VLAN_FIXTURE="+proc, "NATIVE_ATTACHMENT_FIXTURE="+attachment)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ucode projection: %v\n%s", err, output)
	}
	return string(output)
}

const nativeRunningShared = `{"section":"shared_bss","ifname":"ap-b","config":{"mode":"ap","ssid":"Guest",
 "encryption":"psk2","network":["guest"],"key":"synthetic-canary-shared"},"stations":[],"vlans":[]}`

const nativeRunningPPSK = `{"section":"private_bss","ifname":"ap-second","config":{"mode":"ap","ssid":"Private",
 "encryption":"psk2","dynamic_vlan":2},"stations":[
 {"section":"worker","config":{"iface":["private_bss"],"mac":["00:00:00:00:00:00"],"key":"synthetic-canary-worker","vid":"90"}},
 {"section":"admin","config":{"iface":["private_bss"],"mac":["00:00:00:00:00:00"],"key":"synthetic-canary-admin","vid":"50"}}],"vlans":[
 {"section":"guest_vlan","config":{"name":"v90","vid":"90","network":["visitor"]}},
 {"section":"admin_vlan","config":{"name":"v50","vid":"50","network":["guest"]}}]}`

const nativeRunningStation = `{"section":"uplink","ifname":"sta-b","config":{"mode":"sta","ssid":"Uplink",
 "encryption":"sae","key":"synthetic-canary-uplink"},"stations":[],"vlans":[]}`

func nativeRunningFixture(bsses ...string) string {
	return `{"radio1":{"up":true,"pending":false,"disabled":false,"retry_setup_failed":false,
 "config":{"band":"5g","channel":"auto","country":"US","key":"synthetic-canary-radio"},"interfaces":[` +
		strings.Join(bsses, ",") + `]}}`
}

func TestRunningConfigCredentialMetadata(t *testing.T) {
	native := nativeRunningFixture(nativeRunningShared, nativeRunningPPSK, nativeRunningStation)
	output := runNativeWirelessProjection(t, runningConfigCommand, native)
	if strings.Contains(output, "synthetic-canary") || strings.Contains(output, `"worker"`) || strings.Contains(output, `"admin"`) {
		t.Fatal("sanitized native projection sent private credential content")
	}
	f := &runningConfigFixture{wirelessFixtureRunner: newReadFixture(t), loaded: output}
	d, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	config, err := d.RunningConfig(t.Context())
	if err != nil || len(config.WLANs) != 2 {
		t.Fatalf("sanitized running read failed: %v", err)
	}
	shared, private := config.WLANs[0], config.WLANs[1]
	if !shared.CredentialPolicyKnown || shared.PPSK || shared.CredentialCount == nil || *shared.CredentialCount != 1 || len(shared.Credentials) != 0 {
		t.Fatal("missing known shared-key metadata")
	}
	if !private.CredentialPolicyKnown || !private.PPSK || private.CredentialCount == nil || *private.CredentialCount != 2 ||
		!slices.Equal(private.CredentialVLANs, []int{50, 90}) || len(private.Credentials) != 0 || private.VLAN != nil {
		t.Fatal("missing known PPSK count or actual credential VLANs")
	}
}

type privateRunningFixture struct {
	*wirelessFixtureRunner
	native      string
	reply       string
	transferErr error
	transfers   int
	sentKeys    bool
}

func (f *privateRunningFixture) Transfer(_ context.Context, label, boot, script string, input io.Reader, output io.Writer) error {
	f.transfers++
	if label != "Read running WLAN keys" || boot != mutationBootID || input != nil || output == nil {
		f.t.Fatal("unexpected private running read target or framing")
	}
	if strings.Contains(script, "uci") || strings.Contains(script, "synthetic-canary") {
		f.t.Fatal("private script should not contain saved reads or key values")
	}
	reply := f.reply
	if f.native != "" {
		reply = runNativeWirelessProjection(f.t, script, f.native)
		f.sentKeys = strings.Contains(reply, "synthetic-canary")
		if strings.Contains(reply, "synthetic-canary-uplink") || strings.Contains(reply, "synthetic-canary-radio") {
			f.t.Fatal("private projection sent unrelated keys")
		}
	}
	if _, err := io.WriteString(output, reply); err != nil {
		return err
	}
	return f.transferErr
}

func TestRunningConfigReadsLoadedKeysOnlyOverPrivateTransfer(t *testing.T) {
	f := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t),
		native: nativeRunningFixture(nativeRunningShared, nativeRunningPPSK, nativeRunningStation)}
	f.outputs[clientBootCommand] = mutationBootID
	d, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	f.commands = nil
	reader, ok := any(d).(wireless.RunningConfigSecretsReader)
	if !ok {
		t.Fatal("missing private running-config reader")
	}
	config, err := reader.RunningConfigWithSecrets(t.Context())
	if err != nil || len(config.WLANs) != 2 || f.transfers != 1 {
		t.Fatalf("private running read: %v; transfers: %d", err, f.transfers)
	}
	for _, command := range f.commands {
		if command != clientBootCommand && command != vlanObservationCommand {
			t.Fatal("sensitive configuration was requested over the interactive channel")
		}
	}
	shared, private := config.WLANs[0].Credentials, config.WLANs[1].Credentials
	if len(shared) != 1 || shared[0].ID != "shared" || shared[0].VLAN != nil || shared[0].Passphrase != "synthetic-canary-shared" {
		t.Fatal("private read did not return the loaded shared key")
	}
	if len(private) != 2 || private[0].ID != "worker" || private[0].VLAN == nil || *private[0].VLAN != 90 ||
		private[0].Passphrase != "synthetic-canary-worker" || private[1].ID != "admin" || private[1].VLAN == nil ||
		*private[1].VLAN != 50 || private[1].Passphrase != "synthetic-canary-admin" {
		t.Fatal("private read did not preserve the native station order and key-to-VLAN mappings")
	}
	encoded, err := json.Marshal(config)
	if err != nil || bytes.Contains(encoded, []byte("synthetic-canary")) {
		t.Fatal("running credentials were serializable")
	}
}

func TestRunningConfigPrivateTransferDoesNotExposeErrorsOrPartialOutput(t *testing.T) {
	const secret = "synthetic-canary-transport"
	for _, transferErr := range []error{errors.New(secret), nil} {
		f := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), reply: secret, transferErr: transferErr}
		f.outputs[clientBootCommand] = mutationBootID
		d, err := qualify(t.Context(), f, false)
		if err != nil {
			t.Fatal(err)
		}
		if reader, ok := any(d).(wireless.RunningConfigSecretsReader); ok {
			config, err := reader.RunningConfigWithSecrets(t.Context())
			if err == nil || strings.Contains(err.Error(), secret) || len(config.WLANs) != 0 || len(config.Radios) != 0 || f.transfers != 1 {
				t.Fatal("private read leaked native transfer details or partial configuration")
			}
		} else {
			t.Fatal("missing private running-config reader")
		}
	}
}

func TestRunningConfigNamesBlockedWLANAndReasonWithoutKeys(t *testing.T) {
	for _, tc := range []struct{ name, bss, reason string }{
		{"missing key", strings.Replace(nativeRunningShared, `,"key":"synthetic-canary-shared"`, "", 1), "loaded passphrase is missing"},
		{"external key file", strings.Replace(nativeRunningShared, `"key":`, `"wpa_psk_file":"/tmp/private-canary.psk","key":`, 1), "uses wpa_psk_file"},
		{"shared fallback", strings.Replace(nativeRunningPPSK, `"dynamic_vlan":2`, `"dynamic_vlan":2,"key":"synthetic-canary-fallback"`, 1), "mixes a shared key with station keys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bss := strings.Replace(tc.bss, `"section":"shared_bss"`, `"section":"blocked_bss"`, 1)
			bss = strings.Replace(bss, `"section":"private_bss"`, `"section":"blocked_bss"`, 1)
			f := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), native: nativeRunningFixture(nativeRunningShared, bss)}
			f.outputs[clientBootCommand] = mutationBootID
			d, err := qualify(t.Context(), f, false)
			if err != nil {
				t.Fatal(err)
			}
			config, err := d.RunningConfigWithSecrets(t.Context())
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != "unsupported" ||
				!strings.Contains(err.Error(), "blocked_bss") || !strings.Contains(err.Error(), tc.reason) ||
				!strings.Contains(err.Error(), "show running-config sanitized") {
				t.Fatalf("expected a safe and actionable policy error, got %v", err)
			}
			if len(config.WLANs) != 0 || f.sentKeys || strings.Contains(err.Error(), "canary") {
				t.Fatal("unsupported configuration exposed private content")
			}
		})
	}
}

func TestRunningConfigWithholdsKeysForUnsupportedCredentialPolicy(t *testing.T) {
	for _, tc := range []struct{ name, bss string }{
		{"missing loaded stations", strings.Replace(nativeRunningShared, `,"stations":[]`, "", 1)},
		{"single station", strings.Replace(strings.Replace(nativeRunningShared, `,"key":"synthetic-canary-shared"`, "", 1),
			`"stations":[]`, `"stations":[{"section":"single","config":{"mac":["00:00:00:00:00:00"],"key":"synthetic-canary-shared"}}]`, 1)},
		{"missing loaded key", strings.Replace(nativeRunningShared, `,"key":"synthetic-canary-shared"`, "", 1)},
		{"mixed shared and station keys", strings.Replace(nativeRunningPPSK, `"dynamic_vlan":2`, `"dynamic_vlan":2,"key":"synthetic-canary-shared"`, 1)},
		{"PSK file", strings.Replace(nativeRunningShared, `"key":`, `"wpa_psk_file":"/tmp/custom.psk","key":`, 1)},
		{"SAE file", strings.Replace(nativeRunningShared, `"key":`, `"sae_password_file":"/tmp/custom.sae","key":`, 1)},
		{"enterprise accounts", strings.Replace(nativeRunningShared, `"psk2"`, `"wpa2"`, 1)},
		{"RADIUS PPSK", strings.Replace(nativeRunningShared, `"key":`, `"ppsk":true,"key":`, 1)},
		{"raw hostapd options", strings.Replace(nativeRunningShared, `"key":`, `"hostapd_bss_options":["wpa_psk_radius=2"],"key":`, 1)},
		{"dynamic VLAN", strings.Replace(nativeRunningShared, `"key":`, `"dynamic_vlan":2,"key":`, 1)},
		{"dynamic VLAN with fallback", strings.Replace(nativeRunningPPSK, `"dynamic_vlan":2`, `"dynamic_vlan":1,"network":["guest"]`, 1)},
		{"missing VLAN attachment", strings.Replace(nativeRunningPPSK, `"name":"v90"`, `"name":""`, 1)},
		{"duplicate VLAN attachment", strings.Replace(nativeRunningPPSK, `"name":"v90","vid":"90"`, `"name":"v90","vid":"50"`, 1)},
		{"station VLAN missing", strings.Replace(nativeRunningPPSK, `,"vid":"50"`, "", 1)},
		{"MAC-bound account", strings.Replace(nativeRunningPPSK, `00:00:00:00:00:00`, `02:00:00:00:00:01`, 1)},
		{"duplicate section", strings.Replace(nativeRunningPPSK, `"section":"admin"`, `"section":"worker"`, 1)},
		{"duplicate secret", strings.Replace(nativeRunningPPSK, `synthetic-canary-admin`, `synthetic-canary-worker`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native := nativeRunningFixture(tc.bss)
			projected := runNativeWirelessProjection(t, runningConfigCommand, native)
			if strings.Contains(projected, "synthetic-canary") {
				t.Fatal("sanitized projection sent keys from an unsupported policy")
			}
			f := &runningConfigFixture{wirelessFixtureRunner: newReadFixture(t), loaded: projected}
			d, err := qualify(t.Context(), f, false)
			if err != nil {
				t.Fatal(err)
			}
			config, err := d.RunningConfig(t.Context())
			if err != nil || len(config.WLANs) != 1 || config.WLANs[0].CredentialPolicyKnown || config.WLANs[0].CredentialCount != nil {
				t.Fatal("sanitized projection presented an unsupported credential policy as known")
			}
			// An unsupported BSS must also withhold keys for otherwise valid BSSes.
			other := strings.Replace(nativeRunningShared, "shared_bss", "other_bss", 1)
			f2 := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), native: nativeRunningFixture(other, tc.bss)}
			f2.outputs[clientBootCommand] = mutationBootID
			d.session = f2
			reader, ok := any(d).(wireless.RunningConfigSecretsReader)
			if !ok {
				t.Fatal("missing private running-config reader")
			}
			config, err = reader.RunningConfigWithSecrets(t.Context())
			if err == nil || len(config.WLANs) != 0 || len(config.Radios) != 0 || f2.transfers != 1 || f2.sentKeys {
				t.Fatal("private read must reject unsupported policy without sending any keys")
			}
		})
	}
}

func TestRunningConfigPrivateTransferRequiresBootIdentity(t *testing.T) {
	for _, boot := range []string{"", strings.ToUpper(mutationBootID), mutationBootID + "\nother"} {
		f := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t)}
		f.outputs[clientBootCommand] = boot
		d, err := qualify(t.Context(), f, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = d.RunningConfigWithSecrets(t.Context()); err == nil || f.transfers != 0 {
			t.Fatal("private running configuration was transferred with a missing or malformed boot ID")
		}
	}
}

func TestRunningConfigPrivateProjectionWithholdsKeysDuringReload(t *testing.T) {
	f := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), native: strings.Replace(
		nativeRunningFixture(nativeRunningShared), `"pending":false`, `"pending":true`, 1)}
	f.outputs[clientBootCommand] = mutationBootID
	d, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	config, err := d.RunningConfigWithSecrets(t.Context())
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "conflict" || failure.ConflictReason != "wireless_reconfiguring" || f.transfers != 1 || f.sentKeys || len(config.WLANs) != 0 {
		t.Fatal("private projection did not withhold all keys while netifd was reconfiguring")
	}
}

func TestRunningConfigPrivatePPskInheritsWLANVLAN(t *testing.T) {
	const bss = `{"section":"private_bss","ifname":"ap-b","config":{"mode":"ap","ssid":"Private",
 "encryption":"psk2","network":["guest"]},"stations":[
 {"section":"worker","config":{"mac":["00:00:00:00:00:00"],"key":"synthetic-canary-worker"}},
 {"section":"admin","config":{"mac":["00:00:00:00:00:00"],"key":"synthetic-canary-admin"}}],"vlans":[]}`
	f := &privateRunningFixture{wirelessFixtureRunner: newReadFixture(t), native: nativeRunningFixture(bss)}
	f.outputs[clientBootCommand] = mutationBootID
	f.outputs[vlanObservationCommand] = "lan.50 | 50 | lan" + vlanObservationSeparator +
		`{"interface":[{"interface":"guest","up":true,"device":"lan.50"}]}`
	d, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	config, err := d.RunningConfigWithSecrets(t.Context())
	if err != nil || len(config.WLANs) != 1 {
		t.Fatalf("private read failed: %v", err)
	}
	wlan := config.WLANs[0]
	if !wlan.PPSK || wlan.VLAN == nil || *wlan.VLAN != 50 || len(wlan.CredentialVLANs) != 0 ||
		len(wlan.Credentials) != 2 || wlan.Credentials[0].VLAN != nil || wlan.Credentials[1].VLAN != nil {
		t.Fatal("PPSK credentials without native VLAN IDs did not preserve the inherited WLAN VLAN")
	}
}
