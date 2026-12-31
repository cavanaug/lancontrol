package switchcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/drivers/switching"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestCopyRunningConfigMergesThroughNativeChangeSet(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := console{out: &out}
	defer c.disconnect()
	ctx := t.Context()
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.execute(ctx, args); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, &out)
		}
		return out.String()
	}
	run("connect", (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String())
	input := filepath.Join(t.TempDir(), "saved config.cfg")
	const config = "!\nvlan 20\n   name Office\n!\ninterface 1/0/7\n   description Patch  panel\n   shutdown\n!\nend\n"
	if err := os.WriteFile(input, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	source := "client:" + input
	if preview := run("copy", source, "running-config", "--dry-run"); !strings.Contains(preview, "Office") {
		t.Fatalf("preview omitted intended change:\n%s", preview)
	}
	if live := run("show", "running-config"); strings.Contains(live, "name Office") {
		t.Fatal("preview changed the VLAN")
	}
	run("copy", source, "running-config", "--apply")
	saved := run("show", "running-config")
	if !strings.Contains(saved, "vlan 20\n   name Office\n") ||
		!strings.Contains(saved, "description Patch  panel\n   shutdown\n") || !strings.Contains(saved, "vlan 30\n   name test\n") {
		t.Fatalf("copy failed to merge both changes while preserving omitted settings:\n%s", saved)
	}
	const changed = "vlan 20\n   name Other\n!\ninterface 1/0/7\n   description Different\n   no shutdown\nend\n"
	if err := os.WriteFile(input, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	run("copy", source, "running-config", "--apply")
	if live := run("show", "running-config"); !strings.Contains(live, "name Other") || !strings.Contains(live, "description Different\n   no shutdown\n") {
		t.Fatalf("fixture did not diverge before restore:\n%s", live)
	}
	if err := os.WriteFile(input, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	run("copy", source, "running-config", "--apply")
	if got := run("show", "running-config"); got != saved {
		t.Fatalf("restored fixture did not match the original export:\n%s\nWant:\n%s", got, saved)
	}
	if result := run("copy", source, "running-config", "--apply"); !strings.Contains(result, "No changes to settings specified by configuration commands.") {
		t.Fatalf("reapplying the same file was not a no-op:\n%s", result)
	}

	if err := os.WriteFile(input, []byte("vlan 20\n   name NoWrite\n!\nreload\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.execute(ctx, []string{"copy", source, "running-config", "--apply"}); err == nil ||
		!strings.Contains(out.String(), "line 4") {
		t.Fatalf("apply did not report the unsupported line: %v\n%s", err, &out)
	}
	if live := run("show", "running-config"); !strings.Contains(live, "name Office") || strings.Contains(live, "name NoWrite") {
		t.Fatalf("unsupported input caused a partial write:\n%s", live)
	}
}

func TestRunningConfigCopyRestoresEOSTrunk(t *testing.T) {
	c, out := openInterfaceAdminFixture(t)
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := c.execute(t.Context(), args); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return out.String()
	}
	read := func() switches.Inventory {
		t.Helper()
		state, err := c.device.Inventory.Inventory(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	want := read()
	source := run("show", "running-config")
	const trunk = "interface 1/0/8\n   no shutdown\n   switchport mode trunk\n   switchport trunk native vlan 1\n   switchport trunk allowed vlan 1,20\n"
	if !strings.Contains(source, trunk) || strings.Contains(source, "reference only") {
		t.Errorf("export did not emit the EOS trunk stanza:\n%s", source)
	}
	for _, row := range []struct {
		id   int
		tags []string
	}{{20, []string{}}, {30, []string{"1/0/8"}}} {
		request := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: row.id, Tagged: &row.tags}}
		if result, err := c.device.Mutate(t.Context(), request, true); err != nil || !result.Changed {
			t.Fatalf("change fixture VLAN %d: %+v, %v", row.id, result, err)
		}
	}
	baseline := read()
	if shown := run("show", "running-config"); !strings.Contains(shown, "switchport trunk allowed vlan 1,30\n") {
		t.Errorf("export did not reflect the changed trunk:\n%s", shown)
	}
	path := filepath.Join(t.TempDir(), "running.cfg")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	native := &interfaceAdminTestChangeSet{Service: c.device.ChangeSet}
	c.device.ChangeSet = native
	if shown := run("copy", "client:"+path, "running-config", "--dry-run"); !strings.Contains(shown, "(planned)") {
		t.Fatalf("copy did not plan the trunk transition:\n%s", shown)
	}
	if native.commits != 0 || !reflect.DeepEqual(read(), baseline) {
		t.Fatal("preview changed native configuration")
	}
	if shown := run("copy", "client:"+path, "running-config", "--apply"); !strings.Contains(shown, "(verified)") {
		t.Fatalf("copy did not verify the trunk transition:\n%s", shown)
	}
	if native.attemptedWrites != 1 || !reflect.DeepEqual(read(), want) {
		t.Fatal("native readback differed from source, or copy changed unrelated settings")
	}
	if shown := run("copy", "client:"+path, "running-config", "--apply"); !strings.Contains(shown, "No changes to settings specified by configuration commands.") || native.attemptedWrites != 1 {
		t.Fatalf("reapply was not a no-op:\n%s", shown)
	}
}

func TestRunningConfigReflectsNativeUITrunkChanges(t *testing.T) {
	fixture := "../drivers/switching/tplinkjetstream/testdata/sg2008"
	show := func(t *testing.T, dir string) string {
		t.Helper()
		var out bytes.Buffer
		c := &console{out: &out}
		defer c.disconnect()
		if err := c.execute(t.Context(), []string{"connect", (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()}); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		if err := c.execute(t.Context(), []string{"show", "running-config"}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	dir, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}
	original := show(t, dir)
	for _, tc := range []struct {
		name, file, before, after, previous, next string
	}{
		{"tag removed", "vlanCfg.json", `"member2":"1/0/8"`, `"member2":""`, "switchport trunk allowed vlan 1,20\n", "switchport trunk allowed vlan 1\n"},
		{"ingress no longer equivalent", "vlanPortCfg.json", `"key":"1/0/8","pvid":1,"ingress_check":1`, `"key":"1/0/8","pvid":1,"ingress_check":0`, "   switchport mode trunk\n   switchport trunk native vlan 1\n   switchport trunk allowed vlan 1,20\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := t.TempDir()
			if err := os.CopyFS(changed, os.DirFS(dir)); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(changed, tc.file)
			native, err := os.ReadFile(path)
			if err != nil || strings.Count(string(native), tc.before) != 1 {
				t.Fatalf("native fixture is missing the expected field: %v", err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(native), tc.before, tc.after, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(original, tc.previous) {
				t.Fatalf("initial capture did not render the expected commands:\n%s", original)
			}
			if got, want := show(t, changed), strings.Replace(original, tc.previous, tc.next, 1); got != want {
				t.Fatalf("expected only the affected EOS settings to change:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

func TestConfigCopyRejectsUnqualifiedTrunksBeforeWrites(t *testing.T) {
	const mode = "   switchport mode trunk\n"
	const native = "   switchport trunk native vlan "
	const allowed = "   switchport trunk allowed vlan "
	for _, tc := range []struct{ name, port, settings string }{
		{"partial stanza", "1/0/8", mode + native + "1\n"},
		{"native not allowed", "1/0/8", mode + native + "1\n" + allowed + "20\n"},
		{"native VLAN change", "1/0/8", mode + native + "20\n" + allowed + "1,20\n"},
		{"multiple untagged VLANs", "1/0/7", mode + native + "20\n" + allowed + "20,30\n"},
		{"absent VLAN", "1/0/8", mode + native + "1\n" + allowed + "1,999\n"},
		{"conflicting membership", "1/0/8", mode + native + "1\n" + allowed + "1,20\n!\nvlan 20\n   tagged ports none\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out := openInterfaceAdminFixture(t)
			writer := &interfaceAdminTestChangeSet{Service: c.device.ChangeSet}
			c.device.ChangeSet = writer
			input := filepath.Join(t.TempDir(), "trunk.cfg")
			text := "vlan 20\n   name MustNotWrite\n!\ninterface " + tc.port + "\n" + tc.settings + "end\n"
			if err := os.WriteFile(input, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := c.execute(t.Context(), []string{"copy", "client:" + input, "running-config", "--apply"}); err == nil || writer.commits != 0 {
				t.Fatalf("unqualified trunk reached commit: %v\n%s", err, out)
			}
		})
	}
}

func TestCopyChecksSettingsOutsideNativeWriteScope(t *testing.T) {
	for _, tc := range []struct {
		name       string
		timer      int
		wantErr    bool
		wantVLAN20 string
	}{
		{"unchanged", 60, false, "Renamed"},
		{"different", 120, true, "lab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := openInterfaceAdminFixture(t)
			c.device.LLDPRead = &runningConfigFixture{}
			c.device.ChangeSet = configCopyInterleavedChangeSet{Service: c.device.ChangeSet}
			input := filepath.Join(t.TempDir(), "settings.cfg")
			args := []string{"copy", "client:" + input, "running-config", "--apply"}
			text := fmt.Sprintf("lldp timer %d\n!\nvlan 20\n   name Renamed\nend\n", tc.timer)
			if err := os.WriteFile(input, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			err := c.execute(t.Context(), args)
			if (err != nil) != tc.wantErr {
				t.Fatalf("copy returned %v; want error=%t", err, tc.wantErr)
			}
			rows, err := c.device.VLAN.VLANs(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range rows {
				if row.ID == 20 && row.Name == tc.wantVLAN20 {
					return
				}
			}
			t.Fatalf("VLAN 20 did not read back as %q: %+v", tc.wantVLAN20, rows)
		})
	}
}

func TestCopyRoutesReadbackOnlyInterfaceOnVLANBatch(t *testing.T) {
	for _, tc := range []struct {
		name, setting string
		match         bool
	}{
		{"matching", "no shutdown", true},
		{"different", "shutdown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, out := openInterfaceAdminFixture(t)
			batch := &copyVLANOnlyBatch{Service: c.device.ChangeSet}
			c.device.ChangeSet = batch
			c.device.ConfigCopyWrites = switches.CopyVLAN
			input := filepath.Join(t.TempDir(), "settings.cfg")
			text := "vlan 20\n   name lab\n!\ninterface 1/0/7\n   " + tc.setting + "\nend\n"
			if err := os.WriteFile(input, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"--dry-run", "--apply"} {
				err := c.execute(t.Context(), []string{"copy", "client:" + input, "running-config", mode})
				if (err == nil) != tc.match || batch.misrouted {
					t.Fatalf("%s: err=%v, misrouted=%t\n%s", mode, err, batch.misrouted, out)
				}
			}
		})
	}
}

func TestTRENDnetRPCCopyChecksInterfaceOutsideVLANBatch(t *testing.T) {
	f := newAPITRENDnet(t)
	f.nextConfigSlot = "1" // Supplies the exact stock bootloader identity.
	server := httptest.NewServer(f)
	defer server.Close()
	conn, err := switching.Open(t.Context(), server.URL, switching.Options{AllowHTTP: true}, func(bool) (string, string, error) {
		return "fixture-admin", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.ChangeSet == nil || conn.InterfaceWrite == nil {
		t.Fatal("fixture did not bind both the VLAN batch and the separate interface writer")
	}
	// Restrict running reads to the fields this focused loopback fixture serves.
	conn.Services = switches.Services{ChangeSet: conn.ChangeSet, ConfigCopyWrites: conn.ConfigCopyWrites,
		Status: conn.Status, VLAN: conn.VLAN, InterfaceWrite: conn.InterfaceWrite}
	var out bytes.Buffer
	c := console{out: &out, device: conn}
	input := filepath.Join(t.TempDir(), "interface.cfg")
	for _, tc := range []struct{ text, output string }{
		{"no shutdown", "Verified 1 unchanged settings outside the native write scope."},
		{"shutdown", "line 2:"},
	} {
		if err := os.WriteFile(input, []byte("interface 7\n   "+tc.text+"\nend\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"--dry-run", "--apply"} {
			out.Reset()
			err := c.execute(t.Context(), []string{"copy", "client:" + input, "running-config", mode})
			if (err == nil) != (tc.text == "no shutdown") || !strings.Contains(out.String(), tc.output) || f.writeCount() != 0 {
				t.Fatalf("%s %s: %v, writes=%d\n%s", mode, tc.text, err, f.writeCount(), &out)
			}
		}
	}
}

func TestCopyRejectsMixedChangesWithoutNativeGuard(t *testing.T) {
	c, out := openInterfaceAdminFixture(t)
	c.device.ConfigCopyWrites = switches.CopyVLAN
	batch := &interfaceAdminTestChangeSet{Service: c.device.ChangeSet}
	c.device.ChangeSet = batch // The wrapper has no guarded commit method.
	input := filepath.Join(t.TempDir(), "unguarded.cfg")
	text := "vlan 20\n   name MustNotWrite\n!\ninterface 1/0/7\n   no shutdown\nend\n"
	if err := os.WriteFile(input, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	err := c.execute(t.Context(), []string{"copy", "client:" + input, "running-config", "--apply"})
	if !errors.Is(err, switches.ErrUnsupported) || batch.commits != 0 || !strings.Contains(err.Error(), "cannot revalidate") {
		t.Fatalf("an unguarded mixed copy reached the writer: %v, commits=%d\n%s", err, batch.commits, out)
	}
}

type copyVLANOnlyBatch struct {
	changeset.Service[switches.Mutation]
	misrouted bool
}

func (s *copyVLANOnlyBatch) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	for _, op := range ops {
		if op.Mutation.Resource != "vlan" {
			s.misrouted = true
			return changeset.Preview{}, switches.ErrUnsupported
		}
	}
	return s.Service.PreviewChangeSet(ctx, ops)
}

type copyLLDPReadback switches.LLDPConfig

func (f *copyLLDPReadback) LLDPConfig(context.Context) (switches.LLDPConfig, error) {
	return switches.LLDPConfig(*f), nil
}

func TestCopyRejectsReadOnlyDriftBeforeNativeWrite(t *testing.T) {
	c, _ := openInterfaceAdminFixture(t)
	lldp := copyLLDPReadback{Enabled: true, AdvertisementIntervalSeconds: 60}
	c.device.LLDPRead = &lldp
	c.device.ChangeSet = configCopyInterleavedChangeSet{
		Service: c.device.ChangeSet,
		afterPreview: func(context.Context) error {
			lldp.AdvertisementIntervalSeconds = 120
			return nil
		},
	}
	input := filepath.Join(t.TempDir(), "settings.cfg")
	if err := os.WriteFile(input, []byte("lldp timer 60\n!\nvlan 20\n   name MustNotWrite\nend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := c.execute(t.Context(), []string{"copy", "client:" + input, "running-config", "--apply"})
	if !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("expected a stale readback conflict: %v", err)
	}
	rows, err := c.device.VLAN.VLANs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ID == 20 && row.Name == "lab" {
			return
		}
	}
	t.Fatalf("stale readback allowed a native write: %+v", rows)
}

func TestCompileConfigCopyGroupsLLDPSettings(t *testing.T) {
	ops, checks, issues := compileConfigCopy("no lldp run\nlldp timer 60\nend\n", configCopyScope{lldp: true})
	if len(ops) != 1 || len(checks) != 0 || len(issues) != 0 || ops[0].Mutation.LLDP == nil {
		t.Fatalf("expected one LLDP write: %v, %v, %v", ops, checks, issues)
	}
	intent := ops[0].Mutation.LLDP
	if intent.Enabled == nil || *intent.Enabled || intent.AdvertisementIntervalSeconds == nil ||
		*intent.AdvertisementIntervalSeconds != 60 {
		t.Fatalf("LLDP intent did not include both settings: %+v", intent)
	}
}

func TestCompileConfigCopyRoutesSyslogByNativeScope(t *testing.T) {
	const text = "logging host collector.example add 5140 protocol udp\nend\n"
	ops, checks, issues := compileConfigCopy(text, configCopyScope{})
	if len(ops) != 0 || len(checks) != 1 || len(issues) != 0 {
		t.Fatalf("batch without syslog support: %v, %v, %v", ops, checks, issues)
	}
	ops, checks, issues = compileConfigCopy(text, configCopyScope{syslog: true})
	if len(ops) != 1 || len(checks) != 0 || len(issues) != 0 {
		t.Fatalf("qualified syslog batch: %v, %v, %v", ops, checks, issues)
	}
	want := ops[0].Mutation.Syslog
	if want == nil || want.Host != "collector.example" || want.Port == nil || *want.Port != 5140 {
		t.Fatalf("syslog batch did not carry the requested collector and port: %+v", want)
	}
}

func TestCompileConfigCopySplitsVLANFieldsByNativeScope(t *testing.T) {
	const text = "vlan 20\n   name lab\n   tagged ports 1/0/8\n!\ninterface 1/0/8\n   no shutdown\n!\nlogging host collector.example add 5140 protocol udp\nend\n"
	for _, tc := range []struct {
		name     string
		scope    configCopyScope
		resource string
		checks   int
	}{
		{"syslog only", configCopyScope{syslog: true}, "syslog", 4},
		{"existing VLAN membership only", configCopyScope{writes: switches.CopyVLANMembership}, "vlan", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops, checks, issues := compileConfigCopy(text, tc.scope)
			if len(issues) != 0 || len(ops) != 1 || ops[0].Mutation.Resource != tc.resource || len(checks) != tc.checks {
				t.Fatalf("incorrect copy classification: %v, %v, %v", ops, checks, issues)
			}
			if v := ops[0].Mutation.VLAN; v != nil && (ops[0].Mutation.Action != "update" || v.Name != nil || v.Tagged == nil) {
				t.Fatalf("membership-only batch received extra fields: %+v", ops[0])
			}
		})
	}
}

func TestCommandPreviewsLocalConfigCopy(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(t.TempDir(), "settings.cfg")
	if err := os.WriteFile(input, []byte("vlan 42\n   name Guest\nend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	var out, stderr bytes.Buffer
	args := []string{"command", "--host", target, "copy", "client:" + input, "running-config", "--dry-run"}
	if err := run(t.Context(), args, nil, &out, &stderr); err != nil || !strings.Contains(out.String(), "Line 1 (planned)") {
		t.Fatalf("one-shot configuration preview: %v\n%s\n%s", err, &out, &stderr)
	}
}

func TestShellCopyAcceptsQuotedClientPath(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	input := filepath.Join(folder, "saved config.cfg")
	if err := os.WriteFile(input, []byte("vlan 20\n   name Office\nend\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.CreateTemp(folder, "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if _, err := fmt.Fprintf(stdin, "copy %q running-config --dry-run\n", "client:"+input); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	if err := run(t.Context(), []string{"shell", "connect", target}, stdin, &out, &stderr); err != nil ||
		!strings.Contains(out.String(), "Line 1 (planned)") {
		t.Fatalf("quoted shell copy: %v\n%s\n%s", err, &out, &stderr)
	}
}

func TestCompileConfigCopyRejectsInvalidOrDuplicateVLANChildren(t *testing.T) {
	for _, tc := range []struct {
		file string
		line string
	}{
		{"vlan 20\n   name \"\"\n   name Office\n", "line 2"},
		{"vlan 20\n   tagged ports 1/0/8\n   tagged ports 1/0/7\n", "line 3"},
	} {
		_, _, issues := compileConfigCopy(tc.file, configCopyScope{})
		if len(issues) == 0 || !strings.Contains(issues[0].Error(), tc.line) {
			t.Errorf("compile %q did not report %s: %v", tc.file, tc.line, issues)
		}
	}
}

func TestCompileConfigCopyAccessVLAN(t *testing.T) {
	ops, _, issues := compileConfigCopy("interface 4\n   switchport access vlan 300\nend\n", configCopyScope{access: true})
	want := switches.AccessVLAN{Port: "4", VLAN: 300}
	if len(issues) != 0 || len(ops) != 1 || ops[0].Step != 2 ||
		ops[0].Mutation.AccessVLAN == nil || *ops[0].Mutation.AccessVLAN != want {
		t.Fatalf("expected one typed access VLAN edit at line 2: %v (%v)", ops, issues)
	}
}

func TestCompileConfigCopyRejectsRepeatedAccessVLAN(t *testing.T) {
	_, _, issues := compileConfigCopy("interface 4\n   switchport access vlan 300\n!\ninterface 4\n   switchport access vlan 20\nend\n", configCopyScope{access: true})
	if len(issues) != 1 || !strings.Contains(issues[0].Error(), "line 5:") {
		t.Fatalf("expected a line-specific error for the repeated edit: %v", issues)
	}
}

type copyVLANInventory []switches.VLAN

func (rows copyVLANInventory) VLANs(context.Context) ([]switches.VLAN, error) {
	return rows, nil
}

func TestCopyChecksExistingVLANBeforeProjectedMembershipChanges(t *testing.T) {
	ops, _, issues := compileConfigCopy("interface 4\n   switchport access vlan 300\n!\nvlan 300\nend\n", configCopyScope{access: true, writes: switches.CopyVLAN})
	if len(issues) != 0 {
		t.Fatal(issues)
	}
	c := console{device: &switches.Connection{Services: switches.Services{
		VLAN: copyVLANInventory{{ID: 300, Name: "Guest"}},
	}}}
	plan, err := c.resolveConfigVLANs(t.Context(), ops)
	if err != nil || len(plan) != 2 || plan[0].Step != 4 || plan[0].Mutation.VLAN == nil ||
		plan[0].Mutation.VLAN.Expected == nil || plan[1].Mutation.AccessVLAN == nil {
		t.Fatalf("bare VLAN did not become a native baseline check before the move: %v, %v", plan, err)
	}
}

func TestBareConfigVLANIsCheckedByNativePreview(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := console{out: &out}
	defer c.disconnect()
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	ctx := t.Context()
	if err := c.execute(ctx, []string{"connect", target}); err != nil {
		t.Fatal(err)
	}
	original := c.device.VLAN
	rows, err := original.VLANs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a stale inventory result: VLAN 42 is absent from the native preview.
	c.device.VLAN = copyVLANInventory(append(rows, switches.VLAN{ID: 42, Name: "Stale"}))
	input := filepath.Join(t.TempDir(), "stale.cfg")
	if err := os.WriteFile(input, []byte("vlan 42\n!\nvlan 20\n   name NoWrite\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.execute(ctx, []string{"copy", "client:" + input, "running-config", "--apply"}); err == nil {
		t.Fatal("copy discarded the bare VLAN assertion before native preview")
	}
	rows, err = original.VLANs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Name == "NoWrite" {
			t.Fatal("copy wrote another VLAN despite the invalid bare VLAN assertion")
		}
	}
}

type configCopyInterleavedChangeSet struct {
	changeset.Service[switches.Mutation]
	afterPreview func(context.Context) error
}

func (s configCopyInterleavedChangeSet) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	preview, err := s.Service.PreviewChangeSet(ctx, ops)
	if err == nil && s.afterPreview != nil {
		err = s.afterPreview(ctx)
	}
	return preview, err
}

func (s configCopyInterleavedChangeSet) CommitGuardedChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview, guard func(context.Context) error) (changeset.Result, error) {
	if err := guard(ctx); err != nil {
		return changeset.Result{}, err
	}
	return s.Service.CommitChangeSet(ctx, ops, expected)
}

func TestCopyNoOpApplyRejectsStalePreview(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := console{out: &out}
	defer c.disconnect()
	ctx := t.Context()
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	if err := c.execute(ctx, []string{"connect", target}); err != nil {
		t.Fatal(err)
	}
	c.device.ChangeSet = configCopyInterleavedChangeSet{
		Service: c.device.ChangeSet,
		afterPreview: func(ctx context.Context) error {
			update := switches.Mutation{
				Resource: "vlan", Action: "update",
				VLAN: &switches.VLANIntent{ID: 20, Name: new("ConcurrentEdit")},
			}
			_, err := c.device.Mutate(ctx, update, true)
			if err != nil {
				t.Fatalf("could not change the fixture after preview: %v", err)
			}
			return nil
		},
	}
	input := filepath.Join(t.TempDir(), "no-op.cfg")
	if err := os.WriteFile(input, []byte("vlan 20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.execute(ctx, []string{"copy", "client:" + input, "running-config", "--apply"}); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("copy accepted a stale no-op preview: %v\n%s", err, &out)
	}
}
