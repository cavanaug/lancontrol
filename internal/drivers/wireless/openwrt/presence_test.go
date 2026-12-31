//go:build !windows

package openwrt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWirelessPresenceReportsOnlyConfirmedAbsence(t *testing.T) {
	for _, tc := range []struct {
		name, objects, status, want string
		config, ubusFail, wantError bool
	}{
		{name: "has UCI configuration", config: true, want: "present\n"},
		{name: "no config or object", objects: "network\nnetwork.wireless_extra\n", want: "absent\n"},
		{name: "empty netifd object", objects: "network\nnetwork.wireless\n", status: "{\n}\n", want: "absent\n"},
		{name: "cannot read object listing", ubusFail: true, wantError: true},
		{name: "cannot read runtime status", objects: "network.wireless\n", wantError: true},
		{name: "runtime state without UCI", objects: "network.wireless\n", status: `{"radio0":{"key":"private-canary"}}`, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := filepath.Join(t.TempDir(), "wireless")
			if tc.config {
				if err := os.WriteFile(config, []byte("private-canary"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("WIRELESS_CONFIG", config)
			t.Setenv("WIRELESS_OBJECTS", tc.objects)
			t.Setenv("WIRELESS_STATUS", tc.status)
			if tc.ubusFail {
				t.Setenv("WIRELESS_UBUS_FAIL", "1")
			} else {
				t.Setenv("WIRELESS_UBUS_FAIL", "")
			}
			const ubus = `ubus() {
  case "$*" in
    list) [ -z "$WIRELESS_UBUS_FAIL" ] && printf '%s' "$WIRELESS_OBJECTS";;
    'call network.wireless status') [ -n "$WIRELESS_STATUS" ] && printf '%s' "$WIRELESS_STATUS";;
    *) return 1;;
  esac
}
`
			command := ubus + strings.Replace(wirelessPresenceCommand, "/etc/config/wireless", `"$WIRELESS_CONFIG"`, 1)
			got, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", command).CombinedOutput()
			if (err != nil) != tc.wantError || string(got) != tc.want {
				t.Fatalf("wireless capability probe output %q, error %v; want %q, error=%v", got, err, tc.want, tc.wantError)
			}
		})
	}
}
