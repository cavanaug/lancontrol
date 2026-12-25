package openwrt

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/switchctl/internal/changeset"
	"github.com/cavanaug/switchctl/internal/switches"
	"github.com/cavanaug/switchctl/internal/transport/webmgmt"
)

func TestDecodeAndParseLuCISessionTimeout(t *testing.T) {
	got, err := decodeLuCISessionTimeout("3600\n")
	if err != nil || got.IdleTimeoutMinutes != 60 || got.MinIdleTimeoutMinutes != 1 || got.MaxIdleTimeoutMinutes != 86400 || got.DisableSupported {
		t.Fatalf("decode 3600 = %+v, err=%v", got, err)
	}
	for _, bad := range []string{"", "0", "-60", "90", "abc"} {
		if _, err := decodeLuCISessionTimeout(bad); err == nil {
			t.Errorf("decodeLuCISessionTimeout(%q) succeeded, want error", bad)
		}
	}

	digest := sha256.Sum256([]byte("luci-config"))
	raw := hex.EncodeToString(digest[:]) + "\n---BOOT---\nboot-123\n---CHANGES---\n---TIMEOUT---\n1800\n"
	st, err := parseLuCIState(raw)
	if err != nil || !st.clean || st.boot != "boot-123" || st.digest != digest || st.config.IdleTimeoutMinutes != 30 {
		t.Fatalf("parseLuCIState = %+v, err=%v", st, err)
	}

	dirty := hex.EncodeToString(digest[:]) + "\n---BOOT---\nboot-123\n---CHANGES---\nluci.sauth.sessiontime='900'\n---TIMEOUT---\n1800\n"
	stDirty, err := parseLuCIState(dirty)
	if err != nil || stDirty.clean {
		t.Fatalf("expected dirty state, got %+v, err=%v", stDirty, err)
	}

	script := luciConfigWriteScript(digest, 900)
	if !strings.Contains(script, hex.EncodeToString(digest[:])) || !strings.Contains(script, "luci.sauth.sessiontime=900") {
		t.Fatalf("unexpected write script:\n%s", script)
	}
}

func TestOpenWrtManagementWebChangeSet(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	const fixture = `#!/bin/sh
for remote; do :; done
case "$remote" in
  *wifictl-ready-*)
    ready=${remote#*wifictl-ready-}
    ready=${ready%%\'*}
    printf 'wifictl-ready-%s %s\n' "$ready" "${FIXTURE_EXEC_BOOT:-12345678-1234-4321-abcd-0123456789ab}"
    IFS= read -r callback || exit 1
    frame=${callback#*wifictl-result-}
    frame=${frame%%\'*}
    kind= value=
    while IFS= read -r line; do
      case "$line" in
        'uci -c "$work" set luci.sauth.sessiontime='*)
          kind=luci
          value=${line#*=}
          value=${value%% *}
          ;;
        'stage set "$work/system.cfg01.log_ip='*)
          kind=syslog
          value=${line#*=}
          value=${value%%\"*}
          ;;
        'report committed')
          case "$kind" in
            luci)
              if [ -n "$FIXTURE_LUCI_WRITES" ]; then
                printf '%s\n' "$value" >> "$FIXTURE_LUCI_WRITES"
              fi
              if [ -z "$FIXTURE_LUCI_STUCK" ]; then
                printf '%s\n' "$value" > "$FIXTURE_LUCI_STATE"
              fi
              printf 'wifictl-result-%s committed\n' "$frame"
              IFS= read -r _ || :
              exit 0;;
            syslog)
              if [ -n "$FIXTURE_SYSLOG_WRITES" ]; then
                printf 'set %s\n' "$value" >> "$FIXTURE_SYSLOG_WRITES"
              fi
              printf '%s\n' "$value" > "$FIXTURE_SYSLOG_STATE"
              printf 'wifictl-result-%s committed\n' "$frame"
              IFS= read -r _ || :
              exit 0;;
            *) exit 1;;
          esac
          ;;
      esac
    done
    exit 1;;
esac
printf 'root@fixture:~# '
while IFS= read -r input; do
  if [ -z "$input" ]; then printf '\nroot@fixture:~# '; continue; fi
  while [ "${input#*switchctl-end:}" = "$input" ]; do
    IFS= read -r more || exit 1
    input="$input $more"
  done
  case "$input" in
    *'ubus call system board'*)
      data="192.0.2.1 50000 192.0.2.2 22
{\"hostname\":\"fixture-switch\",\"model\":\"GL.iNet GL-MT6000\",\"board_name\":\"glinet,gl-mt6000\",\"release\":{\"distribution\":\"OpenWrt\",\"version\":\"25.12.6\",\"revision\":\"r33311-981c978eff\"}}";;
    *'brport/isolated'*'/flags"'*)
      data="lan1 br-lan 0 - - 0 0x1003";;
    *'uci -q -X show network'*)
      data="network.lab=bridge-vlan
network.lab.device='br-lan'
network.lab.vlan='42'
network.lab.ports='lan1:u*'";;
    *'RTM_GETLINK'*)
      data='[["br-lan",[[42,0,null]]],["lan1",[[42,6,null]]],["lan2",[[42,0,null]]],["lan3",[]],["lan4",[]],["lan5",[]]]';;
    *'---TIMEOUT---'*)
      secs=$(cat "$FIXTURE_LUCI_STATE")
      extra=""
      if [ -n "$FIXTURE_LUCI_EXTRA" ] && [ -f "$FIXTURE_LUCI_EXTRA" ]; then
        extra=$(cat "$FIXTURE_LUCI_EXTRA")
      fi
      sum=$(printf 'sessiontime=%s;%s' "$secs" "$extra" | sha256sum | awk '{print $1}')
      changes=""
      if [ -n "$FIXTURE_LUCI_DIRTY" ] && [ -f "$FIXTURE_LUCI_DIRTY" ]; then
        changes="luci.sauth.sessiontime='900'
"
      fi
      data="${sum}
---BOOT---
12345678-1234-4321-abcd-0123456789ab
---CHANGES---
${changes}---TIMEOUT---
${secs}
";;
    *'uci -q get luci.sauth.sessiontime'*)
      data="$(cat "$FIXTURE_LUCI_STATE")";;
    *'uci -q -C "" -X show /etc/config/system'*)
      log_options="system.cfg01.log_remote='1'"
      if [ -n "$FIXTURE_SYSLOG_STATE" ] && [ -f "$FIXTURE_SYSLOG_STATE" ]; then
        log_options="$log_options
system.cfg01.log_ip='$(cat "$FIXTURE_SYSLOG_STATE")'"
      fi
      data="12345678-1234-4321-abcd-0123456789ab
clean
system.cfg01=system
system.cfg01.hostname='fixture'
$log_options
";;
    *'ubus call service list'*'"name":"log"'*)
      data='{"log":{"instances":{"logd":{"running":true}}}}'
      if [ -n "$FIXTURE_SYSLOG_STATE" ] && [ -f "$FIXTURE_SYSLOG_STATE" ]; then
        host=$(cat "$FIXTURE_SYSLOG_STATE")
        data="{\"log\":{\"instances\":{\"logd\":{\"running\":true},\"logremote\":{\"running\":true,\"command\":[\"/sbin/logread\",\"-f\",\"-h\",\"fixture\",\"-r\",\"$host\",\"514\",\"-p\",\"/var/run/logread.2.pid\",\"-u\"]}}}}"
      fi;;
    *) exit 1;;
  esac
  tag=${input##*switchctl-end:}
  tag=${tag%%\%s*}
  printf '\nswitchctl-begin%s\n%s\nswitchctl-end:%s0\nroot@fixture:~# ' "${tag%:}" "$data" "$tag"
done
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}

	creds := func(bool) (string, string, error) { return "root", "", nil }
	connect := func(t *testing.T, verifiedOnly bool) *switches.Connection {
		t.Helper()
		ctx := t.Context()
		if verifiedOnly {
			ctx = webmgmt.WithVerifiedOnly(ctx)
		}
		conn, err := Connect(ctx, "ssh://192.0.2.2/br-lan", creds)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		return conn
	}

	mkWebOp := func(step, minutes int) changeset.Operation[switches.Mutation] {
		return changeset.Operation[switches.Mutation]{
			Step: step,
			Mutation: switches.Mutation{
				Resource:      "management_web",
				Action:        "update",
				ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &minutes},
			},
		}
	}

	setupState := func(t *testing.T, seconds string) (string, string, string) {
		t.Helper()
		work := t.TempDir()
		state := filepath.Join(work, "luci_timeout")
		extra := filepath.Join(work, "luci_extra")
		writes := filepath.Join(work, "luci_writes")
		if err := os.WriteFile(state, []byte(seconds+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FIXTURE_LUCI_STATE", state)
		t.Setenv("FIXTURE_LUCI_EXTRA", extra)
		t.Setenv("FIXTURE_LUCI_WRITES", writes)
		return state, extra, writes
	}

	assertNoWrites := func(t *testing.T, path string) {
		t.Helper()
		if data, err := os.ReadFile(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected no native writes in %s, got %q (%v)", path, data, err)
		}
	}

	t.Run("service binding respects verified-only", func(t *testing.T) {
		setupState(t, "3600")
		conn := connect(t, false)
		if conn.ChangeSet == nil || conn.ManagementWebWrite == nil || !conn.ManagementWebChangeSet {
			t.Fatalf("stock services: ChangeSet=%v ManagementWebWrite=%v ManagementWebChangeSet=%t",
				conn.ChangeSet != nil, conn.ManagementWebWrite != nil, conn.ManagementWebChangeSet)
		}
		verified := connect(t, true)
		if verified.ChangeSet != nil || verified.ManagementWebChangeSet {
			t.Fatalf("verified-only bound ChangeSet=%v ManagementWebChangeSet=%t",
				verified.ChangeSet != nil, verified.ManagementWebChangeSet)
		}
	})

	t.Run("preview, commit + readback, and no-op reapply", func(t *testing.T) {
		_, _, writes := setupState(t, "3600")
		conn := connect(t, false)
		ctx := t.Context()

		// Reject disable (0), above max, duplicate, force, and wrong action.
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{mkWebOp(1, 0)}); !errors.Is(err, switches.ErrUnsupported) {
			t.Fatalf("disable preview = %v, want ErrUnsupported", err)
		}
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{mkWebOp(1, 86401)}); !errors.Is(err, switches.ErrInvalidRequest) {
			t.Fatalf("above max preview = %v, want ErrInvalidRequest", err)
		}
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{mkWebOp(1, 30), mkWebOp(2, 45)}); !errors.Is(err, switches.ErrUnsupported) {
			t.Fatalf("duplicate preview = %v, want ErrUnsupported", err)
		}
		forced := mkWebOp(1, 30)
		forced.Force = true
		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{forced}); !errors.Is(err, switches.ErrUnsupported) {
			t.Fatalf("force preview = %v, want ErrUnsupported", err)
		}

		ops := []changeset.Operation[switches.Mutation]{mkWebOp(1, 30)}
		wantBefore := switches.ManagementWeb{IdleTimeoutMinutes: 60, MinIdleTimeoutMinutes: 1, MaxIdleTimeoutMinutes: 86400}
		wantAfter := switches.ManagementWeb{IdleTimeoutMinutes: 30, MinIdleTimeoutMinutes: 1, MaxIdleTimeoutMinutes: 86400}

		preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Step != 1 || preview.Steps[0].Status != "planned" ||
			preview.Steps[0].Before != wantBefore || preview.Steps[0].After != wantAfter ||
			preview.Steps[0].Persistence != nil || len(preview.Steps[0].Warnings) == 0 {
			t.Fatalf("preview = %+v, err=%v", preview, err)
		}
		assertNoWrites(t, writes)

		result, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
		wantPersistence := changeset.Persistence{SaveMode: "automatic"}
		if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" ||
			result.Steps[0].Before != wantBefore || result.Steps[0].After != wantAfter ||
			result.Steps[0].Persistence == nil || *result.Steps[0].Persistence != wantPersistence {
			t.Fatalf("commit = %+v, err=%v", result, err)
		}
		if data, err := os.ReadFile(writes); err != nil || string(data) != "1800\n" {
			t.Fatalf("native writes = %q, %v; want 1800", data, err)
		}
		fresh, err := conn.ManagementWebRead.ManagementWeb(ctx)
		if err != nil || fresh != wantAfter {
			t.Fatalf("readback = %+v, %v; want %+v", fresh, err, wantAfter)
		}

		// No-op reapply with preview and without preview must send zero additional writes.
		noopPreview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil || len(noopPreview.Steps) != 1 || noopPreview.Steps[0].Status != "unchanged" ||
			noopPreview.Steps[0].Before != wantAfter || noopPreview.Steps[0].After != wantAfter ||
			noopPreview.Steps[0].Persistence != nil || len(noopPreview.Steps[0].Warnings) != 0 {
			t.Fatalf("noop preview = %+v, err=%v", noopPreview, err)
		}
		noopRes, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &noopPreview)
		if err != nil || noopRes.Attempted || len(noopRes.Steps) != 1 || noopRes.Steps[0].Status != "unchanged" ||
			noopRes.Steps[0].Persistence != nil {
			t.Fatalf("noop commit = %+v, err=%v", noopRes, err)
		}
		if data, err := os.ReadFile(writes); err != nil || string(data) != "1800\n" {
			t.Fatalf("noop reapply triggered write: %q, %v", data, err)
		}
	})

	t.Run("stale baseline conflict and boot guard", func(t *testing.T) {
		state, extra, writes := setupState(t, "3600")
		conn := connect(t, false)
		ctx := t.Context()

		ops := []changeset.Operation[switches.Mutation]{mkWebOp(1, 30)}
		preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil {
			t.Fatal(err)
		}

		// Altered draft against original preview is rejected.
		if res, err := conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{mkWebOp(1, 45)}, &preview); !errors.Is(err, switches.ErrConflict) || res.Attempted {
			t.Fatalf("altered draft commit = %+v, %v; want ErrConflict", res, err)
		}

		// External change to /etc/config/luci (same timeout, different file digest) is rejected.
		if err := os.WriteFile(extra, []byte("unrelated=1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview); !errors.Is(err, switches.ErrConflict) || res.Attempted {
			t.Fatalf("stale digest commit = %+v, %v; want ErrConflict", res, err)
		}

		// External timeout change between preview and commit is rejected.
		_ = os.Remove(extra)
		if err := os.WriteFile(state, []byte("1200\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview); !errors.Is(err, switches.ErrConflict) || res.Attempted {
			t.Fatalf("stale timeout commit = %+v, %v; want ErrConflict", res, err)
		}
		assertNoWrites(t, writes)

		// Boot ID mismatch at transaction time fails before write.
		t.Setenv("FIXTURE_EXEC_BOOT", "12345678-1234-4321-abcd-1123456789ab")
		res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, nil)
		if !errors.Is(err, switches.ErrConflict) || res.Attempted || len(res.Steps) != 1 || res.Steps[0].Status != "failed_before_write" {
			t.Fatalf("boot mismatch commit = %+v, %v; want failed_before_write ErrConflict", res, err)
		}
		assertNoWrites(t, writes)
	})

	t.Run("uncommitted LuCI changes and diverging readback", func(t *testing.T) {
		_, _, writes := setupState(t, "3600")
		dirtyFlag := filepath.Join(t.TempDir(), "dirty")
		if err := os.WriteFile(dirtyFlag, []byte("1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FIXTURE_LUCI_DIRTY", dirtyFlag)
		conn := connect(t, false)
		ctx := t.Context()

		if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{mkWebOp(1, 30)}); !errors.Is(err, switches.ErrConflict) {
			t.Fatalf("dirty LuCI preview = %v, want ErrConflict", err)
		}
		assertNoWrites(t, writes)

		if err := os.Remove(dirtyFlag); err != nil {
			t.Fatal(err)
		}
		t.Setenv("FIXTURE_LUCI_STUCK", "1")
		ops := []changeset.Operation[switches.Mutation]{mkWebOp(1, 30)}
		preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil {
			t.Fatal(err)
		}
		res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
		if !errors.Is(err, switches.ErrApplyUncertain) || !res.Attempted || len(res.Steps) != 1 ||
			res.Steps[0].Status != "uncertain" || res.Steps[0].After != nil ||
			res.Steps[0].Persistence == nil || res.Steps[0].Persistence.SaveMode != "automatic" {
			t.Fatalf("diverging commit = %+v, err=%v", res, err)
		}
	})

	t.Run("mixed syslog and management_web batch", func(t *testing.T) {
		_, _, luciWrites := setupState(t, "3600")
		work := t.TempDir()
		syslogState := filepath.Join(work, "syslog_dest")
		syslogWrites := filepath.Join(work, "syslog_writes")
		t.Setenv("FIXTURE_SYSLOG_STATE", syslogState)
		t.Setenv("FIXTURE_SYSLOG_WRITES", syslogWrites)

		conn := connect(t, false)
		ctx := t.Context()

		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "syslog", Action: "create", Syslog: &switches.SyslogIntent{Host: "collector.example"}}},
			mkWebOp(2, 20),
		}
		preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil || len(preview.Steps) != 2 || preview.Steps[0].Status != "planned" || preview.Steps[1].Status != "planned" {
			t.Fatalf("mixed preview = %+v, err=%v", preview, err)
		}
		assertNoWrites(t, syslogWrites)
		assertNoWrites(t, luciWrites)

		res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
		if err != nil || !res.Attempted || len(res.Steps) != 2 ||
			res.Steps[0].Status != "verified" || res.Steps[1].Status != "verified" {
			t.Fatalf("mixed commit = %+v, err=%v", res, err)
		}
		wantSyslog := switches.SyslogConfig{Enabled: new(true), Destinations: []switches.SyslogDestination{
			{Host: "collector.example", Port: 514, Transport: "udp", Enabled: new(true)},
		}}
		if gotSyslog, err := conn.SyslogRead.Syslog(ctx); err != nil || !reflect.DeepEqual(gotSyslog, wantSyslog) {
			t.Fatalf("syslog readback = %+v, %v; want %+v", gotSyslog, err, wantSyslog)
		}
		if gotWeb, err := conn.ManagementWebRead.ManagementWeb(ctx); err != nil || gotWeb.IdleTimeoutMinutes != 20 {
			t.Fatalf("management_web readback = %+v, %v; want 20", gotWeb, err)
		}

		// Reapplying the mixed batch is a clean no-op.
		reapplyPreview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
		if err != nil || reapplyPreview.Steps[0].Status != "unchanged" || reapplyPreview.Steps[1].Status != "unchanged" {
			t.Fatalf("mixed reapply preview = %+v, err=%v", reapplyPreview, err)
		}
		reapplyRes, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &reapplyPreview)
		if err != nil || reapplyRes.Attempted || reapplyRes.Steps[0].Status != "unchanged" || reapplyRes.Steps[1].Status != "unchanged" {
			t.Fatalf("mixed reapply commit = %+v, err=%v", reapplyRes, err)
		}
		if data, err := os.ReadFile(syslogWrites); err != nil || string(data) != "set collector.example\n" {
			t.Fatalf("syslog writes after noop = %q, %v", data, err)
		}
		if data, err := os.ReadFile(luciWrites); err != nil || string(data) != "1200\n" {
			t.Fatalf("luci writes after noop = %q, %v", data, err)
		}
	})
}
