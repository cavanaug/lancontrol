package lancli

import (
	"bytes"
	"context"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switchcli"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestStagedBlockRejectsNonStagedCommandStructure(t *testing.T) {
	for _, tc := range []struct {
		name, line string
	}{
		{"grouped words", `"show version"`},
		{"leading blank in verb", `" vlan" 78`},
		{"empty verb", `"" show version`},
		{"control with arguments", `exit unexpected`},
		{"connection control", `quit`},
		{"unknown verb", `unknown command`},
		{"unrelated ipv6 command", `ipv6 route ::/0`},
		{"grouped ipv6 command", `"ipv6 mld" snooping`},
		{"negated grouped ipv6 command", `no ipv6 "mld snooping"`},
		{"vlan mode shortcut", `vlan dot1q enable`},
		{"vlan rename shortcut", `vlan rename 78 Lab`},
		{"cable test in configuration", `test l1 cable base-t interfaces 2 --apply`},
		{"cable test after end", "end\ntest cable interface 2 --apply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := "configure session\n" + tc.line + "\ncommit"
			if _, err := parseSessionBlock([]string{block}, true); err == nil || !strings.Contains(err.Error(), "staged edits and reads") {
				t.Fatalf("expected structural rejection, got %v", err)
			}
		})
	}
}

func TestStagedBlockPreservesQuotedArguments(t *testing.T) {
	block := "configure session\r\n\r\n  vlan 78\r\n  name \"Lab staging\"\r\n  exit\r\n  show vlan brief\r\ncommit\r\n"
	got, err := parseSessionBlock([]string{block}, true)
	want := [][]string{{"configure", "session"}, {"vlan", "78"}, {"name", "Lab staging"}, {"exit"}, {"show", "vlan", "brief"}, {"commit", "--dry-run"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("parseSessionBlock = %q, %v; want %q", got, err, want)
	}
}

func TestStagedBlockRejectsEditAfterLeavingStagedMode(t *testing.T) {
	wired := &draftDomain{entry: "vlan ID"}
	wifi := &draftDomain{entry: "wlan SSID"}
	s := commandSession{wired: wired, wifi: wifi, out: io.Discard}
	block, err := parseSessionBlock([]string{"configure session\nend\nvlan 78\ncommit"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.executeSessionBlock(t.Context(), block, true); err == nil ||
		!strings.Contains(err.Error(), "staged configuration mode") || wired.calls != 0 || wifi.calls != 0 {
		t.Fatalf("edit escaped staged dispatch: wired=%d wireless=%d err=%v", wired.calls, wifi.calls, err)
	}
}

func TestStagedBlockPreviewChecksWiredPlanWithoutWriting(t *testing.T) {
	plan := &blockVLANPlan{vlan: switches.VLAN{ID: 78}}
	conn := &switches.Connection{Session: plan, Services: switches.Services{VLANEdit: plan}}
	wired := switchcli.NewLanConsole(conn, "fixture", nil, io.Discard, nil)
	s := commandSession{wired: wired, out: io.Discard}
	defer s.close()
	block, err := parseSessionBlock([]string{"configure session\nvlan 78\nname \"Lab staging\"\nexit\ncommit"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.executeSessionBlock(t.Context(), block, true); err != nil ||
		plan.checks != 1 || plan.writes != 0 || plan.vlan.Name != "Lab staging" {
		t.Fatalf("preview: checks=%d writes=%d name=%q err=%v", plan.checks, plan.writes, plan.vlan.Name, err)
	}
}

func TestOneShotStagedIPv6MLDReachesWiredCapability(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("LANCONTROL_PASSWORD", "fixture-password")
	server, fixture := easySmartVLANFixture(t, easySmartVLANState{mode: 1}, true)
	for _, line := range []string{"ipv6 mld snooping", "no ipv6 mld snooping"} {
		args := []string{"command", "--host", server, "--username", "admin", "--dry-run", "configure session\n" + line + "\ncommit"}
		var out, stderr bytes.Buffer
		if rc := Run(t.Context(), args, nil, &out, &stderr, "test-version"); rc == 0 || !strings.Contains(stderr.String(), "MLD snooping configuration") {
			t.Errorf("%q: exit %d; stdout %q; stderr %q; want profile capability rejection", line, rc, &out, &stderr)
		}
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.writes != 0 || fixture.logins != 2 || fixture.logouts != 2 {
		t.Fatalf("writes = %d; logins/logouts = %d/%d", fixture.writes, fixture.logins, fixture.logouts)
	}
}

func TestStagedBlockIPv6MLDPreviewAndApply(t *testing.T) {
	for _, line := range []string{"ipv6 mld snooping", "no ipv6 mld snooping"} {
		t.Run(line, func(t *testing.T) {
			wantEnabled := !strings.HasPrefix(line, "no ")
			mld := &blockMLDBackend{enabled: !wantEnabled}
			var out bytes.Buffer
			conn := &switches.Connection{Session: mld, Services: switches.Services{MLDConfigRead: mld, MLDConfigWrite: mld}}
			s := commandSession{wired: switchcli.NewLanConsole(conn, "fixture", nil, &out, nil), out: &out}
			defer s.close()
			text := "configure session\n" + line + "\nshow session-config diffs\ncommit"
			preview, err := parseSessionBlock([]string{text}, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.executeSessionBlock(t.Context(), preview, true); err != nil ||
				mld.checks != 1 || mld.writes != 0 || mld.enabled == wantEnabled ||
				!mld.previewOnly || !strings.Contains(out.String(), "\n+"+line+"\n") {
				t.Fatalf("preview: %+v; err %v; stdout %q", mld, err, &out)
			}
			// The preview keeps its existing draft; commit that same draft.
			if err := s.execute(t.Context(), []string{"commit"}); err != nil || mld.writes != 1 || mld.enabled != wantEnabled {
				t.Fatalf("commit: %+v; err %v", mld, err)
			}
			outside, err := parseSessionBlock([]string{"configure session\nend\n" + line + "\ncommit"}, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.executeSessionBlock(t.Context(), outside, false); err == nil ||
				!strings.Contains(err.Error(), "staged configuration mode") || mld.writes != 1 {
				t.Fatalf("edit escaped staged mode: %+v; err %v", mld, err)
			}
		})
	}
}

type blockMLDBackend struct {
	enabled        bool
	checks, writes int
	previewOnly    bool
}

func (*blockMLDBackend) Identity() switches.Identity { return switches.Identity{Model: "Fixture"} }
func (*blockMLDBackend) Close()                      {}

func (b *blockMLDBackend) MLDConfig(context.Context) (switches.MulticastSnoopingConfig, error) {
	return switches.MulticastSnoopingConfig{Global: switches.MulticastSnoopingGlobal{Enabled: b.enabled}}, nil
}

func (b *blockMLDBackend) UpdateMLD(ctx context.Context, intent switches.MulticastSnoopingIntent, apply bool) (switches.Result, error) {
	if intent.Global == nil || intent.Global.Enabled == nil || intent.Global.Expected == nil || intent.Global.Expected.Enabled != b.enabled {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if apply {
		b.writes++
		b.enabled = *intent.Global.Enabled
	} else {
		b.checks++
		b.previewOnly = shellio.CheckApply(ctx) != nil
	}
	return switches.Result{Changed: true}, nil
}

type blockVLANPlan struct {
	vlan           switches.VLAN
	checks, writes int
}

func (*blockVLANPlan) Identity() switches.Identity { return switches.Identity{Model: "Fixture"} }
func (*blockVLANPlan) Close()                      {}

func (p *blockVLANPlan) StageVLAN(context.Context, int, bool) (switches.VLANPlan, error) {
	return p, nil
}

func (p *blockVLANPlan) Change() switches.Change             { return switches.Change{AfterVLAN: &p.vlan} }
func (p *blockVLANPlan) SetName(name string) error           { p.vlan.Name = name; return nil }
func (*blockVLANPlan) SetMembers(bool, []string) error       { return nil }
func (p *blockVLANPlan) Check(context.Context) error         { p.checks++; return nil }
func (p *blockVLANPlan) Apply(context.Context) (bool, error) { p.writes++; return true, nil }

func TestStagedBlockPreviewChecksWirelessPlanWithoutWriting(t *testing.T) {
	ap := &blockWLANBackend{}
	wifi, err := wificli.NewLanConsole(t.Context(), ap, wificli.Target{Host: "fixture"}, nil, io.Discard, io.Discard, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := commandSession{wifi: wifi, out: io.Discard}
	defer s.close()
	block, err := parseSessionBlock([]string{"configure session\nno wlan \"Lab staging\"\nend\ncommit"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.executeSessionBlock(t.Context(), block, true); err != nil ||
		ap.checks != 1 || ap.writes != 0 || !ap.previewOnly || ap.ssid != "Lab staging" {
		t.Fatalf("preview: checks=%d writes=%d previewOnly=%t SSID=%q err=%v", ap.checks, ap.writes, ap.previewOnly, ap.ssid, err)
	}
}

type blockWLANBackend struct {
	displayOnlyAP
	checks, writes int
	previewOnly    bool
	ssid           string
}

func (*blockWLANBackend) Capabilities(context.Context) (wireless.Capabilities, error) {
	return wireless.Capabilities{WLANs: true, WLANWrite: true}, nil
}

func (*blockWLANBackend) WLANs(context.Context) ([]wireless.WLANState, error) {
	return []wireless.WLANState{{SSID: "Lab staging"}}, nil
}

func (ap *blockWLANBackend) Mutate(ctx context.Context, mutation wireless.Mutation, apply bool) (wireless.Change, error) {
	if apply {
		ap.writes++
	} else {
		ap.checks++
	}
	ap.ssid = mutation.SSID
	ap.previewOnly = shellio.CheckApply(ctx) != nil
	return wireless.Change{Changed: true, Applied: apply}, nil
}
