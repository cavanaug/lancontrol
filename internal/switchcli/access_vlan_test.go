package switchcli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type accessVLANCLIFixture struct {
	current switches.AccessVLAN
	writes  int
}

func (f *accessVLANCLIFixture) AccessVLANs(context.Context) ([]switches.AccessVLAN, error) {
	return []switches.AccessVLAN{f.current}, nil
}

func (f *accessVLANCLIFixture) PreviewChangeSet(_ context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if len(ops) != 1 || ops[0].Mutation.AccessVLAN == nil || ops[0].Mutation.AccessVLAN.Port != f.current.Port {
		return changeset.Preview{}, switches.ErrInvalidRequest
	}
	desired := *ops[0].Mutation.AccessVLAN
	status := "planned"
	if f.current == desired {
		status = "unchanged"
	}
	return changeset.Preview{Baseline: f.current, Steps: []changeset.Step{
		{Step: ops[0].Step, Status: status, Before: f.current, After: desired},
	}}, nil
}

func (f *accessVLANCLIFixture) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	return f.CommitGuardedChangeSet(ctx, ops, expected, nil)
}

func (f *accessVLANCLIFixture) CommitGuardedChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview, guard func(context.Context) error) (changeset.Result, error) {
	if expected == nil || expected.Baseline != f.current {
		return changeset.Result{}, switches.ErrConflict
	}
	preview, err := f.PreviewChangeSet(ctx, ops)
	if err != nil {
		return changeset.Result{}, err
	}
	if guard != nil {
		if err := guard(ctx); err != nil {
			return changeset.Result{}, err
		}
	}
	result := changeset.Result{Steps: preview.Steps}
	if result.Steps[0].Status == "planned" {
		f.current = *ops[0].Mutation.AccessVLAN
		f.writes++
		result.Attempted = true
		result.Steps[0].Status = "verified"
	}
	return result, nil
}

func TestCopyAccessVLANExportAndRestore(t *testing.T) {
	want := switches.AccessVLAN{Port: "4", VLAN: 300}
	f := &accessVLANCLIFixture{current: want}
	var out bytes.Buffer
	c := console{out: &out, device: &switches.Connection{
		Session: testReadOnlySwitch{},
		Services: switches.Services{
			AccessVLANRead: f, AccessVLANChangeSet: f,
			Inventory: &runningConfigFixture{inventory: switches.Inventory{
				VLANs: []switches.VLAN{{ID: 20, Name: "Office"}, {ID: 300, Name: "Guest"}},
				Interfaces: []switches.Interface{
					{Port: "4", Description: new("Fixture port"), Enabled: new(false)},
				},
			}},
			LLDPRead: &runningConfigFixture{},
		},
	}}
	ctx := t.Context()
	if err := c.execute(ctx, []string{"show", "running-config"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "interface 4\n   description Fixture port\n   shutdown\n   switchport access vlan 300\n") {
		t.Fatalf("missing access VLAN in export:\n%s", &out)
	}
	path := filepath.Join(t.TempDir(), "access.cfg")
	if err := os.WriteFile(path, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f.current.VLAN = 20
	args := []string{"copy", "client:" + path, "running-config", "--dry-run"}
	if err := c.execute(ctx, args); err != nil || f.current.VLAN != 20 || f.writes != 0 {
		t.Fatalf("preview changed the baseline: %v, state=%+v, writes=%d", err, f.current, f.writes)
	}
	args[3] = "--apply"
	if err := c.execute(ctx, args); err != nil || f.current != want || f.writes != 1 {
		t.Fatalf("restore failed: %v, state=%+v, writes=%d", err, f.current, f.writes)
	}
	if err := c.execute(ctx, args); err != nil || f.writes != 1 {
		t.Fatalf("second apply sent another write: %v, writes=%d", err, f.writes)
	}
}

func TestConfigureSessionStagesAccessVLAN(t *testing.T) {
	c, out := openInterfaceAdminFixture(t)
	f := &accessVLANCLIFixture{current: switches.AccessVLAN{Port: "1/0/7", VLAN: 20}}
	c.device.AccessVLANChangeSet = f
	runInterfaceAdminCommands(t, c, "configure session vlan-change", "interface 1/0/7", "switchport access vlan 30", "commit --dry-run")
	if !c.pending() || f.writes != 0 || !strings.Contains(out.String(), "+ switchport access vlan 30") {
		t.Fatalf("access VLAN was not staged and previewed:\n%s", out)
	}
	runInterfaceAdminCommands(t, c, "commit")
	if c.pending() || f.current.VLAN != 30 || f.writes != 1 {
		t.Fatalf("access VLAN commit failed: %+v, writes=%d", f.current, f.writes)
	}
}

func TestTypedAccessVLANMove(t *testing.T) {
	route, id, err := findAPIRoute("patch", "/interfaces/l1/vlan")
	if err != nil {
		t.Fatal(err)
	}
	request, err := readAPIMutation(route, id, apiOptions{data: `{"vlan_id":20}`}, nil)
	if err != nil || request.AccessVLAN == nil || *request.AccessVLAN != (switches.AccessVLAN{Port: "l1", VLAN: 20}) {
		t.Fatalf("request = %+v, %v", request, err)
	}
	for _, body := range []string{`{"pvid":20}`, `{"vlan_id":20,"port":"l2"}`, `{"vlan_id":20,"force":true}`} {
		if _, err := readAPIMutation(route, id, apiOptions{data: body}, nil); err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
	f := &accessVLANCLIFixture{current: switches.AccessVLAN{Port: "l1", VLAN: 1}}
	conn := &switches.Connection{Services: switches.Services{AccessVLANChangeSet: f}}
	client := switchclient.BindConnection(conn)
	preview, err := client.Plan(t.Context(), request)
	if err != nil || !preview.Changed || preview.Before != f.current || preview.After != *request.AccessVLAN || f.writes != 0 {
		t.Fatalf("preview = %+v, %v; writes = %d", preview, err, f.writes)
	}
	applied, err := client.Apply(t.Context(), request)
	if err != nil || !applied.Changed || applied.After != *request.AccessVLAN || f.writes != 1 {
		t.Fatalf("apply = %+v, %v; writes = %d", applied, err, f.writes)
	}
	conn.AccessVLANChangeSet = nil
	if _, err := client.Plan(t.Context(), request); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("missing writer: %v", err)
	}
}
