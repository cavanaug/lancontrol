package switchcli

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/drivers/switching"
	"github.com/cavanaug/lancontrol/internal/drivers/switching/trendnetrpc"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func callAPI(t *testing.T, method, path, input string, flags ...string) (map[string]any, string, error) {
	t.Helper()
	stdin, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if _, err := io.WriteString(stdin, input); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	err = run(t.Context(), append([]string{"api", method, path}, flags...), stdin, &out, &stderr)
	var envelope map[string]any
	if parseErr := json.Unmarshal(out.Bytes(), &envelope); parseErr != nil {
		t.Fatalf("expected one JSON envelope, got stdout %q and stderr %q: %v", out.String(), stderr.String(), err)
	}
	_, hasData := envelope["data"]
	_, hasError := envelope["error"]
	_, hasWarnings := envelope["warnings"]
	if envelope["api_version"] != float64(1) || hasData == hasError ||
		len(envelope) != 2 && !(len(envelope) == 3 && hasWarnings) {
		t.Fatalf("invalid envelope: %v", envelope)
	}
	return envelope, out.String() + stderr.String() + fmt.Sprint(err), err
}

func TestAPILivePortWarningAllowsPreviewAndApply(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	host := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	const input = `{"vlan_id":42,"name":"Guest","tagged_ports":["1/0/2","1/0/5"]}`
	for _, flag := range []string{"--dry-run", "--apply"} {
		t.Run(flag, func(t *testing.T) {
			envelope, _, err := callAPI(t, "post", "/vlans", input, "--host", host, "--data-file", "-", flag)
			if err != nil {
				t.Fatalf("%s failed: %v, %v", flag, envelope, err)
			}
			expectAPIWrite(t, envelope, flag == "--dry-run", true)
			warnings, ok := envelope["warnings"].([]any)
			if !ok || len(warnings) != 1 {
				t.Fatalf("expected one live-port warning: %v", envelope)
			}
			warning := warnings[0].(map[string]any)
			if warning["code"] != "live_port_change" || !reflect.DeepEqual(warning["ports"], []any{"1/0/2"}) {
				t.Fatalf("warning = %v", warning)
			}
		})
	}
}

func TestAPIDescriptionPreviewAndForceValidation(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	host := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	flags := []string{"--host", host, "--dry-run"}
	envelope, _, err := callAPI(t, "patch", "/interfaces/1%2F0%2F2", "", append(flags, "-d", `{"description":"Core"}`)...)
	if err != nil || envelope["data"] == nil || envelope["warnings"] != nil {
		t.Fatalf("live description edit should have no traffic warning: %v / %v", envelope, err)
	}
	expectAPIWrite(t, envelope, true, true)
	envelope, _, err = callAPI(t, "patch", "/interfaces/1%2F0%2F2", "", append(flags, "-d", `{"description":"Core","force":true}`)...)
	expectAPIError(t, "unsupported", envelope, err)
	envelope, _, err = callAPI(t, "patch", "/interfaces/1%2F0%2F2", "", append(flags, "-d", `{"description":"Core","force":true,"enabled":false}`)...)
	expectAPIError(t, "invalid_request", envelope, err)
}

func expectAPIError(t *testing.T, want string, envelope map[string]any, err error) {
	t.Helper()
	detail, ok := envelope["error"].(map[string]any)
	message, hasMessage := detail["message"].(string)
	if err == nil || !ok || detail["code"] != want || !hasMessage || message == "" {
		t.Fatalf("expected %s with nonzero status, got %v / %v", want, envelope, err)
	}
	if want == "apply_uncertain" && detail["outcome"] != "unknown" {
		t.Fatalf("expected unknown apply outcome, got %v", envelope)
	}
}

func expectAPIWrite(t *testing.T, envelope map[string]any, dryRun, wouldChange bool) map[string]any {
	t.Helper()
	result, ok := envelope["data"].(map[string]any)
	prediction, hasPrediction := result["would_change"]
	_, hasBefore := result["before"]
	_, hasAfter := result["after"]
	if !ok || result["dry_run"] != dryRun || result["changed"] != (!dryRun && wouldChange) ||
		hasPrediction != dryRun || (dryRun && prediction != wouldChange) || !hasBefore || !hasAfter {
		t.Fatalf("expected write result with dry_run=%t and change=%t: %v", dryRun, wouldChange, envelope)
	}
	return result
}

func TestAPIReportsFirmwareUpgradeInUnsupportedEnvelope(t *testing.T) {
	id := switches.Identity{Brand: "TRENDnet", Model: "TEG-3102WS", Hardware: "v1.0R", Firmware: "v1.00.09"}
	var out bytes.Buffer
	err := writeAPIResponse(&out, nil, id.CheckFirmware())
	var envelope map[string]any
	if decodeErr := json.Unmarshal(out.Bytes(), &envelope); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	expectAPIError(t, "unsupported", envelope, err)
	message := envelope["error"].(map[string]any)["message"].(string)
	if envelope["data"] != nil || !strings.Contains(message, "v1.00.09") ||
		!strings.Contains(message, "upgrade to v1.00.16") {
		t.Fatalf("unexpected firmware failure: %v", envelope)
	}
}

func TestAPIJetStreamFixture(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "")
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	envelope, _, err := callAPI(t, "get", "/snapshot", "", "--host", target, "--verified-only")
	expectAPIError(t, "unsupported", envelope, err)

	envelope, _, err = callAPI(t, "get", "/snapshot", "", "--host", target)
	if err != nil {
		t.Fatalf("snapshot: %v / %v", envelope, err)
	}
	data := envelope["data"].(map[string]any)
	device := data["device"].(map[string]any)
	if device["draft"] != true || device["model"] != "SG2008" || data["capabilities"].(map[string]any)["interface_write"] != true {
		t.Fatalf("incorrect default fixture snapshot: %v", data)
	}

	const intent = `{"pvid":30}`
	const path = "/interfaces/1%2F0%2F7"
	envelope, _, err = callAPI(t, "patch", path, "", "--host", target, "--apply", "--data", intent, "--verified-only")
	expectAPIError(t, "unsupported", envelope, err)

	envelope, _, err = callAPI(t, "patch", path, "", "--host", target, "--apply", "--data", intent)
	if err != nil {
		t.Fatalf("apply: %v / %v", envelope, err)
	}
	result := expectAPIWrite(t, envelope, false, true)
	if result["before"].(map[string]any)["pvid"] != float64(20) ||
		result["after"].(map[string]any)["pvid"] != float64(30) {
		t.Fatalf("incorrect fixture apply result: %v", result)
	}
	envelope, _, err = callAPI(t, "patch", path, "", "--host", target, "--dry-run", "--data", intent)
	if err != nil {
		t.Fatalf("reopening did not restore the original state: %v / %v", envelope, err)
	}
	preview := expectAPIWrite(t, envelope, true, true)
	if !reflect.DeepEqual(preview["before"], result["before"]) || !reflect.DeepEqual(preview["after"], result["after"]) {
		t.Fatalf("reopening did not restore the original state: preview %v, apply %v", preview, result)
	}
}

func TestAPIRejectsNegativeRSTPInputBeforeConnect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid RSTP priority reached the device")
		http.NotFound(w, r)
	}))
	defer server.Close()
	envelope, _, err := callAPI(t, "patch", "/spanning-tree/rstp", "", "--host", server.URL, "--dry-run", "-d", `{"priority":-1}`)
	expectAPIError(t, "invalid_request", envelope, err)
}

func TestAPIOpenWrtSSHInventoryWithoutPassword(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LANCONTROL_PASSWORD", "")
	// Simulate the remote login shell at the local ssh process boundary.
	// A fixture is used so the test cannot reach a real host.
	const shell = `#!/bin/sh
strict=no
for arg; do
  case "$arg" in
    StrictHostKeyChecking=yes|-oStrictHostKeyChecking=yes) strict=yes;;
  esac
done
[ "$strict" = yes ] || exit 1
reads=0
bridge=br-test
printf 'root@fixture:~# '
while IFS= read -r input; do
  [ "${#input}" -le 511 ] || exit 1
  if [ -n "$input" ]; then
    while [ "${input#*lanctl-end:}" = "$input" ]; do
      IFS= read -r more || exit 1
      [ "${#more}" -le 511 ] || exit 1
      input="$input $more"
    done
  fi
  case "$input" in
    *'ubus call system board'*)
      data="192.0.2.50 58001 ${FIXTURE_SSH_ADDRESS:-192.0.2.10} 22
{\"model\":\"DSA fixture\",\"board_name\":\"fixture,dsa\",\"release\":{\"distribution\":\"OpenWrt\",\"version\":\"25.12.1\",\"revision\":\"fixture-build\"}}";;
    *'ubus call network.interface dump'*)
      data="{\"interface\":[
 {\"interface\":\"wan\",\"l3_device\":\"eth0\",\"up\":true,\"proto\":\"dhcp\",\"ipv4-address\":[{\"address\":\"198.51.100.10\",\"mask\":24}],\"dns-server\":[\"198.51.100.53\"]},
 {\"interface\":\"lab\",\"l3_device\":\"br-test.42\",\"up\":true,\"proto\":\"${FIXTURE_MANAGEMENT_PROTO:-dhcp}\",
  \"ipv4-address\":[{\"address\":\"192.0.2.20\",\"mask\":25},{\"address\":\"192.0.2.10\",\"mask\":24}],
  \"route\":[{\"target\":\"::\",\"mask\":0,\"nexthop\":\"2001:db8::1\"},
   {\"target\":\"0.0.0.0\",\"mask\":0,\"nexthop\":\"192.0.2.2\",\"source\":\"192.0.2.20/32\"},
   {\"target\":\"0.0.0.0\",\"mask\":0,\"nexthop\":\"192.0.2.3\",\"table\":100},
   {\"target\":\"0.0.0.0\",\"mask\":0,\"nexthop\":\"192.0.2.1\",\"source\":\"192.0.2.10/32\"}],
  \"dns-server\":[\"2001:db8::53\",\"192.0.2.53\"]}
]}";;
    *'tx_packets'*) data="port3 1 131 2 670 ${FIXTURE_RX_ERRORS:-4} 0 3";;
    *'root_path_cost'*) data="bridge ${FIXTURE_STP_MODE:-1} 32768 8000.020000000011 7000.020000000012 7 19
port port3 0x7 3 19 32";;
    *'vlan_filtering'*)
      reads=$((reads + 1))
      if [ "$FIXTURE_BRIDGE_DRIFT" = yes ] && [ "$reads" -gt 1 ]; then bridge=br-other; fi
      data="port3 $bridge 1 1000 full";;
    *'uci -q -X show network'*) data="network.lab=bridge-vlan
network.lab.device='$bridge'
network.lab.vlan='42'
network.lab.ports='port3:u*'";;
    *'RTM_GETNEIGH'*) data='[{"dev":"port3","master":"br-test","lladdr":"02:00:00:00:00:11","vlan":42,"state":2},
{"dev":"port3","master":"br-test","lladdr":"02:00:00:00:00:12","vlan":42,"state":128},
{"dev":"phy0-ap0","master":"br-test","lladdr":"02:00:00:00:00:13","vlan":42,"state":2},
{"dev":"port3","lladdr":"02:00:00:00:00:14","vlan":42,"state":2},
{"dev":"port3","master":"br-other","lladdr":"02:00:00:00:00:15","vlan":42,"state":2},
{"dev":"port3","master":"br-test","lladdr":"02:00:00:00:00:16","state":2}]';;
    *'ucode -e'*) data="[[\"$bridge\",[[42,0,null]]],[\"port3\",[[42,6,null]]]]";;
    '') printf '\nroot@fixture:~# '; continue;;
    *) exit 1;;
  esac
  tag=${input##*lanctl-end:}
  tag=${tag%%\%s*}
  printf '\nlanctl-begin\nunrelated terminal output\nlanctl-end:0\n'
  printf '\nlanctl-begin%s\n%s\nlanctl-end:%s0\nroot@fixture:~# ' "${tag%:}" "$data" "$tag"
done`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(shell+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	envelope, streams, err := callAPI(t, "get", "/snapshot", "", "--host", "ssh://root@192.0.2.10/br-test", "--verified-only")
	if err != nil {
		t.Fatalf("SSH inventory failed: %v", envelope)
	}
	if !strings.Contains(streams, "Warning: OpenWrt 25.12.1") || !strings.Contains(streams, "upgrade to OpenWrt 25.12.6") {
		t.Fatalf("missing OpenWrt upgrade warning: %q", streams)
	}
	data := envelope["data"].(map[string]any)
	capabilities := data["capabilities"].(map[string]any)
	if capabilities["vlans"] != true || capabilities["interfaces"] != true || capabilities["interface_status"] != true ||
		capabilities["vlan_write"] != false || capabilities["interface_write"] != false ||
		capabilities["management_ipv4"] != true || capabilities["management_ipv4_plan"] != false ||
		capabilities["management_ipv4_write"] != false {
		t.Fatalf("wrong OpenWrt capabilities: %v", capabilities)
	}
	want := []any{map[string]any{"port": "port3", "pvid": float64(42), "link_up": true}}
	if !reflect.DeepEqual(data["interfaces"], want) {
		t.Fatalf("interfaces = %v, want %v", data["interfaces"], want)
	}
	t.Run("direct Layer 2 reads preserve typed rows", func(t *testing.T) {
		for path, want := range map[string]map[string]any{
			"/interface-status": {
				"port": "port3", "link_up": true, "negotiated": "1000 Mbps full",
			},
			"/bridge/fdb": {
				"vlan_id": float64(42), "address": "02:00:00:00:00:11",
				"port": "port3", "type": "dynamic",
			},
			"/interface-counters": {
				"port": "port3", "link": "up", "tx_good": float64(131), "tx_bad": float64(2),
				"rx_good": float64(670), "rx_bad": float64(4),
				"traffic": map[string]any{
					"in":  map[string]any{"errors": float64(4), "discards": float64(0)},
					"out": map[string]any{"errors": float64(2), "discards": float64(3)},
				},
			},
		} {
			response, _, err := callAPI(t, "get", path, "", "--host", "ssh://root@192.0.2.10/br-test")
			if err != nil || !reflect.DeepEqual(response["data"], []any{want}) {
				t.Errorf("%s = %v, %v; want %v", path, response, err, want)
			}
		}
	})
	t.Run("kernel bridge spanning tree reports its physical root port", func(t *testing.T) {
		envelope, _, err := callAPI(t, "get", "/spanning-tree", "", "--host", "ssh://root@192.0.2.10/br-test")
		want := map[string]any{
			"enabled": true, "protocol": "stp", "priority": "32768",
			"bridge_id": "8000.020000000011", "root_bridge_id": "7000.020000000012",
			"root_port": "port3", "root_path_cost": float64(19),
			"ports": []any{map[string]any{"port": "port3", "state": "forwarding", "role": "root", "path_cost": "19", "priority": "32"}},
		}
		if err != nil || !reflect.DeepEqual(envelope["data"], want) {
			t.Fatalf("spanning tree = %v, %v; want %v", envelope, err, want)
		}
	})
	t.Run("userspace spanning tree does not infer protocol or root", func(t *testing.T) {
		t.Setenv("FIXTURE_STP_MODE", "2")
		envelope, _, err := callAPI(t, "get", "/spanning-tree", "", "--host", "ssh://root@192.0.2.10/br-test")
		want := map[string]any{
			"enabled": true, "priority": "32768", "bridge_id": "8000.020000000011",
			"ports": []any{map[string]any{"port": "port3", "state": "forwarding", "path_cost": "19", "priority": "32"}},
		}
		if err != nil || !reflect.DeepEqual(envelope["data"], want) {
			t.Fatalf("spanning tree = %v, %v; want %v", envelope, err, want)
		}
	})
	t.Run("bridge changes after login", func(t *testing.T) {
		t.Setenv("FIXTURE_BRIDGE_DRIFT", "yes")
		envelope, _, err := callAPI(t, "get", "/snapshot", "", "--host", "ssh://root@192.0.2.10")
		expectAPIError(t, "unsupported", envelope, err)
	})
	t.Run("read management IPv4 for the addressed interface", func(t *testing.T) {
		for _, mode := range []string{"dhcp", "static"} {
			t.Setenv("FIXTURE_MANAGEMENT_PROTO", mode)
			envelope, _, err := callAPI(t, "get", "/management/ipv4", "", "--host", "ssh://root@192.0.2.10")
			want := map[string]any{
				"interface": "br-test.42", "mode": mode, "dns_enabled": true,
				"effective":    map[string]any{"address": "192.0.2.10/24", "gateway": "192.0.2.1"},
				"name_servers": []any{"192.0.2.53"},
			}
			if err != nil || !reflect.DeepEqual(envelope["data"], want) {
				t.Fatalf("%s management IPv4: %v, %v", mode, envelope, err)
			}
		}
	})
	t.Run("management IPv4 does not guess the interface for an IPv6 session", func(t *testing.T) {
		t.Setenv("FIXTURE_SSH_ADDRESS", "2001:db8::10")
		const target = "ssh://root@[2001:db8::10]"
		snapshot, _, err := callAPI(t, "get", "/snapshot", "", "--host", target)
		if err != nil || snapshot["data"].(map[string]any)["capabilities"].(map[string]any)["management_ipv4"] != false {
			t.Fatalf("IPv6 snapshot must allow VLAN reads without advertising management IPv4: %v, %v", snapshot, err)
		}
		envelope, _, err := callAPI(t, "get", "/management/ipv4", "", "--host", target)
		expectAPIError(t, "unsupported", envelope, err)
	})
	t.Run("console link status", func(t *testing.T) {
		var out bytes.Buffer
		err := run(t.Context(), []string{"command", "--host", "ssh://192.0.2.10", "show", "interfaces", "status"}, os.Stdin, &out, io.Discard)
		header, row, _ := strings.Cut(out.String(), "\n")
		if err != nil || !strings.Contains(header, "Link") || strings.Join(strings.Fields(row), " ") != "port3 up 1000 Mbps full" {
			t.Fatalf("console port status: %q, %v", out.String(), err)
		}
	})
	t.Run("console packet counters", func(t *testing.T) {
		var out bytes.Buffer
		err := run(t.Context(), []string{"command", "--host", "ssh://192.0.2.10", "show", "interfaces", "counters"}, os.Stdin, &out, io.Discard)
		_, row, _ := strings.Cut(out.String(), "\n")
		if got := strings.Join(strings.Fields(row), " "); err != nil || got != "port3 up 131 2 670 4" {
			t.Fatalf("console packet counters: %q, %v", out.String(), err)
		}
	})
	t.Run("missing packet counter is not zero", func(t *testing.T) {
		t.Setenv("FIXTURE_RX_ERRORS", "-")
		var out bytes.Buffer
		err := run(t.Context(), []string{"command", "--host", "ssh://192.0.2.10", "show", "interfaces", "counters"}, os.Stdin, &out, io.Discard)
		if err == nil || out.Len() != 0 {
			t.Fatalf("missing packet counter: %q, %v", out.String(), err)
		}
	})
	t.Run("MAC table only shows VLAN-aware entries learned on the selected wired bridge", func(t *testing.T) {
		var out bytes.Buffer
		err := run(t.Context(), []string{"command", "--host", "ssh://192.0.2.10", "show", "mac", "address-table"}, os.Stdin, &out, io.Discard)
		_, row, _ := strings.Cut(out.String(), "\n")
		if got := strings.Join(strings.Fields(row), " "); err != nil || got != "42 02:00:00:00:00:11 dynamic port3" {
			t.Fatalf("wired MAC table: %q, %v", out.String(), err)
		}
	})
	t.Run("console prompt uses the SSH login and address", func(t *testing.T) {
		t.Setenv("LANCONTROL_USERNAME", "other-user")
		c := console{out: io.Discard}
		defer c.disconnect()
		if err := c.openDevice(t.Context(), []string{"ssh://operator@192.0.2.10:2222/br-test"}); err != nil {
			t.Fatal(err)
		}
		if got := c.prompt(); got != "openwrt:operator@192.0.2.10:2222# " {
			t.Fatalf("prompt with explicit user = %q", got)
		}
		c.disconnect()
		if err := c.openDevice(t.Context(), []string{"ssh://192.0.2.10/br-test"}); err != nil {
			t.Fatal(err)
		}
		if got := c.prompt(); got != "openwrt:other-user@192.0.2.10# " {
			t.Fatalf("prompt with environment user = %q", got)
		}
		c.disconnect()
		t.Setenv("LANCONTROL_USERNAME", "")
		if err := c.openDevice(t.Context(), []string{"ssh://192.0.2.10/br-test"}); err != nil {
			t.Fatal(err)
		}
		if got := c.prompt(); got != "openwrt:root@192.0.2.10# " {
			t.Fatalf("prompt with default user = %q", got)
		}
	})
	t.Run("SSH URL username overrides the API environment", func(t *testing.T) {
		t.Setenv("LANCONTROL_USERNAME", "other-user")
		envelope, _, err := callAPI(t, "get", "/device", "", "--host", "ssh://root@192.0.2.10/br-test")
		if err != nil || envelope["data"] == nil {
			t.Fatalf("API login with explicit SSH username: %v, %v", envelope, err)
		}
	})
}

func TestAPISelectsManagementScheme(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fixture.ServeHTTP(w, r)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")

	t.Run("forced HTTPS keeps its scheme", func(t *testing.T) {
		envelope, _, err := callAPI(t, "get", "/device", "", "--host", "https://"+host, "--username", "admin")
		expectAPIError(t, "operation_failed", envelope, err)
		if requests.Load() != 0 {
			t.Fatal("explicit HTTPS fell back to HTTP")
		}
	})
	t.Run("automatic detection", func(t *testing.T) {
		envelope, _, err := callAPI(t, "get", "/device", "", "--host", host, "--username", "admin")
		if err != nil || envelope["data"] == nil {
			t.Fatalf("bare host did not find the HTTP switch: %v / %v", envelope, err)
		}
	})
	t.Run("forced HTTP needs no extra flag", func(t *testing.T) {
		envelope, _, err := callAPI(t, "get", "/device", "", "--host", server.URL, "--username", "admin")
		if err != nil || envelope["data"] == nil {
			t.Fatalf("explicit HTTP did not find the switch: %v / %v", envelope, err)
		}
	})
}

func TestAPIInvalidTLSDoesNotFallBackToHTTP(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.StartTLS()
	defer server.Close()

	host := strings.TrimPrefix(server.URL, "https://")
	envelope, _, err := callAPI(t, "get", "/device", "", "--host", host)
	expectAPIError(t, "operation_failed", envelope, err)
	if got := connections.Load(); got != 1 {
		t.Fatalf("expected one TLS attempt and no HTTP retry, got %d connections", got)
	}
}

func TestStatelessCLIWriteModes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	server := httptest.NewServer(fixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	t.Run("explicit API write mode", func(t *testing.T) {
		const input = `{"name":"API edit"}`
		envelope, _, err := callAPI(t, "patch", "/vlans/42", "", append(flags, "--data", input)...)
		expectAPIError(t, "invalid_request", envelope, err)
		if fixture.writeCount() != 0 {
			t.Fatal("missing mode sent a native write")
		}
		for _, tc := range []struct {
			mode   string
			dryRun bool
			writes int
		}{
			{"--dry-run", true, 0},
			{"--apply", false, 1},
		} {
			envelope, _, err := callAPI(t, "patch", "/vlans/42", "", append(flags, "--data", input, tc.mode)...)
			if err != nil || fixture.writeCount() != tc.writes {
				t.Fatalf("%s: %v / %v; writes=%d", tc.mode, envelope, err, fixture.writeCount())
			}
			result := expectAPIWrite(t, envelope, tc.dryRun, true)
			if result["after"].(map[string]any)["name"] != "API edit" {
				t.Fatalf("%s: unexpected VLAN state: %v", tc.mode, result)
			}
		}
	})

	for _, tc := range []struct {
		name   string
		dryRun bool
		words  []string
		want   string
		writes int
	}{
		{"command preview", true, []string{"vlan", "rename", "42", "Shell edit"}, "Would change", 0},
		{"trailing dry run", false, []string{"vlan", "rename", "42", "Shell edit", "--dry-run"}, "Would change", 0},
		{"command execution", false, []string{"vlan", "rename", "42", "Shell edit"}, "Applied and verified", 1},
		{"command read", false, []string{"show", "vlan"}, "Default", 0},
		{"EOS session preview", true, []string{"configure session lab\nvlan 42\nname EOS edit\nexit\ncommit"}, "EOS edit", 0},
		{"EOS session execution", false, []string{"configure session lab\nvlan 42\nname EOS edit\nexit\ncommit"}, "Committed and verified", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"command"}
			if tc.dryRun {
				args = append(args, "--dry-run")
			}
			args = append(args, flags...)
			args = append(args, tc.words...)
			var out, stderr bytes.Buffer
			before := fixture.writeCount()
			if err := run(t.Context(), args, nil, &out, &stderr); err != nil ||
				!strings.Contains(out.String(), tc.want) || fixture.writeCount()-before != tc.writes {
				t.Fatalf("output %q, stderr %q, writes %d, error %v", out.String(), stderr.String(), fixture.writeCount()-before, err)
			}
		})
	}
	t.Run("EOS VLAN creation requires a name on this profile", func(t *testing.T) {
		before := fixture.writeCount()
		args := append([]string{"command"}, flags...)
		args = append(args, "configure session lab\nvlan 98\ncommit")
		var out, stderr bytes.Buffer
		if err := run(t.Context(), args, nil, &out, &stderr); !errors.Is(err, switches.ErrInvalidRequest) ||
			!strings.Contains(err.Error(), "name") || fixture.writeCount() != before {
			t.Fatalf("unnamed creation: %v, output %q, stderr %q, writes %d", err, &out, &stderr, fixture.writeCount()-before)
		}
	})
}

func TestAPIRejectsAmbiguousMutationsWithoutEchoingInput(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid request reached the device")
		http.NotFound(w, r)
	}))
	defer server.Close()
	for _, tc := range []struct {
		name, method, path string
		args               []string
	}{
		{"delete without opt-in", "delete", "/vlans/42", nil},
		{"both write modes", "delete", "/vlans/42", []string{"--dry-run", "--apply"}},
		{"duplicate field", "patch", "/vlans/42", []string{"--dry-run", "-d", `{"name":"first","name":"second"}`}},
		{"null membership", "patch", "/vlans/42", []string{"--dry-run", "-d", `{"tagged_ports":null}`}},
		{"credential field", "patch", "/vlans/42", []string{"--dry-run", "-d", `{"name":"Guest","password":"fixture-password"}`}},
		{"multiple requests", "patch", "/vlans/42", []string{"--dry-run", "-d", `{"name":"Guest"} {}`}},
		{"missing CLI setting", "patch", "/management/telnet-cli", []string{"--dry-run", "-d", `{}`}},
		{"extra CLI setting", "patch", "/management/telnet-cli", []string{"--dry-run", "-d", `{"enabled":true,"ssh_cli":{"enabled":false}}`}},
		{"unknown CLI setting field", "patch", "/management/ssh-cli", []string{"--dry-run", "-d", `{"enabled":true,"port":22}`}},
		{"two NTP operations", "patch", "/ntp", []string{"--dry-run", "-d", `{"add":{"host":"time.example"},"remove":""}`}},
		{"explicit zero NTP port", "patch", "/ntp", []string{"--dry-run", "-d", `{"add":{"host":"time.example","port":0}}`}},
		{"NTP activation with remove", "patch", "/ntp", []string{"--dry-run", "-d", `{"mode":"unicast","remove":"time.example"}`}},
		{"NTP bootstrap peers without activation", "patch", "/ntp", []string{"--dry-run", "-d", `{"servers":[{"host":"time.example"}]}`}},
		{"empty NTP bootstrap peers", "patch", "/ntp", []string{"--dry-run", "-d", `{"mode":"unicast","servers":[]}`}},
		{"invalid NTP bootstrap field", "patch", "/ntp", []string{"--dry-run", "-d", `{"mode":"unicast","servers":[{"host":"time.example","offset":5}]}`}},
		{"credential flag", "delete", "/vlans/42", []string{"--dry-run", "--password", "fixture-password"}},
		{"unknown method", "fixture-password", "/device", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := append([]string{"--host", server.URL, "--allow-http"}, tc.args...)
			envelope, printed, err := callAPI(t, tc.method, tc.path, "", flags...)
			expectAPIError(t, "invalid_request", envelope, err)
			if strings.Contains(printed, "fixture-password") {
				t.Fatalf("input was echoed: %s", printed)
			}
		})
	}
}

func TestAPINETGEARLoginRejectionIsDistinctFromReadFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("cmd") {
		case "home_login":
			io.WriteString(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
		case "home_loginAuth":
			attempts.Add(1)
			io.WriteString(w, `{"authId":42}`)
		case "home_loginStatus":
			io.WriteString(w, `{"data":{"status":"fail","message":"private-native-detail"}}`)
		case "":
			http.NotFound(w, r)
		default:
			t.Error("authentication rejection reached an authenticated route")
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	envelope, _, err := callAPI(t, "get", "/system", "", "--host", server.URL)
	expectAPIError(t, "authentication_failed", envelope, err)
	failure := envelope["error"].(map[string]any)
	if failure["reason"] != "login_rejected" || attempts.Load() != 1 ||
		strings.Contains(fmt.Sprint(failure["message"]), "private-native-detail") {
		t.Fatalf("unexpected rejection: %v, attempts=%d", failure, attempts.Load())
	}
}

func TestAPINETGEARCLISettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	const sessionID = "0123456789abcdefghijklmnopqrstuv"
	session := base64.StdEncoding.EncodeToString([]byte(sessionID + "10001" + key.N.Text(16)))
	var telnetEnabled, sshEnabled, ignoreWrite atomic.Bool
	var writes atomic.Int32
	var staleDNS atomic.Bool
	var dnsReads atomic.Int32
	var staticIP atomic.Bool
	var logHost atomic.Bool
	var logWrites atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		command := r.URL.Query().Get("cmd")
		switch command {
		case "":
			http.NotFound(w, r)
			return
		case "home_login":
			io.WriteString(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
			return
		case "home_loginAuth":
			io.WriteString(w, `{"authId":42}`)
			return
		case "home_loginStatus":
			fmt.Fprintf(w, `{"data":{"status":"ok","firstLogin":false,"sess":%q}}`, session)
			return
		}
		header, _ := base64.StdEncoding.DecodeString(r.Header.Get("X-CSRF-XSID"))
		decoded, err := rsa.DecryptPKCS1v15(nil, key, header)
		if err != nil || string(decoded) != sessionID {
			t.Error("missing authenticated session")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch command {
		case "home_logout":
			io.WriteString(w, `{"status":"ok"}`)
		case "sys_info":
			if r.Method != http.MethodGet {
				writes.Add(1)
				t.Error("system settings preview attempted a write")
				http.Error(w, "unexpected write", http.StatusMethodNotAllowed)
				return
			}
			io.WriteString(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1",
				"sysSN":"fixture-switch","sysName":"fixture","sysLocation":"Rack 1","sysContact":"NOC","macAddr":"02:00:00:00:00:08"}}`)
		case "sys_cpu_status":
			io.WriteString(w, `{"data":{"totalSysMem":4096,"availMem":1024}}`)
		case "log_remote":
			hosts := "[]"
			if logHost.Load() {
				hosts = `[{"host":"192.0.2.60","type":0,"port":514,"sev":2}]`
			}
			fmt.Fprintf(w, `{"data":{"state":1,"hosts":%s}}`, hosts)
		case "log_remoteAdd", "log_remoteDel":
			if r.Method != http.MethodPost {
				t.Errorf("unexpected request for %s", command)
				http.NotFound(w, r)
				return
			}
			logWrites.Add(1)
			logHost.Store(command == "log_remoteAdd")
			io.WriteString(w, `{"status":"ok"}`)
		case "home_home":
			io.WriteString(w, `{"data":{"model":"GS308T","sysSN":"fixture-switch","xsrf":"fixture-xsrf","ports":[
				{"port":"g1"},{"port":"g2"},{"port":"g3"},{"port":"g4"},{"port":"g5"},{"port":"g6"},{"port":"g7"},{"port":"g8"},
				{"port":"l1"},{"port":"l2"},{"port":"l3"},{"port":"l4"},{"port":"l5"},{"port":"l6"},{"port":"l7"},{"port":"l8"},{"port":"All"}]}}`)
		case "sys_ip", "sys_dnsConf":
			if r.Method != http.MethodGet {
				writes.Add(1)
				t.Error("management IPv4 request attempted a write")
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			if command == "sys_ip" {
				mode := 2
				if staticIP.Load() {
					mode = 0
				}
				fmt.Fprintf(w, `{"data":{"ip":"192.0.2.10","subnet":"255.255.255.0","gw":"192.0.2.1","mgmtVid":10,"mode":%d}}`, mode)
			} else {
				host := "192.0.2.53"
				if staleDNS.Load() && dnsReads.Add(1) > 1 {
					host = "192.0.2.55"
				}
				fmt.Fprintf(w, `{"data":{"state":1,"hostname":"","maxlen":8,"dnss":[{"ip":%q,"idx":0,"pref":1},{"ip":"2001:db8::53","idx":1,"pref":2}]}}`, host)
			}
		case "diag_remote", "access_ssh":
			state, field := &telnetEnabled, "state"
			if command == "access_ssh" {
				state, field = &sshEnabled, "admin"
			}
			if r.Method == http.MethodPost {
				writes.Add(1)
				var payload map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload) != 1 {
					t.Error("invalid mutation JSON")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				for form := range payload {
					fields, err := url.ParseQuery(form)
					if err != nil || fields.Get("xsrf") != "fixture-xsrf" ||
						(fields.Get(field) != "0" && fields.Get(field) != "1") {
						t.Error("missing authenticated form fields")
					}
					if command == "access_ssh" && (fields.Get("port") != "2222" ||
						fields.Get("sessTo") != "13" || fields.Get("maxSess") != "2") {
						t.Error("SSH write failed to preserve other settings")
					}
					if !ignoreWrite.Load() {
						state.Store(fields.Get(field) == "1")
					}
				}
				io.WriteString(w, `{"status":"ok"}`)
				return
			}
			nativeState := 0
			if state.Load() {
				nativeState = 1
			}
			if command == "access_ssh" {
				fmt.Fprintf(w, `{"data":{"admin":%d,"port":2222,"sessTo":13,"maxSess":2,"version":2}}`, nativeState)
			} else {
				fmt.Fprintf(w, `{"data":{"state":%d}}`, nativeState)
			}
		default:
			t.Errorf("unexpected NETGEAR command %q", command)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	flags := []string{"--host", server.URL, "--allow-http"}
	dryRunFlags := append(append([]string{}, flags...), "--dry-run")
	applyFlags := append(append([]string{}, flags...), "--apply")
	t.Run("remote syslog", func(t *testing.T) {
		const add = `{"host":"192.0.2.60"}`
		envelope, _, err := callAPI(t, "post", "/syslog", "", append(dryRunFlags, "-d", add)...)
		if err != nil || logWrites.Load() != 0 {
			t.Fatalf("preview: %v, %v, writes=%d", envelope, err, logWrites.Load())
		}
		want := map[string]any{"enabled": true, "destinations": []any{map[string]any{
			"host": "192.0.2.60", "port": float64(514), "transport": "udp", "severity": float64(2),
		}}}
		if result := expectAPIWrite(t, envelope, true, true); !reflect.DeepEqual(result["after"], want) {
			t.Fatalf("unexpected preview: %v", result)
		}
		var out, stderr bytes.Buffer
		block := "configure session\nlogging host 192.0.2.60\nshow session-config diffs\ncommit"
		if err := run(t.Context(), []string{"command", "--host", server.URL, "--dry-run", block}, nil, &out, &stderr); err != nil ||
			!strings.Contains(out.String(), "+logging host 192.0.2.60") || logWrites.Load() != 0 {
			t.Fatalf("console preview: %v, output=%q, stderr=%q, writes=%d", err, &out, &stderr, logWrites.Load())
		}
		envelope, _, err = callAPI(t, "post", "/syslog", "", append(applyFlags, "-d", add)...)
		if err != nil || logWrites.Load() != 1 {
			t.Fatalf("apply: %v, %v, writes=%d", envelope, err, logWrites.Load())
		}
		expectAPIWrite(t, envelope, false, true)
		envelope, _, err = callAPI(t, "get", "/syslog", "", flags...)
		if err != nil || !reflect.DeepEqual(envelope["data"], want) {
			t.Fatalf("readback: %v, %v", envelope, err)
		}
		envelope, _, err = callAPI(t, "get", "/syslog", "", append(flags, "--verified-only")...)
		expectAPIError(t, "unsupported", envelope, err)
		if failure := envelope["error"].(map[string]any); failure["reason"] != "verification_required" {
			t.Fatalf("expected explicit syslog qualification error: %v", failure)
		}
		envelope, _, err = callAPI(t, "post", "/syslog", "", append(dryRunFlags, "--verified-only", "-d", add)...)
		expectAPIError(t, "unsupported", envelope, err)
		if failure := envelope["error"].(map[string]any); failure["reason"] != "verification_required" || logWrites.Load() != 1 {
			t.Fatalf("expected explicit syslog write qualification error and no additional writes: %v", failure)
		}
		envelope, _, err = callAPI(t, "delete", "/syslog/192.0.2.60", "", applyFlags...)
		if err != nil || logWrites.Load() != 2 || logHost.Load() {
			t.Fatalf("delete: %v, %v, writes=%d", envelope, err, logWrites.Load())
		}
		expectAPIWrite(t, envelope, false, true)
	})
	t.Run("system metadata", func(t *testing.T) {
		envelope, _, err := callAPI(t, "get", "/system", "", flags...)
		if err != nil {
			t.Fatalf("read: %v (%v)", envelope, err)
		}
		info := envelope["data"].(map[string]any)
		if info["base_mac"] != "02:00:00:00:00:08" || info["settings"].(map[string]any)["name"] != "fixture" {
			t.Fatalf("unexpected system information: %v", info)
		}
		const input = `{"location":"Rack 12"}`
		envelope, _, err = callAPI(t, "patch", "/system", "", append(dryRunFlags, "-d", input)...)
		if err != nil {
			t.Fatalf("preview: %v (%v)", envelope, err)
		}
		result := expectAPIWrite(t, envelope, true, true)
		want := map[string]any{"name": "fixture", "location": "Rack 12", "contact": "NOC"}
		if !reflect.DeepEqual(result["after"], want) || writes.Load() != 0 {
			t.Fatalf("unexpected preview: %v; writes=%d", result, writes.Load())
		}
	})
	t.Run("management IPv4", func(t *testing.T) {
		config, _, err := callAPI(t, "get", "/management/ipv4", "", flags...)
		if err != nil {
			t.Fatalf("read: %v (%v)", config, err)
		}
		read := config["data"].(map[string]any)
		if read["mode"] != "dhcp" || read["interface"] != "Vlan10" ||
			read["configured"] != nil || read["effective"].(map[string]any)["address"] != "192.0.2.10/24" ||
			!reflect.DeepEqual(read["name_servers"], []any{"192.0.2.53"}) {
			t.Fatalf("DHCP lease was not reported separately: %v", read)
		}
		request := `{"mode":"static","address":"192.0.2.20/24","gateway":"192.0.2.1","name_servers":["192.0.2.54"]}`
		plan, _, err := callAPI(t, "patch", "/management/ipv4", "", append(dryRunFlags, "-d", request)...)
		if err != nil {
			t.Fatalf("plan: %v (%v)", plan, err)
		}
		change := expectAPIWrite(t, plan, true, true)
		after := change["after"].(map[string]any)
		if after["effective"] != nil ||
			after["configured"].(map[string]any)["address"] != "192.0.2.20/24" ||
			!reflect.DeepEqual(after["name_servers"], []any{"192.0.2.54"}) {
			t.Fatalf("invalid preview: %v", change)
		}
		warnings, ok := plan["warnings"].([]any)
		if !ok || len(warnings) != 1 {
			t.Fatalf("expected one reconnect advisory, got %v", plan["warnings"])
		}
		warning := warnings[0].(map[string]any)
		if warning["code"] != "management_ipv4_reconnect" || warning["ports"] != nil ||
			!strings.Contains(warning["message"].(string), "192.0.2.20") {
			t.Fatalf("invalid reconnect advisory: %v", warning)
		}
		envelope, _, err := callAPI(t, "patch", "/management/ipv4", "", append(applyFlags, "-d", request)...)
		expectAPIError(t, "unsupported", envelope, err)
		for _, setting := range []string{
			`{"mode":"dhcp","address":"192.0.2.20/24"}`,
			`{"mode":"static","address":"192.0.2.0/24"}`,
			`{"mode":"static","address":"192.0.2.20/24","gateway":"198.51.100.1"}`,
			`{"name_servers":["2001:db8::53"]}`,
		} {
			envelope, _, err := callAPI(t, "patch", "/management/ipv4", "", append(dryRunFlags, "-d", setting)...)
			expectAPIError(t, "invalid_request", envelope, err)
		}
		var out, stderr bytes.Buffer
		block := "configure session management\ninterface Vlan10\nip address 192.0.2.20/24\nexit\nip route 0.0.0.0/0 192.0.2.1\nip name-server 192.0.2.54\nshow session-config diffs\ncommit"
		args := []string{"command", "--host", server.URL, "--dry-run", block}
		if err := run(t.Context(), args, nil, &out, &stderr); err != nil ||
			!strings.Contains(out.String(), "+ ip address 192.0.2.20/24") ||
			!strings.Contains(out.String(), "Reconnect to the switch at its new management address, 192.0.2.20.") ||
			!strings.Contains(out.String(), "Commit check passed") {
			t.Fatalf("EOS management IPv4 preview: %v, output %q, stderr %q", err, &out, &stderr)
		}
		out.Reset()
		if err := run(t.Context(), []string{"command", "--host", server.URL, "show", "ip", "interface"}, nil, &out, &stderr); err != nil ||
			!strings.Contains(out.String(), "192.0.2.10/24") {
			t.Fatalf("EOS management IPv4 read: %v, output %q, stderr %q", err, &out, &stderr)
		}
		out.Reset()
		noOp := "configure session management\ninterface Vlan10\nip address dhcp\ncommit"
		if err := run(t.Context(), []string{"command", "--host", server.URL, noOp}, nil, &out, &stderr); err != nil ||
			!strings.Contains(out.String(), "No management IPv4 changes.") || strings.Contains(out.String(), "Reconnect") || writes.Load() != 0 {
			t.Errorf("management IPv4 no-op: %v, output %q, writes %d", err, &out, writes.Load())
		}
		staticIP.Store(true)
		out.Reset()
		toggle := "configure session management\nno ip route 0.0.0.0/0 192.0.2.1\ninterface Vlan10\nip address dhcp\nip address 192.0.2.20/24\nexit\ncommit"
		if err := run(t.Context(), []string{"command", "--host", server.URL, "--dry-run", toggle}, nil, &out, &stderr); err != nil ||
			!strings.Contains(out.String(), "-ip route 0.0.0.0/0 192.0.2.1") {
			t.Errorf("mode changes restored a removed route: %v, output %q", err, &out)
		}
		dhcp := `{"mode":"dhcp"}`
		plan, _, err = callAPI(t, "patch", "/management/ipv4", "", append(dryRunFlags, "-d", dhcp)...)
		staticIP.Store(false)
		if err != nil {
			t.Fatalf("DHCP plan: %v (%v)", plan, err)
		}
		change = expectAPIWrite(t, plan, true, true)
		after = change["after"].(map[string]any)
		if after["mode"] != "dhcp" || after["configured"] != nil ||
			after["effective"] != nil || !reflect.DeepEqual(after["name_servers"], []any{"192.0.2.53"}) {
			t.Fatalf("DHCP preview did not discard static settings and preserve DNS: %v", change)
		}
		staleDNS.Store(true)
		defer staleDNS.Store(false)
		out.Reset()
		if err := run(t.Context(), []string{"command", "--host", server.URL, "--dry-run", noOp}, nil, &out, &stderr); !errors.Is(err, switches.ErrConflict) ||
			strings.Contains(out.String(), "Commit check passed") {
			t.Fatalf("stale EOS management IPv4 preview: %v, output %q", err, &out)
		}
	})
	change := func(mode, path string, enabled, changed, before bool) {
		t.Helper()
		input := fmt.Sprintf(`{"enabled":%t}`, enabled)
		envelope, _, err := callAPI(t, "patch", path, "", append(flags, mode, "-d", input)...)
		if err != nil {
			t.Fatalf("%s %s: %v / %v", mode, path, envelope, err)
		}
		result := expectAPIWrite(t, envelope, mode == "--dry-run", changed)
		if !reflect.DeepEqual(result["before"], map[string]any{"enabled": before}) ||
			!reflect.DeepEqual(result["after"], map[string]any{"enabled": enabled}) {
			t.Fatalf("%s %s: unexpected settings: %v", mode, path, result)
		}
	}
	change("--dry-run", "/management/telnet-cli", true, true, false)
	change("--apply", "/management/ssh-cli", false, false, false)
	if writes.Load() != 0 {
		t.Fatal("plan or no-op changed the switch")
	}
	change("--apply", "/management/telnet-cli", true, true, false)
	change("--apply", "/management/ssh-cli", true, true, false)
	change("--apply", "/management/telnet-cli", false, true, true)
	if writes.Load() != 3 || !sshEnabled.Load() || telnetEnabled.Load() {
		t.Fatal("SSH and Telnet were not updated independently")
	}
	ignoreWrite.Store(true)
	envelope, _, err := callAPI(t, "patch", "/management/ssh-cli", "", append(applyFlags, "-d", `{"enabled":false}`)...)
	expectAPIError(t, "apply_uncertain", envelope, err)
	if writes.Load() != 4 || !sshEnabled.Load() {
		t.Fatal("an unverified change was retried or changed the baseline")
	}
}

func TestTRENDnetRPCConsoleSpanningTree(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	server := httptest.NewServer(newAPITRENDnet(t))
	defer server.Close()
	var out, stderr bytes.Buffer
	err := run(t.Context(), []string{"command", "--host", server.URL, "--username", "admin", "show", "spanning-tree"}, nil, &out, &stderr)
	if err != nil || !strings.Contains(out.String(), "Spanning tree: disabled") {
		t.Fatalf("spanning tree command: %v, output %q, stderr %q", err, out.String(), stderr.String())
	}
}

func TestTRENDnetRPCStartupBackupPreservesNativeBytes(t *testing.T) {
	f := newAPITRENDnet(t)
	server := httptest.NewServer(f)
	defer server.Close()
	conn, err := switching.Open(t.Context(), server.URL, switching.Options{AllowHTTP: true}, func(bool) (string, string, error) {
		return "fixture-admin", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.Backup == nil {
		t.Fatal("qualified TRENDnet RPC profile cannot export configuration")
	}
	data, err := conn.Backup.NativeBackup(t.Context())
	if err != nil || len(data) != 56 || string(data[:10]) != "TEG-3284WS" || f.writeCount() != 0 {
		t.Fatalf("invalid backup result: %d bytes, %v", len(data), err)
	}
	if err := trendnetrpc.ValidateStartupBackup(data); err != nil {
		t.Fatalf("exported startup backup failed validation: %v", err)
	}
	data[len(data)-1] ^= 1
	if err := trendnetrpc.ValidateStartupBackup(data); err == nil {
		t.Fatal("backup validation accepted corrupted bytes")
	}
}

func TestAPITRENDnetPreviewAndVerifiedApply(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	switchFixture := newAPITRENDnet(t)
	server := httptest.NewServer(switchFixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	snapshot, _, err := callAPI(t, "get", "/snapshot", "", flags...)
	if err != nil {
		t.Fatal(err)
	}
	data := snapshot["data"].(map[string]any)
	device := data["device"].(map[string]any)
	caps := data["capabilities"].(map[string]any)
	if device["brand"] != "TRENDnet" || device["model"] != "TEG-3284WS" || device["firmware"] != "1.00.003" ||
		caps["vlan_write"] != true || caps["interface_write"] != true || caps["lags"] != true {
		t.Fatalf("incorrect device or capabilities: %v / %v", device, caps)
	}
	if len(data["interfaces"].([]any)) != 28 || len(data["vlans"].([]any)) != 2 {
		t.Fatalf("incomplete snapshot: %v", data)
	}
	port := data["interfaces"].([]any)[6].(map[string]any)
	if port["port"] != "7" || port["enabled"] != true || port["description"] != "" || port["link_up"] != false {
		t.Fatalf("interface fields: %v", port)
	}
	if _, present := port["admission"]; present {
		t.Fatalf("unreported field should be absent: %v", port)
	}
	request := `{"tagged_ports":[]}`
	input := append(flags, "--data-file", "-")
	plan, _, err := callAPI(t, "patch", "/vlans/42", request, append(input, "--dry-run")...)
	if err != nil {
		t.Fatal(err)
	}
	wantBefore := map[string]any{"vlan_id": float64(42), "name": "Lab", "tagged_ports": []any{"7"}, "untagged_ports": []any{}}
	wantAfter := map[string]any{"vlan_id": float64(42), "name": "Lab", "tagged_ports": []any{}, "untagged_ports": []any{}}
	preview := expectAPIWrite(t, plan, true, true)
	if !reflect.DeepEqual(preview["before"], wantBefore) || !reflect.DeepEqual(preview["after"], wantAfter) || switchFixture.writeCount() != 0 {
		t.Fatalf("preview did not preserve omitted fields or wrote to the switch: %v", plan)
	}
	applied, _, err := callAPI(t, "patch", "/vlans/42", request, append(input, "--apply")...)
	if err != nil || switchFixture.writeCount() != 1 {
		t.Fatalf("apply did not report expected verified change: %v / %v", applied, err)
	}
	result := expectAPIWrite(t, applied, false, true)
	if !reflect.DeepEqual(result["before"], wantBefore) || !reflect.DeepEqual(result["after"], wantAfter) {
		t.Fatalf("apply returned incorrect VLAN state: %v", result)
	}
	for _, mode := range []string{"--dry-run", "--apply"} {
		retry, _, err := callAPI(t, "patch", "/vlans/42", request, append(input, mode)...)
		if err != nil || switchFixture.writeCount() != 1 {
			t.Fatalf("idempotent %s failed or wrote again: %v / %v", mode, retry, err)
		}
		result = expectAPIWrite(t, retry, mode == "--dry-run", false)
		if !reflect.DeepEqual(result["before"], wantAfter) || !reflect.DeepEqual(result["after"], wantAfter) {
			t.Fatalf("%s retry returned incorrect VLAN state: %v", mode, result)
		}
	}
}

func TestAPITRENDnetWriteFailuresDisambiguateRetrySafety(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	switchFixture := newAPITRENDnet(t)
	switchFixture.ignoreWrite = true
	server := httptest.NewServer(switchFixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	envelope, _, err := callAPI(t, "patch", "/interfaces/1", "", append(flags, "--dry-run", "-d", `{"description":"guarded"}`)...)
	expectAPIError(t, "conflict", envelope, err)
	envelope, _, err = callAPI(t, "patch", "/interfaces/7", "", append(flags, "--apply", "-d", `{"admission":"all"}`)...)
	expectAPIError(t, "unsupported", envelope, err)
	if switchFixture.writeCount() != 0 {
		t.Fatal("guarded or unsupported mutation was sent")
	}
	envelope, printed, err := callAPI(t, "patch", "/vlans/42", "", append(flags, "--apply", "-d", `{"name":"rename"}`)...)
	expectAPIError(t, "apply_uncertain", envelope, err)
	if switchFixture.writeCount() != 1 || strings.Contains(printed, "fixture-session-token") {
		t.Fatalf("expected one write and no token in output: %s", printed)
	}
}

func TestAPITRENDnetInterfaceApplyReturnsActualReadback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	switchFixture := newAPITRENDnet(t)
	server := httptest.NewServer(switchFixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http", "-d", `{"enabled":false}`}

	result, _, err := callAPI(t, "patch", "/interfaces/7", "", append(flags, "--dry-run")...)
	if err != nil || switchFixture.writeCount() != 0 {
		t.Fatalf("interface plan: %v / %v", result, err)
	}
	preview := expectAPIWrite(t, result, true, true)["after"].(map[string]any)
	if preview["enabled"] != false || preview["link_up"] != false {
		t.Fatalf("incorrect interface preview: %v", preview)
	}
	result, _, err = callAPI(t, "patch", "/interfaces/7", "", append(flags, "--apply")...)
	if err != nil || switchFixture.writeCount() != 1 {
		t.Fatalf("interface apply: %v / %v", result, err)
	}
	readback := expectAPIWrite(t, result, false, true)["after"].(map[string]any)
	if readback["enabled"] != false || readback["link_up"] != true || readback["pvid"] != float64(1) || readback["description"] != "" {
		t.Fatalf("expected verified values and actual link state, got %v", readback)
	}
}

func TestAPITRENDnetProtectedPortAdvisoryAndForce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	server := httptest.NewServer(fixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--verified-only"}
	invoke := func(path, body string, options ...string) (map[string]any, error) {
		t.Helper()
		result, _, err := callAPI(t, "patch", path, "", append(append(flags, "-d", body), options...)...)
		return result, err
	}
	expectWarning := func(response map[string]any, code string, ports ...any) {
		t.Helper()
		warnings, _ := response["warnings"].([]any)
		for _, item := range warnings {
			warning := item.(map[string]any)
			if warning["code"] == code && reflect.DeepEqual(warning["ports"], ports) {
				return
			}
		}
		t.Fatalf("missing warning %q for %v: %v", code, ports, response)
	}

	const add = `{"tagged_ports":["7","24","28"]}`
	preview, err := invoke("/vlans/42", add, "--dry-run")
	if err != nil || fixture.writeCount() != 0 {
		t.Fatalf("protected tagged additions should preview without force: %v, %v", preview, err)
	}
	expectAPIWrite(t, preview, true, true)
	expectWarning(preview, "protected_port_change", "24", "28")
	applied, err := invoke("/vlans/42", add, "--apply")
	if err != nil || fixture.writeCount() != 1 {
		t.Fatalf("tagged additions should be verified: %v, %v", applied, err)
	}
	expectWarning(applied, "protected_port_change", "24", "28")

	const remove = `{"tagged_ports":["7"]}`
	blocked, err := invoke("/vlans/42", remove, "--apply")
	expectAPIError(t, "conflict", blocked, err)
	detail := blocked["error"].(map[string]any)
	if detail["reason"] != "protected_port" ||
		!reflect.DeepEqual(detail["affected_resources"], []any{"/vlans/42", "/interfaces/24"}) ||
		!reflect.DeepEqual(detail["suggested_readback"], []any{"/vlans/42", "/interfaces/24/vlan"}) {
		t.Fatalf("protected port conflict lacks targeted readback: %v", detail)
	}
	forcedPreview, err := invoke("/vlans/42", remove, "--dry-run", "--force")
	if err != nil || fixture.writeCount() != 1 {
		t.Fatalf("forced removal should preview without writing: %v, %v", forcedPreview, err)
	}
	expectWarning(forcedPreview, "protected_port_override", "24", "28")
	shutdown, err := invoke("/interfaces/24", `{"enabled":false}`, "--dry-run", "--force")
	if err != nil || fixture.writeCount() != 1 {
		t.Fatalf("forced shutdown should preview without writing: %v, %v", shutdown, err)
	}
	expectWarning(shutdown, "protected_port_override", "24")

	pvid, err := invoke("/interfaces/24", `{"pvid":42}`, "--dry-run", "--force")
	expectAPIError(t, "conflict", pvid, err)

	for _, command := range [][]string{
		{"vlan", "42", "tagged", "ports", "7"},
		{"configure session fixture\nvlan 42\ntagged ports 7\nexit\ncommit"},
	} {
		var out, errOut bytes.Buffer
		args := append([]string{"command", "--force", "--dry-run"}, flags...)
		err := run(t.Context(), append(args, command...), os.Stdin, &out, &errOut)
		if err != nil || fixture.writeCount() != 1 ||
			!strings.Contains(out.String()+errOut.String(), "may interrupt management access. Ports: 24, 28") {
			t.Fatalf("forced CLI preview for %q: %v, stdout %s, stderr %s", command, err, &out, &errOut)
		}
	}

	fixture.mu.Lock()
	fixture.ignoreWrite = true
	fixture.mu.Unlock()
	uncertain, err := invoke("/vlans/42", remove, "--apply", "--force")
	expectAPIError(t, "apply_uncertain", uncertain, err)
	expectWarning(uncertain, "protected_port_override", "24", "28")
	if fixture.writeCount() != 2 {
		t.Fatalf("expected one forced attempt, got %d total writes", fixture.writeCount())
	}
	fixture.mu.Lock()
	fixture.ignoreWrite = false
	fixture.mu.Unlock()
	applied, err = invoke("/vlans/42", remove, "--apply", "--force")
	if err != nil || fixture.writeCount() != 3 {
		t.Fatalf("forced removal with verified readback: %v, %v", applied, err)
	}
	expectWarning(applied, "protected_port_override", "24", "28")
	expectAPIWrite(t, applied, false, true)
}

func TestAPITRENDnetConflictAndAbsentVLAN(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	switchFixture := newAPITRENDnet(t)
	server := httptest.NewServer(switchFixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	envelope, _, err := callAPI(t, "post", "/vlans", "", append(flags, "--dry-run", "-d", `{"vlan_id":42,"name":"Lab"}`)...)
	expectAPIError(t, "conflict", envelope, err)

	envelope, _, err = callAPI(t, "patch", "/vlans/43", "", append(flags, "--dry-run", "-d", `{"name":"Absent"}`)...)
	expectAPIError(t, "not_found", envelope, err)

	envelope, _, err = callAPI(t, "delete", "/vlans/43", "", append(flags, "--apply")...)
	if err != nil || switchFixture.writeCount() != 0 {
		t.Fatalf("deleting an absent VLAN must be a no-op: %v / %v", envelope, err)
	}
	if result := expectAPIWrite(t, envelope, false, false); result["before"] != nil || result["after"] != nil {
		t.Fatalf("deleting an absent VLAN reported existing state: %v", result)
	}
}

func TestAPITRENDnetPortSetChecksFinalLinkStatus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		name    string
		link    any
		allowed bool
	}{
		{"comes up", 1, true},
		{"missing", nil, false},
		{"unknown code", 9, false},
		{"unrecognized value", "down-ish", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newAPITRENDnet(t)
			fixture.portLinkChangeAt, fixture.changedPortLink = 5, tc.link
			server := httptest.NewServer(fixture)
			defer server.Close()
			request := `{"enabled":false}`
			envelope, _, err := callAPI(t, "patch", "/interfaces/7", "", "--host", server.URL, "--username", "admin", "--allow-http", "--data", request, "--apply")
			if tc.allowed {
				if err != nil || fixture.writeCount() != 1 {
					t.Fatalf("expected a verified write after carrier changed: %v / %v", envelope, err)
				}
				return
			}
			expectAPIError(t, "conflict", envelope, err)
			if fixture.writeCount() != 0 {
				t.Fatal("sent Port_Set with an unknown final link state")
			}
		})
	}
}

func TestAPITRENDnetFinalLinkConflictAfterPVIDWriteIsUncertain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	fixture.allowPVIDChange = true
	fixture.portLinkChangeAt, fixture.changedPortLink = 7, 9
	server := httptest.NewServer(fixture)
	defer server.Close()

	request := `{"pvid":42,"enabled":false}`
	envelope, _, err := callAPI(t, "patch", "/interfaces/7", "", "--host", server.URL, "--username", "admin", "--allow-http", "--data", request, "--apply")
	expectAPIError(t, "apply_uncertain", envelope, err)
	if fixture.writeCount() != 1 {
		t.Fatal("expected the PVID write followed by a blocked Port_Set")
	}
}

func TestAPITRENDnetWriteCapabilitiesRequireQualifiedUI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	fixture.unqualifiedUI = true
	server := httptest.NewServer(fixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	envelope, _, err := callAPI(t, "get", "/snapshot", "", flags...)
	if err != nil {
		t.Fatalf("unsupported UI should still allow inventory: %v / %v", envelope, err)
	}
	snapshot := envelope["data"].(map[string]any)
	caps := snapshot["capabilities"].(map[string]any)
	if caps["vlan_write"] != false || caps["interface_write"] != false ||
		caps["vlans"] != true || caps["interfaces"] != true || caps["lags"] != true ||
		len(snapshot["interfaces"].([]any)) != 28 {
		t.Fatalf("unsupported UI returned incorrect inventory or capabilities: %v", caps)
	}
	envelope, _, err = callAPI(t, "patch", "/interfaces/7", "", append(flags, "--data", `{"description":"rename"}`, "--dry-run")...)
	expectAPIError(t, "unavailable", envelope, err)
	if fixture.writeCount() != 0 {
		t.Fatal("unqualified firmware received a native write")
	}
}

func TestAPITRENDnetUnavailableUIProbeDoesNotReportUnsupported(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/main.html" {
			http.Error(w, "fixture-private-response", http.StatusServiceUnavailable)
			return
		}
		fixture.ServeHTTP(w, r)
	}))
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	request := `{"name":"rename"}`
	for _, tc := range []struct {
		name, method, path string
		extra              []string
	}{
		{"snapshot", "get", "/snapshot", nil},
		{"preview", "patch", "/vlans/42", []string{"--data", request, "--dry-run"}},
		{"apply", "patch", "/vlans/42", []string{"--data", request, "--apply"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			envelope, printed, err := callAPI(t, tc.method, tc.path, "", append(flags, tc.extra...)...)
			expectAPIError(t, "operation_failed", envelope, err)
			if strings.Contains(printed, "fixture-private-response") {
				t.Fatalf("UI probe leaked the native response: %s", printed)
			}
		})
	}
	for _, path := range []string{"/device", "/vlans", "/interfaces", "/lags"} {
		t.Run(path[1:], func(t *testing.T) {
			envelope, _, err := callAPI(t, "get", path, "", flags...)
			if err != nil || envelope["data"] == nil {
				t.Fatalf("individual RPC read should still work: %v / %v", envelope, err)
			}
		})
	}
	if fixture.writeCount() != 0 {
		t.Fatal("sent a native write without qualifying the web UI")
	}
}

func TestAPITRENDnetProbeOnlyFallsThroughForAbsentLoginSurfaces(t *testing.T) {
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		status int
		code   string
	}{
		{http.StatusNotFound, "unsupported"},
		{http.StatusMethodNotAllowed, "unsupported"},
		{http.StatusGone, "unsupported"},
		{http.StatusBadRequest, "operation_failed"},
		{http.StatusUnauthorized, "operation_failed"},
		{http.StatusForbidden, "operation_failed"},
		{http.StatusRequestTimeout, "operation_failed"},
		{http.StatusTooManyRequests, "operation_failed"},
		{http.StatusServiceUnavailable, "operation_failed"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/iss/specific/web_pub_key_data.js" {
					http.Error(w, "fixture-private-response", tc.status)
					return
				}
				if r.URL.Path == "/iss/specific/web_login_data.js" {
					t.Error("sent credentials without identifying the login surface")
				}
				http.NotFound(w, r)
			}))
			defer server.Close()
			envelope, printed, err := callAPI(t, "get", "/device", "", "--host", server.URL, "--username", "admin", "--allow-http")
			expectAPIError(t, tc.code, envelope, err)
			if strings.Contains(printed, "fixture-private-response") {
				t.Fatalf("probe leaked native response: %s", printed)
			}
		})
	}
}

func TestAPITRENDnetPVIDDistinguishesMissingVLANFromMissingMembership(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	fixture := newAPITRENDnet(t)
	server := httptest.NewServer(fixture)
	defer server.Close()
	flags := []string{"--host", server.URL, "--username", "admin", "--allow-http"}
	for _, tc := range []struct {
		id   int
		code string
	}{
		{42, "conflict"},
		{43, "not_found"},
	} {
		request := fmt.Sprintf(`{"pvid":%d}`, tc.id)
		envelope, _, err := callAPI(t, "patch", "/interfaces/7", "", append(flags, "--data", request, "--dry-run")...)
		expectAPIError(t, tc.code, envelope, err)
		envelope, _, err = callAPI(t, "patch", "/interfaces/7", "", append(flags, "--data", request, "--apply")...)
		expectAPIError(t, tc.code, envelope, err)
	}
	if fixture.writeCount() != 0 {
		t.Fatal("sent a PVID write without a valid untagged target")
	}
}

type apiTRENDnet struct {
	key              []byte
	mu               sync.Mutex
	name             string
	tagged           string
	writes           int
	ignoreWrite      bool
	portSevenChanged bool
	unqualifiedUI    bool
	physicalReads    int
	portLinkChangeAt int
	changedPortLink  any // nil omits port 7 link status from the selected lookup.
	allowPVIDChange  bool
	pvidChanged      bool
	lagDescriptions  map[int]string
	nextConfigSlot   string
}

func newAPITRENDnet(t *testing.T) *apiTRENDnet {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return &apiTRENDnet{key: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), name: "Lab", tagged: "02:00:00:00:00:00:00:00"}
}

func (s *apiTRENDnet) writeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes
}

func (s *apiTRENDnet) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := func(data any) {
		json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": data})
	}
	switch r.URL.Path {
	case "/iss/specific/web_pub_key_data.js":
		w.Write(s.key)
	case "/iss/specific/web_login_data.js":
		if r.URL.Query().Get("pelican") == "" || r.URL.Query().Get("pinkpanther") == "" {
			http.Error(w, "missing encrypted credentials", http.StatusForbidden)
			return
		}
		io.WriteString(w, `{"error":{"code":0},"gambit":"fixture-session-token"}`)
	case "/wmi/logout":
		io.WriteString(w, "OK")
	case "/main.html":
		if s.unqualifiedUI {
			io.WriteString(w, `<script src="/static/js/app.unknown.gzip.js"></script>`)
		} else {
			io.WriteString(w, `<script src="/static/js/app.d38fe595.gzip.js"></script>`)
			if s.lagDescriptions != nil {
				io.WriteString(w, `<script>var chunks={"chunk-28d6a172":"a41f2fa6"}</script>`)
			}
		}
	case "/iss1.conf":
		image := make([]byte, 56)
		copy(image, "TEG-3284WS")
		copy(image[48:], "CKSUM:\x1c\x25")
		w.Write(image)
	case "/iss/specific/phyInfEntry.js":
		s.physicalReads++
		ports := make([]map[string]any, 0, 28)
		for i := 1; i <= 28; i++ {
			admin, link := 1, 2
			if i == 7 && s.portSevenChanged {
				admin, link = 2, 1
			}
			if s.lagDescriptions != nil && i == 2 {
				link = 1
			}
			row := map[string]any{"phyInfIndex": i, "phyInfportDescription": s.lagDescriptions[i], "phyInfAdminStatus": admin, "phyInfLinkStatus": link, "phyInfMediaType": "1"}
			if i == 7 && s.physicalReads == s.portLinkChangeAt {
				if s.changedPortLink == nil {
					delete(row, "phyInfLinkStatus")
				} else {
					row["phyInfLinkStatus"] = s.changedPortLink
				}
			}
			ports = append(ports, row)
		}
		result(ports)
	case "/iss/specific/rpc.js":
		var rpc struct {
			Method string
			Params json.RawMessage
		}
		raw, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(raw))
		if err != nil || form.Get("Gambit") != "fixture-session-token" || json.Unmarshal([]byte(form.Get("RPC")), &rpc) != nil {
			http.Error(w, "invalid RPC request", http.StatusBadRequest)
			return
		}
		switch rpc.Method {
		case "CommonGet":
			var params struct{ Template string }
			json.Unmarshal(rpc.Params, &params)
			switch params.Template {
			case "sysSystemInfo":
				info := map[string]string{"sysInfoDescr": "TRENDnet TEG-3284WS", "sysInfoFirmwareVersion": "1.00.003"}
				if s.lagDescriptions != nil || s.nextConfigSlot != "" {
					info["sysInfoObjectID"] = "1.3.6.1.4.1.28866.3.8"
					info["sysInfoBootloaderVersion"] = "2.00.001"
				}
				result(info)
			case "sysSystemCtrl":
				result(map[string]string{"systemSwitchBaseMacAddress": "02-00-00-00-00-41"})
			case "sysConfig":
				result(map[string]string{"configCurrStartUpConfigID": "1", "configStartUpConfigID": s.nextConfigSlot, "configOperStatus": "0"})
			case "sysFW":
				result(map[string]string{"fwActualBootImageId": "1", "fwNextBootImageId": "1", "fwDlOperStatus": "0"})
			case "stpProtocolSetting":
				result(map[string]string{"stpStatus": "2", "stpVersion": "3", "stpBridgePriority": "32768", "stpBridgeHelloTime": "2", "stpBridgeMaxAge": "20", "stpBridgeForwardDelay": "15"})
			case "stpPortConfigurationEntry":
				ports := make([]map[string]string, 0, 28)
				for i := 1; i <= 28; i++ {
					ports = append(ports, map[string]string{"stpPort": fmt.Sprint(i), "stpPortState": "0", "stpPortRole": "0"})
				}
				result(ports)
			case "dot1qVlanStaticEntry":
				untagged := "00:00:00:00:00:00:00:00"
				if s.allowPVIDChange {
					untagged = "02:00:00:00:00:00:00:00"
				}
				result([]map[string]any{
					{"Count": 2, "dot1qVlanStaticVlanId": 1, "dot1qVlanStaticName": "Default", "dot1qVlanStaticEgressPorts": "ff:ff:ff:f0:00:00:00:00", "dot1qVlanStaticUntaggedPorts": "ff:ff:ff:f0:00:00:00:00"},
					{"Count": 2, "dot1qVlanStaticVlanId": 42, "dot1qVlanStaticName": s.name, "dot1qVlanStaticEgressPorts": s.tagged, "dot1qVlanStaticUntaggedPorts": untagged},
				})
			case "dot1qPortVlanEntry":
				ports := make([]map[string]string, 0, 28)
				for i := 1; i <= 28; i++ {
					pvid := "1"
					if i == 7 && s.pvidChanged {
						pvid = "42"
					}
					ports = append(ports, map[string]string{"dot1qPortIndex": fmt.Sprint(i), "dot1qPvid": pvid})
				}
				result(ports)
			case "laPortChannelEntry":
				lags := make([]map[string]any, 0, 8)
				for i := 29; i <= 36; i++ {
					lags = append(lags, map[string]any{"laPortChannelIfIndex": i, "laPortChannelMemberList": "00:00:00:00:00:00:00:00"})
				}
				if s.lagDescriptions != nil {
					lags[0]["laPortChannelMode"] = "1"
					lags[0]["laPortChannelMemberList"] = "60:00:00:00:00:00:00:00"
					lags[0]["laPortChannelActivePortList"] = "40:00:00:00:00:00:00:00"
				}
				result(lags)
			default:
				http.NotFound(w, r)
			}
		case "CommonSet":
			var params map[string]string
			if json.Unmarshal(rpc.Params, &params) == nil && len(params) == 2 && params["Template"] == "sysConfig" &&
				s.nextConfigSlot != "" && params["configStartUpConfigID"] == "2" {
				s.writes++
				s.nextConfigSlot = "2"
				result(nil)
				return
			}
			http.Error(w, "unexpected write", http.StatusBadRequest)
		case "BatchPost":
			s.writes++
			var rows []map[string]string
			if json.Unmarshal(rpc.Params, &rows) != nil || len(rows) != 1 {
				http.Error(w, "unexpected write", http.StatusBadRequest)
				return
			}
			if rows[0]["FuncName"] == "Port_Set" && rows[0]["phyInfIndex"] == "7" && rows[0]["phyInfAdminStatus"] == "2" {
				s.portSevenChanged = true
				result(nil)
				return
			}
			if s.lagDescriptions != nil && rows[0]["FuncName"] == "Port_Set" {
				port, _ := strconv.Atoi(rows[0]["phyInfIndex"])
				description, hasDescription := rows[0]["phyInfportDescription"]
				if (port == 2 || port == 3) && rows[0]["phyInfMediaType"] == "1" && hasDescription && len(rows[0]) == 4 {
					s.lagDescriptions[port] = description
					result(nil)
					return
				}
			}
			if rows[0]["FuncName"] == "TaggedVLAN_PVID" && s.allowPVIDChange &&
				rows[0]["dot1qPortIndex"] == "7" && rows[0]["dot1qPvid"] == "42" {
				s.pvidChanged = true
				result(nil)
				return
			}
			if rows[0]["FuncName"] != "TaggedVLAN_Mod" {
				http.Error(w, "unexpected write", http.StatusBadRequest)
				return
			}
			if !s.ignoreWrite {
				s.name = rows[0]["dot1qVlanStaticName"]
				bitmap := rows[0]["dot1qVlanStaticEgressPorts"]
				var parts []string
				for i := 0; i < len(bitmap); i += 2 {
					parts = append(parts, bitmap[i:i+2])
				}
				s.tagged = strings.Join(parts, ":")
			}
			result(nil)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func TestAPIReportInvalidRequestReason(t *testing.T) {
	typed := &switches.InvalidRequestError{
		Reason:  switches.InvalidVLANMemberRequired,
		Message: "Grandstream 802.1Q VLANs require at least one tagged or untagged member port.",
	}
	got := reportAPIError(typed)
	if got.Code != "invalid_request" || got.Reason != switches.InvalidVLANMemberRequired || got.Message != typed.Message {
		t.Fatalf("reportAPIError(InvalidRequestError) = %+v, want code=invalid_request reason=%q message=%q", got, typed.Reason, typed.Message)
	}

	generic := reportAPIError(switches.ErrInvalidRequest)
	if generic.Code != "invalid_request" || generic.Reason != "" {
		t.Fatalf("reportAPIError(ErrInvalidRequest) = %+v, want generic invalid_request without reason", generic)
	}
}
