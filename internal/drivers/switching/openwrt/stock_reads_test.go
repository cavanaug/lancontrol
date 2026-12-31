package openwrt

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/firmware"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestStockBridgeReadsReportKernelStateWithoutAdvertisingWrites(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Simulate the authenticated shell at the local SSH process boundary.
	// The fixture refuses any command outside the tested operations.
	const fixture = `#!/bin/sh
for remote; do :; done
case "$remote" in
  *lanctl-ready-*)
    [ -n "$FIXTURE_SYSLOG_STATE" ] || exit 1
    ready=${remote#*lanctl-ready-}
    ready=${ready%%\'*}
    printf 'lanctl-ready-%s %s\n' "$ready" "${FIXTURE_SYSLOG_EXEC_BOOT:-12345678-1234-4321-abcd-0123456789ab}"
    IFS= read -r callback || exit 1
    frame=${callback#*lanctl-result-}
    frame=${frame%%\'*}
    action= host=
    while IFS= read -r line; do
      case "$line" in
        'stage set "$work/system.cfg01.log_ip='*)
          [ -z "$action" ] || exit 1
          action=set
          host=${line#*=}
          host=${host%%\"*}
          case "$host" in collector.example|replacement.example) ;; *) exit 1;; esac;;
        'stage delete "$work/system.cfg01.log_ip"'*)
          [ -z "$action" ] || exit 1
          action=delete;;
        'stage set "$work/system.cfg01.log_port='*|'stage delete "$work/system.cfg01.log_port"'*)
          exit 1;;
        'report committed')
          if [ -n "$FIXTURE_SYSLOG_WRITES" ]; then
            printf '%s %s\n' "$action" "$host" >> "$FIXTURE_SYSLOG_WRITES"
          fi
          case "$action" in
            set)
              if [ -z "$FIXTURE_SYSLOG_SAVED_STUCK" ]; then
                printf '%s\n' "$host" > "$FIXTURE_SYSLOG_STATE"
              fi;;
            delete) rm "$FIXTURE_SYSLOG_STATE";;
            *) exit 1;;
          esac
          printf 'lanctl-result-%s committed\n' "$frame"
          IFS= read -r result || :
          exit 0;;
      esac
    done
    exit 1;;
esac
printf 'root@fixture:~# '
while IFS= read -r input; do
  if [ -z "$input" ]; then printf '\nroot@fixture:~# '; continue; fi
  while [ "${input#*lanctl-end:}" = "$input" ]; do
    IFS= read -r more || exit 1
    [ "${#more}" -le 511 ] || exit 1
    input="$input $more"
  done
  case "$input" in
    *'ubus call system board'*)
      data="${FIXTURE_SSH_CONNECTION:-192.0.2.1 50000 192.0.2.2 22}
 {\"hostname\":\"fixture-switch\",\"model\":\"GL.iNet GL-MT6000\",\"board_name\":\"glinet,gl-mt6000\",\"release\":{\"distribution\":\"OpenWrt\",\"version\":\"${FIXTURE_VERSION:-25.12.6}\",\"revision\":\"${FIXTURE_REVISION:-r33311-981c978eff}\"}}";;
    *'uci -q -C "" -X show /etc/config/system'*)
      log_options="system.cfg01.log_remote='0'"
      if [ -n "$FIXTURE_SYSLOG_STATE" ]; then
        log_options="system.cfg01.log_remote='${FIXTURE_SYSLOG_REMOTE:-1}'"
        if [ -f "$FIXTURE_SYSLOG_STATE" ]; then
          log_options="$log_options
system.cfg01.log_ip='$(cat "$FIXTURE_SYSLOG_STATE")'"
        fi
        if [ -n "$FIXTURE_SYSLOG_PORT" ]; then
          log_options="$log_options
system.cfg01.log_port='$FIXTURE_SYSLOG_PORT'"
        fi
      fi
      data="12345678-1234-4321-abcd-0123456789ab
${FIXTURE_SYSLOG_UCI_STATUS:-clean}
system.cfg01=system
system.cfg01.hostname='fixture'
$log_options
";;
    *'ubus call service list'*'"name":"log"'*)
      data='{"log":{"instances":{"logd":{"running":true}}}}'
      if [ -f "$FIXTURE_SYSLOG_STATE" ] || [ -n "$FIXTURE_SYSLOG_STUCK" ]; then
        host=collector.example
        if [ -z "$FIXTURE_SYSLOG_STUCK" ]; then host=$(cat "$FIXTURE_SYSLOG_STATE"); fi
        data="{\"log\":{\"instances\":{\"logd\":{\"running\":true},\"logremote\":
          {\"running\":true,\"command\":[\"/sbin/logread\",\"-f\",\"-h\",\"fixture\",\"-r\",\"$host\",\"${FIXTURE_SYSLOG_PORT:-514}\",\"-p\",\"/var/run/logread.2.pid\",\"-u\"]}}}}"
      fi;;
    *'/proc/sys/kernel/hostname'*'/lib/functions/system.sh'*'get_mac_label'*'ubus call system info'*)
      data="${FIXTURE_HOSTNAME-fixture-current}
${FIXTURE_BASE_MAC-02:00:00:00:00:AB}
${FIXTURE_SYSTEM_INFO:-"{\"uptime\":321,\"load\":[1234,5678,9012],\"memory\":{\"total\":1073741824,\"free\":268435456}}"}";;
    *'ubus call network.interface dump'*)
      data='{"interface":[
        {"interface":"wan6","up":true,"l3_device":"wan","proto":"dhcpv6",
         "ipv6-address":[{"address":"2001:db8:1::2","mask":64}],
         "route":[{"target":"::","mask":0,"nexthop":"fe80::dead"}]},
        {"interface":"lan","up":true,"l3_device":"br-lan","proto":"static",
         "ipv4-address":[{"address":"192.0.2.2","mask":24}],"dns-server":["192.0.2.53"],
         "ipv6-address":[{"address":"2001:db8:2::2","mask":64}],
         "ipv6-prefix-assignment":[{"address":"fd00:2::","mask":64,"local-address":{"address":"fd00:2::1","mask":64}}],
         "route":[{"target":"0.0.0.0","mask":0,"nexthop":"192.0.2.1"},
                  {"target":"::","mask":0,"nexthop":"fe80::2","source":"2001:db8:2::/64"},
                  {"target":"::","mask":0,"nexthop":"fe80::3","source":"2001:db8:3::/64"},
                  {"target":"::","mask":0,"nexthop":"fe80::4","table":100}]}
      ]}';;
    *'multicast_snooping'*) data="${FIXTURE_MULTICAST:-1}";;
    *'root_path_cost'*'hello_time'*)
      data="bridge ${FIXTURE_STP_MODE:-1} 32768 8000.020000000001 7000.020000000002 7 19 ${FIXTURE_STP_HELLO:-225} 2000 1500
 port lan1 0x7 3 19 32";;
    *'tx_packets tx_errors rx_packets rx_errors'*)
      data='lan1 1 19 4294967298 35 8 0 4
lan2 0 0 0 0 0 - 0';;
    *'brport/isolated'*'/flags"'*)
      [ -z "$FIXTURE_DSA_TRACE" ] || printf 'topology\n' >> "$FIXTURE_DSA_TRACE"
      flags=${FIXTURE_NETDEV_FLAGS:-0x1003}
      if [ -n "$FIXTURE_DSA_FLAGS" ]; then flags=$(cat "$FIXTURE_DSA_FLAGS"); fi
      data="lan1 br-lan 0 - - 0 $flags
lan2 br-lan - - - 1 0x1002
lan3 br-lan 0 - - 0 -
lan4 br-lan 0 - - 0 0x1003
lan5 br-lan 0 - - 0 0x1003";;
    *'vlan_filtering'*)
      data='lan1 br-lan 0 - -
lan2 br-lan - - -
lan3 br-lan 0 - -
lan4 br-lan 0 - -
lan5 br-lan 0 - -';;
    *'uci -q -X show network'*)
      [ -z "$FIXTURE_DSA_TRACE" ] || printf 'uci\n' >> "$FIXTURE_DSA_TRACE"
      data="network.lab=bridge-vlan
network.lab.device='br-lan'
network.lab.vlan='42'
network.lab.ports='lan1:u*' 'lan2:t'";;
    *'RTM_GETNEIGH'*'NTF_SELF'*)
      data='[
        {"dev":"lan1","master":"br-lan","lladdr":"02:00:00:00:00:01","vlan":42,"state":2},
        {"dev":"lan1","master":null,"lladdr":"02:00:00:00:00:01","vlan":42,"state":2,"flags":2},
        {"dev":"lan2","master":null,"lladdr":"02:00:00:00:00:01","vlan":42,"state":2,"flags":2},
        {"dev":"lan2","master":null,"lladdr":"02:00:00:00:00:02","vlan":42,"state":2,"flags":2},
        {"dev":"lan2","master":null,"lladdr":"02:00:00:00:00:03","vlan":42,"state":64,"flags":2},
        {"dev":"lan3","master":null,"lladdr":"02:00:00:00:00:04","vlan":42,"state":2,"flags":2},
        {"dev":"wlan0","master":null,"lladdr":"02:00:00:00:00:05","vlan":42,"state":2,"flags":2},
        {"dev":"lan2","master":null,"lladdr":"02:00:00:00:00:06","vlan":42,"state":2,"flags":0},
        {"dev":"lan1","master":null,"lladdr":"01:00:5e:00:00:01","vlan":42,"state":2,"flags":2},
        {"dev":"lan1","master":null,"lladdr":"02:00:00:00:00:07","state":2,"flags":2},
        {"dev":"lan1","master":null,"lladdr":"02:00:00:00:00:08","vlan":42,"state":2,"flags":2},
        {"dev":"lan2","master":null,"lladdr":"02:00:00:00:00:08","vlan":42,"state":2,"flags":2}]';;
    *'RTM_GETNEIGH'*)
      data='[{"dev":"lan1","master":"br-lan","lladdr":"02:00:00:00:00:01","vlan":42,"state":2}]';;
    *'RTM_GETLINK'*)
      [ -z "$FIXTURE_DSA_TRACE" ] || printf 'kernel\n' >> "$FIXTURE_DSA_TRACE"
      data='[["br-lan",[[42,0,null]]],["lan1",[[42,6,null]]],["lan2",[[42,0,null]]],["lan3",[]],["lan4",[]],["lan5",[]]]';;
    *) exit 1;;
  esac
  tag=${input##*lanctl-end:}
  tag=${tag%%\%s*}
  printf '\nlanctl-begin%s\n%s\nlanctl-end:%s0\nroot@fixture:~# ' "${tag%:}" "$data" "$tag"
done`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(fixture+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	connect := func(t *testing.T) *switches.Connection {
		t.Helper()
		conn, err := Connect(t.Context(), "ssh://192.0.2.2/br-lan", func(bool) (string, string, error) {
			return "", "", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
	t.Run("administrative state is independent of carrier", func(t *testing.T) {
		conn := connect(t)
		inventory, err := conn.Inventory.Inventory(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		on, off, unknown := inventory.Interfaces[0], inventory.Interfaces[1], inventory.Interfaces[2]
		if on.Port != "lan1" || on.Enabled == nil || !*on.Enabled || on.LinkUp == nil || *on.LinkUp ||
			off.Port != "lan2" || off.Enabled == nil || *off.Enabled || off.LinkUp != nil ||
			unknown.Port != "lan3" || unknown.Enabled != nil {
			t.Fatalf("unexpected interface state: %+v", inventory.Interfaces)
		}
		status, err := conn.Status.PortStatus(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if status[0].Admin != "up" || status[0].Enabled == nil || !*status[0].Enabled ||
			status[1].Admin != "down" || status[1].Enabled == nil || *status[1].Enabled ||
			status[2].Admin != "" || status[2].Enabled != nil {
			t.Fatalf("unexpected port status: %+v", status)
		}
	})
	t.Run("inventory readers share one immutable DSA sample per operation", func(t *testing.T) {
		dir := t.TempDir()
		trace, flags := filepath.Join(dir, "trace"), filepath.Join(dir, "flags")
		t.Setenv("FIXTURE_DSA_TRACE", trace)
		t.Setenv("FIXTURE_DSA_FLAGS", flags)
		setFlags := func(value string) {
			t.Helper()
			if err := os.WriteFile(flags, []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		assertSamples := func(count int) {
			t.Helper()
			data, err := os.ReadFile(trace)
			if err != nil || string(data) != strings.Repeat("topology\nuci\nkernel\n", count) {
				t.Fatalf("DSA trace = %q, %v; want %d complete samples", data, err, count)
			}
		}
		setFlags("0x1003")
		conn := connect(t)
		assertSamples(1) // Authentication/qualification is a separate sample.
		ctx := readsnapshot.Scope(t.Context())
		inv, err := conn.Inventory.Inventory(ctx)
		if err != nil || *inv.Interfaces[0].PVID != 42 || !*inv.Interfaces[0].Enabled ||
			*inv.Interfaces[0].Isolated || *inv.Interfaces[0].LinkUp {
			t.Fatalf("initial inventory = %+v, %v", inv, err)
		}
		inv.VLANs[0].Tagged[0] = "other"
		inv.VLANs[0].Untagged[0] = "other"
		*inv.Interfaces[0].PVID = 99
		*inv.Interfaces[0].Isolated = true
		*inv.Interfaces[0].Enabled = false
		*inv.Interfaces[0].LinkUp = true
		setFlags("0x1002")
		vlans, err := conn.VLAN.VLANs(ctx)
		if err != nil || vlans[0].Tagged[0] != "lan2" || vlans[0].Untagged[0] != "lan1" {
			t.Fatalf("VLANs = %+v, %v", vlans, err)
		}
		vlans[0].Tagged[0] = "other"
		ports, err := conn.PortVLAN.PortVLANs(ctx)
		if err != nil || ports[0].PVID != 42 || *ports[0].Isolated {
			t.Fatalf("PVIDs = %+v, %v", ports, err)
		}
		*ports[0].Isolated = true
		status, err := conn.Status.PortStatus(ctx)
		if err != nil || status[0].Enabled == nil || !*status[0].Enabled || *status[0].LinkUp {
			t.Fatalf("same-operation port status = %+v, %v; want original admin-up port", status, err)
		}
		*status[0].Enabled = false
		*status[0].LinkUp = true
		inv, err = conn.Inventory.Inventory(ctx)
		if err != nil || !*inv.Interfaces[0].Enabled || *inv.Interfaces[0].LinkUp || *inv.Interfaces[0].Isolated || inv.VLANs[0].Tagged[0] != "lan2" {
			t.Fatalf("caller mutated snapshot: %+v, %v", inv, err)
		}
		assertSamples(2)
		ctx = readsnapshot.Scope(ctx)
		status, err = conn.Status.PortStatus(ctx)
		if err != nil || status[0].Enabled == nil || *status[0].Enabled {
			t.Fatalf("next operation port status = %+v, %v; want new admin-down port", status, err)
		}
		assertSamples(3)
		conn.Close()
		if _, err := conn.Status.PortStatus(ctx); err == nil {
			t.Fatal("closed device returned cached status")
		}
		setFlags("0x1003")
		reconnected := connect(t)
		status, err = reconnected.Status.PortStatus(ctx)
		if err != nil || status[0].Enabled == nil || !*status[0].Enabled {
			t.Fatalf("reconnected port status = %+v, %v; want fresh admin-up port", status, err)
		}
		assertSamples(5) // New qualification and first read, even with the old scope.
	})
	t.Run("malformed netdevice flags fail inventory", func(t *testing.T) {
		t.Setenv("FIXTURE_NETDEV_FLAGS", "0xinvalid")
		conn, err := Connect(t.Context(), "ssh://192.0.2.2/br-lan", func(bool) (string, string, error) {
			return "", "", nil
		})
		if err == nil {
			conn.Close()
			t.Fatal("accepted malformed netdevice flags")
		}
	})
	t.Run("remote syslog reads and previews against stock UCI", func(t *testing.T) {
		conn := connect(t)
		if conn.SyslogRead == nil || conn.SyslogWrite == nil {
			t.Fatal("stock OpenWrt did not expose syslog")
		}
		if conn.FirmwareUpgrade == nil {
			t.Fatal("stock root connection did not expose firmware maintenance")
		}
		config, err := conn.SyslogRead.Syslog(t.Context())
		if err != nil || config.Enabled == nil || *config.Enabled || config.Destinations == nil || len(config.Destinations) != 0 {
			t.Fatalf("configured syslog = %+v, %v", config, err)
		}
		request := switches.Mutation{Resource: "syslog", Action: "create", Syslog: &switches.SyslogIntent{Host: "2001:db8::60"}}
		result, err := conn.Mutate(t.Context(), request, false)
		want := switches.SyslogConfig{Enabled: new(true), Destinations: []switches.SyslogDestination{
			{Host: "2001:db8::60", Port: 514, Transport: "udp", Enabled: new(true)},
		}}
		if err != nil || !result.Changed || !reflect.DeepEqual(result.After, want) {
			t.Fatalf("preview = %+v, %v; want %+v", result, err, want)
		}
		t.Setenv("FIXTURE_SYSLOG_UCI_STATUS", "pending")
		conn = connect(t)
		if _, err := conn.Mutate(t.Context(), request, false); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("preview with uncommitted system settings: %v", err)
		}
		verified, err := Connect(webmgmt.WithVerifiedOnly(t.Context()), "ssh://192.0.2.2/br-lan", func(bool) (string, string, error) {
			return "", "", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(verified.Close)
		if verified.SyslogRead != nil || verified.SyslogWrite != nil || verified.ChangeSet != nil {
			t.Fatal("draft syslog operations advertised in verified-only mode")
		}
		if verified.FirmwareUpgrade != nil {
			t.Fatal("firmware deployment advertised in verified-only mode")
		}
	})
	t.Run("firmware service requires root login", func(t *testing.T) {
		conn, err := Connect(t.Context(), "ssh://192.0.2.2/br-lan", func(bool) (string, string, error) {
			return "operator", "", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		if conn.FirmwareUpgrade != nil {
			t.Fatal("firmware maintenance advertised on a non-root connection")
		}
	})
	for _, tc := range []struct {
		name, version, revision string
		strict, wantStock       bool
	}{
		{"attested build", "25.12.7", "r33553-be3d18fc70", false, true},
		{"attested build with verified-only", "25.12.7", "r33553-be3d18fc70", true, true},
		{"series baseline", "25.12.0", "r32713-f919e7899d", false, true},
		{"later micro release", "25.12.11", "r33553-0000000000", false, true},
		{"later micro release with verified-only", "25.12.11", "r33553-0000000000", true, false},
		{"different release series", "26.06.0", "r33553-0000000000", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FIXTURE_VERSION", tc.version)
			t.Setenv("FIXTURE_REVISION", tc.revision)
			var warnings bytes.Buffer
			ctx := firmware.WithWarningOutput(t.Context(), &warnings)
			if tc.strict {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, "ssh://192.0.2.2/br-lan", func(bool) (string, string, error) {
				return "", "", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if (warnings.Len() == 0) != tc.wantStock {
				t.Errorf("supported = %t, firmware warnings = %q", tc.wantStock, warnings.String())
			}
			wantWrite := tc.wantStock && !tc.strict
			if (conn.IGMP != nil) != tc.wantStock || (conn.SystemInfoRead != nil) != tc.wantStock ||
				(conn.SyslogWrite != nil) != wantWrite || (conn.FirmwareUpgrade != nil) != wantWrite {
				t.Fatal("GL-MT6000 services do not match the selected firmware policy")
			}
		})
	}
	t.Run("remote syslog apply checks persisted and running state", func(t *testing.T) {
		t.Setenv("FIXTURE_SYSLOG_STATE", filepath.Join(t.TempDir(), "destination"))
		conn := connect(t)
		request := switches.Mutation{Resource: "syslog", Action: "create", Syslog: &switches.SyslogIntent{Host: "collector.example"}}
		result, err := conn.Mutate(t.Context(), request, true)
		if err != nil || !result.Changed {
			t.Fatalf("apply = %+v, %v", result, err)
		}
		result, err = conn.Mutate(t.Context(), request, true)
		if err != nil || result.Changed {
			t.Fatalf("no-op apply = %+v, %v", result, err)
		}
		t.Setenv("FIXTURE_SYSLOG_STUCK", "1")
		trace := filepath.Join(t.TempDir(), "topology-reads")
		t.Setenv("FIXTURE_DSA_TRACE", trace)
		conn = connect(t)
		ctx := readsnapshot.Scope(t.Context())
		if _, err := conn.Inventory.Inventory(ctx); err != nil {
			t.Fatal(err)
		}
		request.Action = "delete"
		if _, err := conn.Mutate(ctx, request, true); !errors.Is(err, switches.ErrApplyUncertain) {
			t.Fatalf("delete with remaining log service: %v", err)
		}
		if _, err := conn.Status.PortStatus(ctx); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(trace); err != nil || string(data) != strings.Repeat("topology\nuci\nkernel\n", 3) {
			t.Fatalf("DSA trace = %q, %v; want qualification, pre-write, and post-attempt samples", data, err)
		}
		config, err := conn.SyslogRead.Syslog(t.Context())
		if err != nil || len(config.Destinations) != 0 {
			t.Fatalf("delete did not update UCI configuration: %+v, %v", config, err)
		}
	})
	step := func(number int, action, host string) changeset.Operation[switches.Mutation] {
		return changeset.Operation[switches.Mutation]{Step: number, Mutation: switches.Mutation{
			Resource: "syslog", Action: action, Syslog: &switches.SyslogIntent{Host: host},
		}}
	}
	setupSyslogChangeSet := func(t *testing.T, host string) (changeset.Service[switches.Mutation], string, string) {
		t.Helper()
		dir := t.TempDir()
		saved, writes := filepath.Join(dir, "destination"), filepath.Join(dir, "writes")
		t.Setenv("FIXTURE_SYSLOG_STATE", saved)
		t.Setenv("FIXTURE_SYSLOG_WRITES", writes)
		if host != "" {
			if err := os.WriteFile(saved, []byte(host+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		conn := connect(t)
		if conn.ChangeSet == nil {
			t.Fatal("stock OpenWrt did not expose its syslog change set")
		}
		return conn.ChangeSet, saved, writes
	}
	assertNoSyslogWrites := func(t *testing.T, writes string) {
		t.Helper()
		if data, err := os.ReadFile(writes); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected no native writes: %q, %v", data, err)
		}
	}
	t.Run("syslog create binds the explicit UDP port to its preview", func(t *testing.T) {
		t.Setenv("FIXTURE_SYSLOG_PORT", "5514")
		backend, _, writes := setupSyslogChangeSet(t, "")
		ops := []changeset.Operation[switches.Mutation]{step(1, "create", "collector.example")}
		intent := ops[0].Mutation.Syslog
		intent.Port = new(5514)
		want := switches.SyslogConfig{Enabled: new(true), Destinations: []switches.SyslogDestination{
			{Host: "collector.example", Port: 5514, Transport: "udp", Enabled: new(true)},
		}}

		preview, err := backend.PreviewChangeSet(t.Context(), ops)
		if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" ||
			!reflect.DeepEqual(preview.Steps[0].After, want) {
			t.Fatalf("preview = %+v, %v; want planned %+v", preview, err, want)
		}
		assertNoSyslogWrites(t, writes)

		*intent.Port = 6514
		result, err := backend.CommitChangeSet(t.Context(), ops, &preview)
		if !errors.Is(err, switches.ErrConflict) || result.Attempted {
			t.Errorf("commit with a changed explicit port = %+v, %v; want preview conflict", result, err)
		}
		assertNoSyslogWrites(t, writes)

		intent.Port = nil
		result, err = backend.CommitChangeSet(t.Context(), ops, &preview)
		if !errors.Is(err, switches.ErrConflict) || result.Attempted {
			t.Errorf("commit with the port omitted = %+v, %v; want preview conflict", result, err)
		}
		assertNoSyslogWrites(t, writes)

		intent.Port = new(5514)
		result, err = backend.CommitChangeSet(t.Context(), ops, &preview)
		if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" ||
			!reflect.DeepEqual(result.Steps[0].After, want) {
			t.Fatalf("commit = %+v, %v; want verified %+v", result, err, want)
		}

		result, err = backend.CommitChangeSet(t.Context(), ops, nil)
		if err != nil || result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "unchanged" ||
			!reflect.DeepEqual(result.Steps[0].After, want) {
			t.Fatalf("reapply = %+v, %v; want unchanged %+v", result, err, want)
		}
		if data, err := os.ReadFile(writes); err != nil || string(data) != "set collector.example\n" {
			t.Fatalf("native transactions = %q, %v; want one host write", data, err)
		}
	})
	t.Run("syslog replacement previews both steps and writes log_ip once", func(t *testing.T) {
		backend, saved, writes := setupSyslogChangeSet(t, "collector.example")
		ops := []changeset.Operation[switches.Mutation]{
			step(2, "delete", "collector.example"), step(4, "create", "replacement.example"),
		}
		preview, err := backend.PreviewChangeSet(t.Context(), ops)
		if err != nil || len(preview.Steps) != 2 {
			t.Fatalf("preview = %+v, %v", preview, err)
		}
		old := preview.Steps[0].Before.(switches.SyslogConfig)
		empty := preview.Steps[0].After.(switches.SyslogConfig)
		newConfig := preview.Steps[1].After.(switches.SyslogConfig)
		if len(old.Destinations) != 1 || old.Destinations[0].Host != "collector.example" ||
			len(empty.Destinations) != 0 || !reflect.DeepEqual(empty, preview.Steps[1].Before) ||
			len(newConfig.Destinations) != 1 || newConfig.Destinations[0].Host != "replacement.example" {
			t.Fatalf("unexpected projected steps: %+v", preview.Steps)
		}
		for _, step := range preview.Steps {
			if step.Status != "planned" || step.Persistence != nil || len(step.Warnings) == 0 {
				t.Fatalf("unexpected preview step %+v", step)
			}
		}
		assertNoSyslogWrites(t, writes)
		if data, err := os.ReadFile(saved); err != nil || string(data) != "collector.example\n" {
			t.Fatalf("preview changed the startup source: %q, %v", data, err)
		}

		result, err := backend.CommitChangeSet(t.Context(), ops, &preview)
		if err != nil || !result.Attempted || len(result.Steps) != 2 {
			t.Fatalf("commit = %+v, %v", result, err)
		}
		wantPersistence := changeset.Persistence{SaveMode: "automatic"}
		for i, resultStep := range result.Steps {
			if resultStep.Step != ops[i].Step || resultStep.Status != "verified" ||
				resultStep.Persistence == nil || *resultStep.Persistence != wantPersistence {
				t.Fatalf("unexpected result step %+v", resultStep)
			}
		}
		if data, err := os.ReadFile(writes); err != nil || string(data) != "set replacement.example\n" {
			t.Fatalf("native transactions = %q, %v", data, err)
		}
		if data, err := os.ReadFile(saved); err != nil || string(data) != "replacement.example\n" {
			t.Fatalf("startup source = %q, %v", data, err)
		}
	})
	t.Run("syslog replacement rejects a stale preview and broader sets", func(t *testing.T) {
		backend, saved, writes := setupSyslogChangeSet(t, "collector.example")
		ops := []changeset.Operation[switches.Mutation]{
			step(1, "delete", "collector.example"), step(2, "create", "replacement.example"),
		}
		preview, err := backend.PreviewChangeSet(t.Context(), ops)
		if err != nil {
			t.Fatal(err)
		}
		differentDraft := []changeset.Operation[switches.Mutation]{ops[0], step(2, "create", "different.example")}
		if result, err := backend.CommitChangeSet(t.Context(), differentDraft, &preview); !errors.Is(err, switches.ErrConflict) || result.Attempted {
			t.Fatalf("commit against a preview for a different draft = %+v, %v", result, err)
		}
		for _, unsupported := range [][]changeset.Operation[switches.Mutation]{
			{ops[1], ops[0]},
			{ops[0], step(2, "create", "COLLECTOR.example")},
			{ops[0], ops[1], step(3, "delete", "replacement.example")},
			{ops[0], {Step: 2, Mutation: switches.Mutation{Resource: "vlan", Action: "create"}}},
		} {
			if result, err := backend.CommitChangeSet(t.Context(), unsupported, nil); !errors.Is(err, switches.ErrUnsupported) || result.Attempted {
				t.Fatalf("commit of an unqualified change set = %+v, %v", result, err)
			}
		}
		if err := os.WriteFile(saved, []byte("outside.example\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if result, err := backend.CommitChangeSet(t.Context(), ops, &preview); !errors.Is(err, switches.ErrConflict) || result.Attempted {
			t.Fatalf("stale commit = %+v, %v", result, err)
		}
		if result, err := backend.CommitChangeSet(t.Context(), ops, nil); !errors.Is(err, switches.ErrConflict) || result.Attempted {
			t.Fatalf("commit deleting a missing destination = %+v, %v", result, err)
		}
		assertNoSyslogWrites(t, writes)
	})
	t.Run("syslog replacement honors the native boot guard", func(t *testing.T) {
		t.Setenv("FIXTURE_SYSLOG_EXEC_BOOT", "12345678-1234-4321-abcd-1123456789ab")
		backend, _, writes := setupSyslogChangeSet(t, "collector.example")
		ops := []changeset.Operation[switches.Mutation]{
			step(1, "delete", "collector.example"), step(2, "create", "replacement.example"),
		}
		result, err := backend.CommitChangeSet(t.Context(), ops, nil)
		if !errors.Is(err, switches.ErrConflict) || result.Attempted || len(result.Steps) != 2 ||
			result.Steps[0].Status != "failed_before_write" || result.Steps[1].Status != "not_attempted" {
			t.Fatalf("commit on changed boot = %+v, %v", result, err)
		}
		assertNoSyslogWrites(t, writes)
	})
	t.Run("grouped syslog replacement cannot also enable remote logging", func(t *testing.T) {
		t.Setenv("FIXTURE_SYSLOG_REMOTE", "0")
		backend, _, writes := setupSyslogChangeSet(t, "collector.example")
		ops := []changeset.Operation[switches.Mutation]{
			step(1, "delete", "collector.example"), step(2, "create", "replacement.example"),
		}
		if result, err := backend.CommitChangeSet(t.Context(), ops, nil); !errors.Is(err, switches.ErrUnsupported) || result.Attempted {
			t.Fatalf("commit of replacement with remote logging disabled = %+v, %v", result, err)
		}
		assertNoSyslogWrites(t, writes)
	})
	t.Run("one-step syslog reports save mode and checks saved and running state", func(t *testing.T) {
		for _, tc := range []struct {
			name, stuck string
		}{
			{"verified", ""},
			{"running readback mismatch", "FIXTURE_SYSLOG_STUCK"},
			{"saved readback mismatch", "FIXTURE_SYSLOG_SAVED_STUCK"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.stuck != "" {
					t.Setenv(tc.stuck, "1")
				}
				backend, _, writes := setupSyslogChangeSet(t, "")
				ops := []changeset.Operation[switches.Mutation]{step(1, "create", "replacement.example")}
				result, err := backend.CommitChangeSet(t.Context(), ops, nil)
				wantStatus := "verified"
				if tc.stuck != "" {
					wantStatus = "uncertain"
					if !errors.Is(err, switches.ErrApplyUncertain) {
						t.Fatalf("commit error = %v; want uncertain apply", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				wantPersistence := changeset.Persistence{SaveMode: "automatic"}
				if !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != wantStatus ||
					result.Steps[0].Persistence == nil || *result.Steps[0].Persistence != wantPersistence {
					t.Fatalf("commit = %+v; want %s with %+v", result, wantStatus, wantPersistence)
				}
				if data, err := os.ReadFile(writes); err != nil || string(data) != "set replacement.example\n" {
					t.Fatalf("native transactions = %q, %v", data, err)
				}
				if tc.stuck == "" {
					result, err := backend.CommitChangeSet(t.Context(), ops, nil)
					if err != nil || result.Attempted || len(result.Steps) != 1 ||
						result.Steps[0].Status != "unchanged" || result.Steps[0].Persistence != nil {
						t.Fatalf("no-op commit = %+v, %v", result, err)
					}
					if data, err := os.ReadFile(writes); err != nil || string(data) != "set replacement.example\n" {
						t.Fatalf("no-op sent a native write: %q, %v", data, err)
					}
					ops[0] = step(2, "delete", "replacement.example")
					result, err = backend.CommitChangeSet(t.Context(), ops, nil)
					if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" ||
						result.Steps[0].Persistence == nil || *result.Steps[0].Persistence != wantPersistence {
						t.Fatalf("delete commit = %+v, %v", result, err)
					}
					if data, err := os.ReadFile(writes); err != nil || string(data) != "set replacement.example\ndelete \n" {
						t.Fatalf("native transactions after delete = %q, %v", data, err)
					}
				}
			})
		}
	})
	t.Run("netdevice errors and discards are distinct", func(t *testing.T) {
		conn := connect(t)
		rows, err := conn.Counters.PortCounters(t.Context())
		if err != nil || len(rows) != 2 || rows[0].Traffic == nil || rows[1].Traffic == nil {
			t.Fatalf("counter sample: %+v, %v", rows, err)
		}
		in, out := rows[0].Traffic.In, rows[0].Traffic.Out
		if rows[0].TXBad != 4294967298 || in.Errors == nil || *in.Errors != 8 || out.Errors == nil || *out.Errors != 2 ||
			in.Discards == nil || *in.Discards != 0 || out.Discards == nil || *out.Discards != 4 ||
			rows[1].Traffic.In.Discards != nil {
			t.Fatalf("unqualified measurements or incorrect counter widths: %+v", rows)
		}
	})
	t.Run("STP timers are measured in seconds", func(t *testing.T) {
		conn := connect(t)
		status, err := conn.STP.SpanningTree(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if status.Version != "stp" || status.RootPort != "lan1" || status.Hello != "2.25" ||
			status.MaxAge != "20" || status.Forward != "15" || len(status.Ports) != 1 {
			t.Fatalf("unexpected kernel STP status: %+v", status)
		}
		if port := status.Ports[0]; port.RoleKind != switches.STPPortRoleRoot || port.StateKind != switches.STPPortStateForwarding {
			t.Errorf("expected typed root forwarding on lan1: %+v", port)
		}
		t.Setenv("FIXTURE_STP_MODE", "2")
		status, err = connect(t).STP.SpanningTree(t.Context())
		if err != nil || !status.Enabled || status.Version != "" || status.Hello != "" || status.MaxAge != "" || status.Forward != "" {
			t.Fatalf("unexpected userspace STP status: %+v, %v", status, err)
		}
	})
	t.Run("malformed kernel STP timer fails the read", func(t *testing.T) {
		t.Setenv("FIXTURE_STP_HELLO", "-1")
		if _, err := connect(t).STP.SpanningTree(t.Context()); err == nil {
			t.Fatal("accepted malformed kernel STP timer")
		}
	})
	t.Run("snooping flag does not imply a group table or write support", func(t *testing.T) {
		conn := connect(t)
		if conn.IGMP == nil {
			t.Fatal("exact stock profile does not advertise IGMP status")
		}
		if conn.IGMPConfigWrite != nil || conn.MLDConfigWrite != nil || conn.IGMPGroupsRead != nil ||
			conn.MLDGroupsRead != nil || conn.InterfaceWrite != nil || conn.RSTPConfigRead != nil {
			t.Fatalf("network service was advertised beyond its qualified scope")
		}
		for _, flag := range []string{"1", "0", "invalid"} {
			t.Run(flag, func(t *testing.T) {
				t.Setenv("FIXTURE_MULTICAST", flag)
				status, err := connect(t).IGMP.IGMPSnooping(t.Context())
				if flag == "invalid" {
					if err == nil {
						t.Fatal("accepted malformed bridge snooping flag")
					}
					return
				}
				if err != nil || status.Enabled != (flag == "1") || !status.GroupsUnavailable ||
					status.Groups == nil || len(status.Groups) != 0 {
					t.Fatalf("unexpected IGMP status: %+v, %v", status, err)
				}
			})
		}
	})
	t.Run("include eligible learned entries seen only by the switch chip", func(t *testing.T) {
		conn := connect(t)
		entries, err := conn.MAC.MACTable(t.Context())
		want := []switches.MACEntry{
			{Address: "02:00:00:00:00:01", Port: "lan1", VLAN: 42, Type: "dynamic"},
			{Address: "02:00:00:00:00:02", Port: "lan2", VLAN: 42, Type: "dynamic"},
		}
		if err != nil || len(entries) != len(want) || entries[0] != want[0] || entries[1] != want[1] {
			t.Fatalf("MAC table = %+v, %v; want %+v", entries, err, want)
		}
	})
	t.Run("system information reports current hostname and native units", func(t *testing.T) {
		conn := connect(t)
		if conn.SystemInfoRead == nil {
			t.Fatal("exact stock profile does not advertise system information")
		}
		info, err := conn.SystemInfoRead.SystemInfo(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if info.ProductName != "GL.iNet GL-MT6000" || info.Settings == nil || info.Settings.Name == nil ||
			*info.Settings.Name != "fixture-current" || info.BaseMAC != "02:00:00:00:00:ab" ||
			info.UptimeSeconds == nil || *info.UptimeSeconds != 321 || info.TotalMemoryBytes == nil ||
			*info.TotalMemoryBytes != 1073741824 || info.FreeMemoryBytes == nil ||
			*info.FreeMemoryBytes != 268435456 || info.CPUUtilizationPercent != nil {
			t.Fatalf("unexpected system information: %+v", info)
		}
	})
	t.Run("system information permits unknown MAC and explicit zero counters", func(t *testing.T) {
		t.Setenv("FIXTURE_BASE_MAC", "")
		t.Setenv("FIXTURE_SYSTEM_INFO", `{"uptime":0,"memory":{"total":100,"free":0}}`)
		info, err := connect(t).SystemInfoRead.SystemInfo(t.Context())
		if err != nil || info.BaseMAC != "" || info.UptimeSeconds == nil || *info.UptimeSeconds != 0 ||
			info.FreeMemoryBytes == nil || *info.FreeMemoryBytes != 0 {
			t.Fatalf("unexpected system information: %+v, %v", info, err)
		}
	})
	t.Run("malformed native system data fails", func(t *testing.T) {
		for _, status := range []string{
			`{"memory":{"total":100,"free":0}}`,
			`{"uptime":0,"memory":{"total":100,"free":101}}`,
			`{"uptime":0,"memory":{"total":100,"free":-1}}`,
		} {
			t.Setenv("FIXTURE_SYSTEM_INFO", status)
			if _, err := connect(t).SystemInfoRead.SystemInfo(t.Context()); err == nil {
				t.Fatalf("accepted malformed system information %s", status)
			}
		}
	})
	t.Run("management IPv6 follows the SSH endpoint over IPv4 and IPv6", func(t *testing.T) {
		for _, endpoints := range []string{"192.0.2.1 50000 192.0.2.2 22", "2001:db8:2::1 50000 2001:0db8:0002::2 22", "fd00:2::2 50000 fd00:2::1 22"} {
			t.Setenv("FIXTURE_SSH_CONNECTION", endpoints)
			conn := connect(t)
			if conn.ManagementIPv6Read == nil {
				t.Fatal("exact stock profile does not advertise management IPv6")
			}
			ipv6, err := conn.ManagementIPv6Read.ManagementIPv6(t.Context())
			want := switches.ManagementIPv6{
				Addresses: []switches.ManagementIPv6Address{
					{Interface: "br-lan", Address: "2001:db8:2::2/64"},
					{Interface: "br-lan", Address: "fd00:2::1/64"},
				},
				EffectiveGateway: "fe80::2",
			}
			if endpoints == "fd00:2::2 50000 fd00:2::1 22" {
				want.EffectiveGateway = ""
			}
			if err != nil || !reflect.DeepEqual(ipv6, want) {
				t.Fatalf("management IPv6 for %q = %+v, %v; want %+v", endpoints, ipv6, err, want)
			}
			if endpoints == "192.0.2.1 50000 192.0.2.2 22" {
				ipv4, err := conn.ManagementIPv4Read.ManagementIPv4(t.Context())
				if err != nil || ipv4.Interface != "br-lan" || ipv4.Effective == nil ||
					ipv4.Effective.Address != "192.0.2.2/24" || ipv4.Effective.Gateway != "192.0.2.1" ||
					!reflect.DeepEqual(ipv4.NameServers, []string{"192.0.2.53"}) {
					t.Fatalf("unexpected management IPv4: %+v, %v", ipv4, err)
				}
			} else if conn.ManagementIPv4Read != nil {
				t.Fatal("IPv6 connection unexpectedly advertises management IPv4")
			}
		}
	})
	t.Run("IPv6 rejects an SSH address without an owning interface", func(t *testing.T) {
		t.Setenv("FIXTURE_SSH_CONNECTION", "2001:db8:4::1 50000 2001:db8:4::2 22")
		if _, err := connect(t).ManagementIPv6Read.ManagementIPv6(t.Context()); !errors.Is(err, switches.ErrUnsupported) {
			t.Fatalf("unmatched management address returned %v", err)
		}
	})
	t.Run("verified-only retains generic reads on unlisted firmware", func(t *testing.T) {
		t.Setenv("FIXTURE_REVISION", "r33311-unqualified")
		conn, err := Connect(webmgmt.WithVerifiedOnly(t.Context()), "ssh://192.0.2.2/br-lan", func(bool) (string, string, error) {
			return "", "", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		inventory, err := conn.Inventory.Inventory(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if conn.IGMP != nil || conn.SystemInfoRead != nil || conn.ManagementIPv6Read != nil ||
			conn.ManagementIPv4Read == nil || conn.ChangeSet != nil || inventory.Interfaces[0].Enabled != nil || inventory.Interfaces[0].Isolated != nil {
			t.Fatalf("unqualified stock observations: %+v", inventory.Interfaces)
		}
		entries, err := conn.MAC.MACTable(t.Context())
		if err != nil || len(entries) != 1 || entries[0].Port != "lan1" {
			t.Fatalf("unqualified MAC table = %+v, %v", entries, err)
		}
	})
}
