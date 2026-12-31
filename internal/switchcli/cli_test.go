package switchcli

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
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/version"
)

func run(ctx context.Context, args []string, in *os.File, out, errOut io.Writer) error {
	return runWithVersion(ctx, args, in, out, errOut, version.Current())
}

type testReadOnlySwitch struct{}

func (testReadOnlySwitch) Identity() switches.Identity {
	return switches.Identity{Brand: "Test", Model: "READ-ONLY", Hardware: "1", Firmware: "2"}
}

func (testReadOnlySwitch) Close() {}

func (testReadOnlySwitch) VLANs(context.Context) ([]switches.VLAN, error) {
	return []switches.VLAN{{ID: 42, Name: "Fixture"}}, nil
}

type testCounterSwitch struct{ testReadOnlySwitch }

func (testCounterSwitch) PortCounters(context.Context) ([]switches.PortCounters, error) {
	return []switches.PortCounters{{
		Port: "port3", RXGood: 5, RXBad: 2,
		Traffic: &switches.TrafficCounters{
			In:  switches.TrafficDirection{HCOctets: new(uint64(4294967303)), Errors: new(uint32(2))},
			Out: switches.TrafficDirection{Octets: new(uint32(80)), Discards: new(uint32(0))},
		},
	}}, nil
}

func TestCounterCommandsExposeQualifiedTraffic(t *testing.T) {
	var out bytes.Buffer
	driver := testCounterSwitch{}
	c := console{out: &out, device: &switches.Connection{Session: driver,
		Services: switches.Services{Counters: driver, TrafficCounters: driver, CounterDiscards: true}}}
	for _, tc := range []struct{ command, text string }{
		{"show interfaces counters", "4294967303"},
		{"show interfaces counters errors", "port3 2 -"},
		{"show interfaces counters discards", "port3 - 0"},
	} {
		out.Reset()
		if err := c.execute(t.Context(), strings.Fields(tc.command)); err != nil {
			t.Errorf("%s: %v", tc.command, err)
		}
		if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), tc.text) {
			t.Errorf("%s omitted %q: %s", tc.command, tc.text, &out)
		}
	}
}

type testLegacyCounterSwitch struct{ testReadOnlySwitch }

func (testLegacyCounterSwitch) PortCounters(context.Context) ([]switches.PortCounters, error) {
	return []switches.PortCounters{{Port: "port3", RXBad: 17, TXBad: 2}}, nil
}

func TestCounterErrorsShowsLegacyBadPacketsWithoutClaimingDiscards(t *testing.T) {
	var out bytes.Buffer
	driver := testLegacyCounterSwitch{}
	c := console{out: &out, device: &switches.Connection{Session: driver, Services: switches.Services{Counters: driver}}}
	if err := c.execute(t.Context(), strings.Fields("show interfaces counters errors")); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(strings.Fields(out.String()), " "); got != "Port RX bad packets TX bad packets port3 17 2" {
		t.Fatalf("legacy error display = %q", got)
	}
	if err := c.execute(t.Context(), strings.Fields("show interfaces counters discards")); err == nil {
		t.Fatal("legacy packet totals enabled discard reporting")
	}
}

func TestShowVLANLeavesMissingNameBlank(t *testing.T) {
	var out bytes.Buffer
	err := showVLANs(&out, []switches.VLAN{
		{ID: 3, Name: "Guest	network"},
		{ID: 1, Name: "Fixture", Tagged: []string{"lan1", "lan10"}, Untagged: []string{"lan2", "lan1"}},
		{ID: 2, Tagged: []string{"lan2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out.String(), "\n")
	if strings.Join(strings.Fields(lines[0]), " ") != "VLAN Name Status Ports" ||
		strings.Join(strings.Fields(lines[1]), " ") != "1 Fixture - lan1, lan2, lan10" ||
		strings.Join(strings.Fields(lines[2]), " ") != "2 - lan2" ||
		strings.Join(strings.Fields(lines[3]), " ") != "3 Guest"+string(rune(92))+"tnetwork -" {
		t.Fatalf("unexpected VLAN table:\n%s", &out)
	}
}

func TestVersionExitsWithoutStdin(t *testing.T) {
	var out, stderr bytes.Buffer
	err := run(context.Background(), []string{"--version"}, nil, &out, &stderr)
	if err != nil || out.String() != "lanctl "+version.Current()+"\n" || stderr.Len() != 0 {
		t.Fatalf("--version: stdout %q, stderr %q, error %v", out.String(), stderr.String(), err)
	}
}

func TestOutputModeIsValidatedBeforeConnecting(t *testing.T) {
	for _, args := range [][]string{
		{"shell", "--output", "bogus", "connect", "bad://fixture"},
		{"command", "--host", "bad://fixture", "show", "vlan", "--output", "bogus"},
	} {
		var out, stderr bytes.Buffer
		err := run(t.Context(), args, nil, &out, &stderr)
		if err == nil || !strings.Contains(err.Error(), "invalid output mode") {
			t.Fatalf("%v: %v; stderr %q", args, err, &stderr)
		}
	}
}

func TestDefaultAndExplicitShell(t *testing.T) {
	for _, args := range [][]string{nil, {"shell"}, {"shell", "--editing-mode", "vi"}} {
		in, err := os.CreateTemp(t.TempDir(), "stdin")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.WriteString("help\nexit\n"); err != nil {
			in.Close()
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			in.Close()
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		err = run(context.Background(), args, in, &out, &stderr)
		in.Close()
		if err != nil || !strings.Contains(out.String(), "connect HOST [USERNAME]") || strings.Contains(out.String(), "lanctl#") {
			t.Fatalf("%v did not start the shell: output %q, stderr %q, error %v", args, out.String(), stderr.String(), err)
		}
	}
}

func TestAutoDetectedOpenWrtIgnoresWebUsername(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses an executable shell fixture")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `<a href="/cgi-bin/luci/">LuCI - Lua Configuration Interface</a>`)
	}))
	defer server.Close()
	dir := t.TempDir()
	capture := filepath.Join(dir, "username")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("LANCONTROL_USERNAME", "web-admin")
	t.Setenv("FIXTURE_SSH_USER", capture)
	const ssh = `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = -l ]; then
    printf '%s' "$2" > "$FIXTURE_SSH_USER"
    exit 1
  fi
  shift
done
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(ssh), 0700); err != nil {
		t.Fatal(err)
	}
	target := strings.TrimPrefix(server.URL, "http://")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{target}, "root"},
		{[]string{target, "another-user"}, "another-user"},
	} {
		c := console{}
		if err := c.openDevice(t.Context(), tc.args); err == nil {
			t.Fatal("SSH fixture should end the connection after capturing the login")
		}
		got, err := os.ReadFile(capture)
		if err != nil || string(got) != tc.want {
			t.Errorf("SSH login name = %q, want %q (%v)", got, tc.want, err)
		}
	}
}

func TestConsolePromptShowsTargetAndMode(t *testing.T) {
	c := console{}
	if got := c.prompt(); got != "lanctl# " {
		t.Fatalf("disconnected prompt = %q", got)
	}
	c.device = &switches.Connection{Session: testReadOnlySwitch{}}
	c.promptHost = promptHost("https://rack-switch:8443")
	if got := c.prompt(); got != "READ-ONLY:rack-switch:8443# " {
		t.Fatalf("password-only prompt = %q", got)
	}
	c.promptHost = promptHost("2001:db8::10")
	c.promptUser = "admin"
	c.configuring, c.configMode = true, "config-vlan"
	if got := c.prompt(); got != "READ-ONLY:admin@[2001:db8::10](config-vlan)# " {
		t.Fatalf("configuration prompt = %q", got)
	}
	c.disconnect()
	if got := c.prompt(); got != "lanctl# " {
		t.Fatalf("prompt after disconnect = %q", got)
	}
}

type closingSwitch struct {
	testReadOnlySwitch
	closes int
}

func (d *closingSwitch) Close() { d.closes++ }

func TestConsoleConnectReplacesSessionAfterPendingChangesAreResolved(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	old := &closingSwitch{}
	var out bytes.Buffer
	c := console{
		out: &out, device: &switches.Connection{Session: old},
		promptHost: "first", promptUser: "admin",
		configuring: true, configSession: "first",
		plan: &testStagedVLAN{}, stagedTarget: "vlan 42",
		credentials: func(bool) (string, string, error) { return "", "", nil },
	}
	defer c.disconnect()
	if err := c.execute(t.Context(), []string{"connect", target}); err == nil ||
		!strings.Contains(err.Error(), "disconnect") || old.closes != 0 || !c.pending() {
		t.Fatalf("connect with pending edits: %v (closed %d times)", err, old.closes)
	}
	if err := c.execute(t.Context(), []string{"disconnect"}); err == nil || old.closes != 0 || !c.pending() {
		t.Fatalf("disconnect with pending edits: %v (closed %d times)", err, old.closes)
	}
	if err := c.execute(t.Context(), []string{"abort"}); err != nil {
		t.Fatal(err)
	}
	c.configuring, c.configSession = true, "empty"
	if err := c.execute(t.Context(), []string{"connect", target}); err != nil {
		t.Fatal(err)
	}
	if old.closes != 1 || c.device.Identity().Model != "SG2008" || c.configuring ||
		c.configSession != "" || c.credentials != nil || c.promptUser != "" {
		t.Fatalf("replacement did not reset the old session: model=%q, closes=%d, prompt=%q",
			c.device.Identity().Model, old.closes, c.prompt())
	}
	missing := (&url.URL{Scheme: "jetstream-fixture", Path: filepath.Join(t.TempDir(), "missing")}).String()
	if err := c.execute(t.Context(), []string{"connect", missing}); err == nil || c.device != nil ||
		c.prompt() != "lanctl# " {
		t.Fatalf("failed replacement left an active session: %v (prompt %q)", err, c.prompt())
	}
}

type testStagedVLAN struct {
	stages, checks, applies int
}

func (*testStagedVLAN) Change() switches.Change {
	return switches.Change{AfterVLAN: &switches.VLAN{ID: 42, Name: "Fixture"}}
}

func (p *testStagedVLAN) Check(context.Context) error {
	p.checks++
	return nil
}

func (p *testStagedVLAN) Apply(context.Context) (bool, error) {
	p.applies++
	return true, nil
}

func (p *testStagedVLAN) StageVLAN(context.Context, int, bool) (switches.VLANPlan, error) {
	p.stages++
	return p, nil
}

func (*testStagedVLAN) SetName(string) error            { return nil }
func (*testStagedVLAN) SetMembers(bool, []string) error { return nil }

func TestShellCommitOnlyPreviewsWithDryRun(t *testing.T) {
	plan := &testStagedVLAN{}
	var out bytes.Buffer
	c := console{out: &out, plan: plan, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{VLANEdit: plan},
	}}
	ctx := context.Background()
	if err := c.execute(ctx, []string{"commit", "--dry-run"}); err != nil || plan.checks != 1 || plan.applies != 0 || !c.pending() {
		t.Fatalf("dry run: checks %d, writes %d, pending %t, error %v", plan.checks, plan.applies, c.pending(), err)
	}
	if err := c.execute(ctx, []string{"commit"}); err != nil || plan.applies != 1 || c.pending() {
		t.Fatalf("commit: writes %d, pending %t, error %v", plan.applies, c.pending(), err)
	}
}

func TestPreviewOnlyBlocksWiredPlanApply(t *testing.T) {
	plan := &testStagedVLAN{}
	c := console{}
	ctx := shellio.WithPreviewOnly(t.Context())
	attempted, err := c.applyConfigurationPlan(ctx, plan)
	if attempted || err == nil || !strings.Contains(err.Error(), "preview-only") || plan.applies != 0 {
		t.Fatalf("preview-only boundary: attempted=%t writes=%d error=%v", attempted, plan.applies, err)
	}
}

func TestEOSSessionStagesAndCommitsFromConfigurationMode(t *testing.T) {
	plan := &testStagedVLAN{}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{}, Services: switches.Services{VLANEdit: plan},
	}}
	ctx := context.Background()
	for _, command := range []string{
		"configure session lab",
		"vlan 42",
		"name Fixture",
		"exit",
		"end",
		"configure session lab",
		"vlan 42",
		"exit",
		"show session-config diffs",
		"commit --dry-run",
	} {
		if err := c.execute(ctx, strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	if !c.configuring || !c.pending() || plan.stages != 1 || plan.checks != 1 || plan.applies != 0 {
		t.Fatalf("preview changed the session: configuring=%t, pending=%t, plan=%+v", c.configuring, c.pending(), plan)
	}
	if !strings.Contains(out.String(), "+vlan 42") {
		t.Fatalf("diff omitted VLAN 42: %q", &out)
	}
	if err := c.execute(ctx, []string{"commit"}); err != nil || c.configuring || c.pending() || plan.applies != 1 {
		t.Fatalf("commit: configuring=%t, pending=%t, applies=%d, error=%v", c.configuring, c.pending(), plan.applies, err)
	}
}

func TestShellRejectsUntaggedPortsCommand(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	for _, mode := range []string{"configure session", "configure terminal"} {
		t.Run(mode, func(t *testing.T) {
			var out bytes.Buffer
			c := console{out: &out}
			defer c.disconnect()
			for _, command := range []string{"connect " + target, mode, "vlan 30"} {
				if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
					t.Fatalf("%s: %v", command, err)
				}
			}
			err := c.execute(t.Context(), strings.Fields("untagged ports 1/0/7,1/0/8"))
			if err == nil || !strings.HasPrefix(err.Error(), "unknown command") || c.pending() {
				t.Errorf("expected an unknown command with no pending edit; got %v", err)
			}
			for _, command := range c.completionCommands() {
				if strings.HasPrefix(command, "untagged ports") {
					t.Errorf("completion still offers %q", command)
				}
			}
		})
	}
}

func TestConfigureTerminalAppliesEachCommandToRunningState(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c := console{out: &out}
	defer c.disconnect()
	ctx := t.Context()
	execute := func(command string) {
		t.Helper()
		if err := c.execute(ctx, strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	vlanName := func(id int) string {
		t.Helper()
		rows, err := c.device.VLAN.VLANs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID == id {
				return row.Name
			}
		}
		return ""
	}
	execute("connect " + (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String())
	execute("configure terminal")
	execute("vlan 42")
	if got := vlanName(42); got != "VLAN0042" {
		t.Fatalf("vlan 42 did not create the running VLAN immediately: %q", got)
	}
	for _, name := range []string{"lab", "guest"} {
		execute("name " + name)
		if got := vlanName(42); got != name || c.pending() {
			t.Fatalf("name %s: running name %q, pending %t", name, got, c.pending())
		}
	}
	execute("exit")
	if !c.configuring || c.configMode != "" {
		t.Fatalf("exit should return from VLAN mode to global configuration: %q", c.prompt())
	}
	execute("no vlan 42")
	if got := vlanName(42); got != "" {
		t.Fatalf("no vlan did not delete the running VLAN immediately: %q", got)
	}
	if err := c.execute(ctx, strings.Fields("no vlan 20")); !errors.Is(err, switches.ErrConflict) ||
		vlanName(20) == "" || c.pending() {
		t.Fatalf("protected VLAN deletion: %v, running name %q, pending %t", err, vlanName(20), c.pending())
	}
	execute("interface 1/0/7")
	for _, pvid := range []int{30, 20} {
		execute(fmt.Sprintf("switchport pvid %d", pvid))
		rows, err := c.device.PortVLAN.PortVLANs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(rows, func(row switches.PortVLAN) bool {
			return row.Port == "1/0/7" && row.PVID == pvid
		}) {
			t.Fatalf("running configuration has no port 1/0/7 with PVID %d: %v", pvid, rows)
		}
	}
	execute("exit")
	execute("vlan 30")
	execute("end")
	if got := vlanName(30); got != "test" || c.configuring || c.pending() {
		t.Fatalf("entering and leaving an existing VLAN changed it: %q, prompt %q", got, c.prompt())
	}
}

func TestConfigureTerminalAppliesFromShellInputWithoutCommit(t *testing.T) {
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	fixture := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	in, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.WriteString("configure terminal\nvlan 30\nname LabLive\nshow vlan\nend\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	err = run(t.Context(), []string{"shell", "connect", fixture}, in, &out, &stderr)
	if err != nil || !strings.Contains(out.String(), "LabLive") {
		t.Fatalf("shell did not read back live configuration before end: %v\n%s\n%s", err, &out, &stderr)
	}
}

func TestConsoleUsesOnlyDriverCapabilities(t *testing.T) {
	ctx := context.Background()
	var out bytes.Buffer
	driver := testReadOnlySwitch{}
	c := console{
		out: &out,
		device: &switches.Connection{
			Session:  driver,
			Family:   "test",
			Services: switches.Services{VLAN: driver},
		},
	}
	for _, tc := range []struct {
		command    string
		want, omit []string
	}{
		{"?", []string{"Ports & VLANs", "show vlan", "show capabilities all"}, []string{"show interfaces counters", "Topology", "Availability"}},
		{"show capabilities", []string{"Ports & VLANs", "show vlan", "show capabilities all", "READ-ONLY"}, []string{"show interfaces counters", "Topology", "Availability"}},
		{"show capabilities all", []string{
			"Ports & VLANs", "Topology", "show vlan", "show interfaces counters", "Availability", "Unknown", "READ-ONLY",
			"Configure VLANs", "Enable/disable RSTP", "Enable/disable BPDU passthrough", "Preview management IPv4 changes",
		}, []string{"Unavailable", "Not-Implemented", "configuration edits", "disablement"}},
		{"show vlan brief", []string{"Fixture"}, nil},
	} {
		t.Run(tc.command, func(t *testing.T) {
			out.Reset()
			if err := c.execute(ctx, strings.Fields(tc.command)); err != nil {
				t.Fatal(err)
			}
			for _, text := range tc.want {
				if !strings.Contains(out.String(), text) {
					t.Errorf("output omitted %q:\n%s", text, &out)
				}
			}
			for _, text := range tc.omit {
				if strings.Contains(out.String(), text) {
					t.Errorf("output unexpectedly included %q:\n%s", text, &out)
				}
			}
			if tc.command == "show capabilities all" {
				column := -1
				for line := range strings.SplitSeq(out.String(), "\n") {
					if index := strings.Index(line, "Availability"); index >= 0 {
						if column >= 0 && index != column {
							t.Errorf("availability heading at column %d, expected %d: %q", index, column, line)
						}
						column = index
					}
				}
			}
		})
	}
	for _, command := range []string{"show interfaces counters", "configure terminal", "export config", "write memory"} {
		err := c.execute(ctx, strings.Fields(command))
		if err == nil || !strings.Contains(err.Error(), "not implemented") || !strings.Contains(err.Error(), "READ-ONLY") {
			t.Fatalf("%q: expected profile-aware unsupported error, got %v", command, err)
		}
	}
}

type testNativeBackup []byte

func (b testNativeBackup) NativeBackup(context.Context) ([]byte, error) {
	return b, nil
}

func TestOfflineBackupInspectorIsNotPublic(t *testing.T) {
	var out, stderr bytes.Buffer
	if err := run(t.Context(), []string{"--help"}, nil, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String()+stderr.String(), "show config --model") {
		t.Fatalf("top-level help still advertises the offline backup inspector:\n%s%s", &out, &stderr)
	}
	out.Reset()
	stderr.Reset()
	args := []string{"show", "config", "--model", "TEG-3284WS", "--file", "unused"}
	if err := run(t.Context(), args, nil, &out, &stderr); err == nil ||
		!strings.Contains(err.Error(), "unknown subcommand") || out.Len() != 0 {
		t.Fatalf("offline backup command should be rejected before opening a file: %v, output %q", err, &out)
	}
}

func TestNativeExportPreservesBytesAndRefusesToOverwrite(t *testing.T) {
	ctx := context.Background()
	data := testNativeBackup{0, 1, 255, 10}
	var out bytes.Buffer
	c := console{
		out: &out,
		device: &switches.Connection{
			Session:  testReadOnlySwitch{},
			Services: switches.Services{Backup: data},
		},
	}
	path := filepath.Join(t.TempDir(), "export.bin")
	args := []string{"export", "config", path}
	if err := c.execute(ctx, args); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(saved, data) {
		t.Fatalf("backup content was not preserved: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("backup file permissions = %v (%v), want 0600", info, err)
	}
	if !strings.Contains(out.String(), "Exported 4 bytes") {
		t.Fatal("missing export confirmation")
	}
	if err := c.execute(ctx, args); err == nil {
		t.Fatal("export overwrote an existing file")
	}
	// A failed backup must not leave any destination or partial file behind.
	failPath := filepath.Join(filepath.Dir(path), "failed.bin")
	cFail := console{
		out: &out,
		device: &switches.Connection{
			Session:  testReadOnlySwitch{},
			Services: switches.Services{Backup: failingBackup{err: errors.New("incomplete download")}},
		},
	}
	if err := cFail.execute(ctx, []string{"export", "config", failPath}); err == nil {
		t.Fatal("expected failing backup export to return an error")
	}
	if _, err := os.Stat(failPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed backup left file behind: %v", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0777); err != nil {
		t.Fatal(err)
	}
	if err := c.execute(ctx, []string{"export", "config", filepath.Join(filepath.Dir(path), "shared.bin")}); err == nil {
		t.Fatal("export into a shared writable directory succeeded")
	}
}

type failingBackup struct{ err error }

func (f failingBackup) NativeBackup(context.Context) ([]byte, error) { return nil, f.err }

func TestConnectRejectsPasswordArgument(t *testing.T) {
	var out bytes.Buffer
	args := []string{"connect", "192.0.2.1", "admin", "not-a-cli-argument"}
	err := run(context.Background(), args, os.Stdin, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "usage:") ||
		strings.Contains(err.Error()+out.String(), "not-a-cli-argument") {
		t.Fatalf("expected sanitized connect usage error, got %v and %q", err, out.String())
	}
}

func TestBatchCommandFailureDoesNotSucceedOrPrintToStdout(t *testing.T) {
	input, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer writer.Close()
	if _, err := writer.WriteString("show version\n"); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	var out, errOut bytes.Buffer
	err = run(context.Background(), nil, input, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "no switch connected") || out.Len() != 0 {
		t.Fatalf("expected batch failure with no stdout, got %v and %q", err, out.String())
	}
}
