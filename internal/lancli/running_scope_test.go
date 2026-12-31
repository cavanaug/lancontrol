//go:build !windows

package lancli

import (
	"bytes"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProtectedWLANHandoffOneShot(t *testing.T) {
	if _, err := exec.LookPath("ucode"); err != nil {
		t.Skip("ucode is not installed for native projection execution")
	}
	count := useOpenWrtSSHFixture(t, "protectedconfig")
	dir := t.TempDir()
	client := filepath.Join(dir, "client.yaml")
	if err := os.WriteFile(client, []byte("secrets:\n  migration:\n    env: LANCTL_SCOPED_TEST_KEY\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const ubus = `export function connect() {
  return {call: function(object, method) {
    if (object != "network.wireless" || method != "status") exit(9);
    return json(getenv("LANCTL_NATIVE_WIRELESS_FIXTURE"));
  }};
};`
	if err := os.WriteFile(filepath.Join(dir, "ubus.uc"), []byte(ubus), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LANCONTROL_CONFIG", client)
	t.Setenv("LANCTL_FIXTURE_UCODE_DIR", dir)
	t.Setenv("LANCTL_FIXTURE_BOOT_ID", "f4232d62-4a75-45fe-8000-023f5a787390")
	t.Setenv("LANCTL_SCOPED_TEST_KEY", base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{39}, 64)))
	t.Setenv("LANCTL_NATIVE_WIRELESS_FIXTURE", `{"radio1":{"pending":false,"up":true,"config":{"band":"5g","channel":"44","htmode":"HE80"},"interfaces":[
 {"section":"other_wifi","config":{"mode":"ap","ssid":"Other WiFi","encryption":"psk2","key":"unrelated-canary-sealed"},"stations":[],"vlans":[]},
 {"section":"fixture_wifi","config":{"mode":"ap","ssid":"Fixture WiFi","encryption":"psk2","dynamic_vlan":2},"stations":[
 {"section":"first","config":{"mac":["00:00:00:00:00:00"],"key":"target-canary-first","vid":40}},
 {"section":"second","config":{"mac":["00:00:00:00:00:00"],"key":"target-canary-second","vid":70}},
 {"section":"third","config":{"mac":["00:00:00:00:00:00"],"key":"target-canary-third","vid":1}},
 {"section":"fourth","config":{"mac":["00:00:00:00:00:00"],"key":"target-canary-fourth","vid":50}}],"vlans":[
 {"section":"vlan_40","config":{"name":"v40","vid":40,"network":["guest"]}},
 {"section":"vlan_70","config":{"name":"v70","vid":70,"network":["admin"]}},
 {"section":"vlan_1","config":{"name":"v1","vid":1,"network":["lan"]}},
 {"section":"vlan_50","config":{"name":"v50","vid":50,"network":["iot"]}}]}
 ]}}`)
	var out, stderr bytes.Buffer
	run := func(opts []string, selector ...string) int {
		out.Reset()
		stderr.Reset()
		args := append([]string{"command", "--host", "ssh://root@[2001:db8::2]/br-lan"}, opts...)
		args = append(args, "show", "running-config", "wlan")
		args = append(args, selector...)
		// Optionally exercise the built CLI against this same protocol fixture.
		if binary := os.Getenv("LANCTL_SCOPED_TEST_BINARY"); binary != "" {
			cmd := exec.CommandContext(t.Context(), binary, args...)
			cmd.Stdout, cmd.Stderr = &out, &stderr
			if err := cmd.Run(); err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					return exit.ExitCode()
				}
				t.Fatal(err)
			}
			return 0
		}
		return Run(t.Context(), args, nil, &out, &stderr, "fixture-version")
	}
	if rc := run(nil, "Fixture WiFi", "--key-profile", "migration"); rc != 0 {
		t.Fatalf("protected one-shot exit %d: %s", rc, &stderr)
	}
	body := out.String()
	if strings.Count(body, "\nwlan ") != 1 || !strings.Contains(body, `wlan "Fixture WiFi" `) ||
		strings.Count(body, "ascii 7 siv-v1:") != 4 || strings.Contains(body, "ascii 0") ||
		strings.Contains(body, "\nradio ") || strings.Contains(body, "canary") || strings.Contains(body, "Other WiFi") || strings.Contains(stderr.String(), "canary") {
		t.Fatal("one-shot output did not protect just the selected WLAN's PPSK VLAN mappings")
	}
	for _, row := range []string{"key 1 vlan 40", "key 2 vlan 70", "key 3 vlan 1", "key 4 vlan 50"} {
		if !strings.Contains(body, row+" set-key ascii 7 siv-v1:") {
			t.Fatal("one-shot output lost a credential VLAN or changed its native order")
		}
	}
	if rc := run(nil, "fixture wifi", "--key-profile", "migration"); rc == 0 || out.Len() != 0 || !strings.Contains(stderr.String(), "no running WLAN matches") {
		t.Fatal("case-mismatched unambiguous selector did not reject without output")
	}
	for _, tc := range []struct{ opts, selector []string }{
		{nil, []string{"Fixture WiFi", "plaintext"}},
		{nil, []string{"Fixture WiFi", "--key-profile", "missing"}},
		{[]string{"--verified-only"}, []string{"Fixture WiFi", "--key-profile", "migration"}},
	} {
		if rc := run(tc.opts, tc.selector...); rc == 0 || out.Len() != 0 || strings.Contains(stderr.String(), "canary") {
			t.Fatal("unprotected or unsupported one-shot produced output")
		}
	}
	if body, err := os.ReadFile(count); err != nil || bytes.Count(body, []byte("private\n")) != 2 || bytes.Contains(body, []byte("scope escaped")) {
		t.Fatal("the SSH fixture did not see exactly two natively scoped credential requests")
	}
}
