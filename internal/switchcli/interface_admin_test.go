package switchcli

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestInterfaceAdminConfigureTerminal(t *testing.T) {
	c, out := openInterfaceAdminFixture(t)
	const description = "Fixture port description"
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{
		Port: "1/0/7", Description: new(description),
	}}
	if result, err := c.device.Mutate(t.Context(), request, true); err != nil || !result.Changed {
		t.Fatalf("seed fixture description: %+v, %v", result, err)
	}
	native := &interfaceAdminTestChangeSet{Service: c.device.ChangeSet}
	c.device.ChangeSet = native
	runInterfaceAdminCommands(t, c, "configure terminal", "interface 1/0/7", "no shutdown")
	if native.commits != 0 || c.pending() || strings.Contains(out.String(), "Applied to running") {
		t.Fatalf("no-op committed or reported a change: %d commits, %s", native.commits, out)
	}
	runInterfaceAdminCommands(t, c, "shutdown")
	requireInterfaceAdminState(t, c, "1/0/7", false)
	runInterfaceAdminCommands(t, c, "no shutdown")
	requireInterfaceAdminState(t, c, "1/0/7", true)
	if native.commits != 2 || c.pending() || c.configMode != "config-if" {
		t.Fatalf("terminal did not apply both commands immediately: %d commits, prompt %s", native.commits, c.prompt())
	}
	status, err := c.device.Status.PortStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range status {
		if row.Port == "1/0/7" && (row.Description == nil || *row.Description != description) {
			t.Fatalf("admin edit changed omitted description: %+v", row)
		}
	}
	rows, err := c.device.PortVLAN.PortVLANs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Port == "1/0/7" && row.PVID == 20 && switches.NormalizeAdmission(row.Admission) == "all" {
			return
		}
	}
	t.Fatalf("admin edit changed omitted VLAN settings: %+v", rows)
}

func TestInterfaceAdminConfigureSession(t *testing.T) {
	c, out := openInterfaceAdminFixture(t)
	native := &interfaceAdminTestChangeSet{Service: c.device.ChangeSet}
	c.device.ChangeSet = native
	runInterfaceAdminCommands(t, c, "configure session admin", "interface 1/0/7", "shutdown", "show session-config diffs", "commit --dry-run")
	if !c.pending() || native.commits != 0 || !strings.Contains(out.String(), "- no shutdown\n+ shutdown") {
		t.Fatalf("dry-run did not preserve an unapplied draft and show its diff: %d commits, %s", native.commits, out)
	}
	requireInterfaceAdminState(t, c, "1/0/7", true)
	for _, command := range []string{"interface 1/0/8", "switchport pvid 30", "commit --force"} {
		if err := c.execute(t.Context(), strings.Fields(command)); err == nil || !c.pending() || native.commits != 0 {
			t.Fatalf("%q did not preserve the single admin draft: %v, %d commits", command, err, native.commits)
		}
	}
	runInterfaceAdminCommands(t, c, "commit")
	requireInterfaceAdminState(t, c, "1/0/7", false)
	if native.commits != 1 || c.pending() || !strings.Contains(out.String(), "Committed and verified") {
		t.Fatalf("commit did not verify the staged admin change: %d commits, %s", native.commits, out)
	}
}

func TestInterfaceAdminCancelRestoresSwitchportEditing(t *testing.T) {
	c, _ := openInterfaceAdminFixture(t)
	runInterfaceAdminCommands(t, c, "configure session admin", "interface 1/0/7", "shutdown", "no shutdown")
	if c.pending() {
		t.Fatal("opposite command did not cancel the pending admin edit")
	}
	runInterfaceAdminCommands(t, c, "switchport pvid 30")
	if err := c.execute(t.Context(), []string{"shutdown"}); err == nil || !c.pending() {
		t.Fatalf("shutdown did not preserve an existing switchport draft: %v", err)
	}
	requireInterfaceAdminState(t, c, "1/0/7", true)
}

func TestInterfaceAdminPreservesNativeBaseline(t *testing.T) {
	c, _ := openInterfaceAdminFixture(t)
	runInterfaceAdminCommands(t, c, "configure session admin", "interface 1/0/7", "shutdown")
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/7", PVID: new(30)}}
	if result, err := c.device.Mutate(t.Context(), request, true); err != nil || !result.Changed {
		t.Fatalf("advance fixture state: %+v, %v", result, err)
	}
	runInterfaceAdminCommands(t, c, "shutdown", "commit --dry-run")
	if err := c.execute(t.Context(), []string{"commit"}); !errors.Is(err, switches.ErrConflict) || !c.pending() {
		t.Fatalf("stale baseline was not rejected before writing: %v, pending=%t", err, c.pending())
	}
	requireInterfaceAdminState(t, c, "1/0/7", true)
}

func TestInterfaceAdminRejectsProtectedAndUnsupportedWrites(t *testing.T) {
	for _, tc := range []struct {
		name string
		port string
		edit func(*switches.Connection)
		want error
	}{
		{name: "protected", port: "1/0/6", want: switches.ErrConflict},
		{name: "no native batch writer", port: "1/0/7", edit: func(c *switches.Connection) { c.ChangeSet = nil }, want: switches.ErrUnsupported},
		{name: "native batch cannot change admin state", port: "1/0/7", edit: func(c *switches.Connection) {
			c.ChangeSet = &interfaceAdminTestChangeSet{Service: c.ChangeSet, previewErr: switches.ErrUnsupported}
		}, want: switches.ErrUnsupported},
		{name: "write capability probe failed", port: "1/0/7", edit: func(c *switches.Connection) {
			c.WriteCapabilityError = switches.ErrSessionExpired
		}, want: switches.ErrSessionExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := openInterfaceAdminFixture(t)
			if tc.edit != nil {
				tc.edit(c.device)
			}
			runInterfaceAdminCommands(t, c, "configure terminal", "interface "+tc.port)
			err := c.execute(t.Context(), []string{"shutdown"})
			if !errors.Is(err, tc.want) || c.pending() {
				t.Fatalf("shutdown = %v, want %v, pending=%t", err, tc.want, c.pending())
			}
			requireInterfaceAdminState(t, c, tc.port, true)
		})
	}
}

func TestInterfaceAdminRequiresVerifiedReadback(t *testing.T) {
	c, out := openInterfaceAdminFixture(t)
	native := &interfaceAdminTestChangeSet{Service: c.device.ChangeSet, unverified: true}
	c.device.ChangeSet = native
	runInterfaceAdminCommands(t, c, "configure session admin", "interface 1/0/7", "shutdown")
	err := c.execute(t.Context(), []string{"commit"})
	if !errors.Is(err, switches.ErrApplyUncertain) || c.pending() || c.configuring ||
		native.commits != 1 || strings.Contains(out.String(), "Committed and verified") {
		t.Fatalf("unverified commit = %v, commits=%d, prompt=%s, output=%s", err, native.commits, c.prompt(), out)
	}
}

type interfaceAdminTestChangeSet struct {
	changeset.Service[switches.Mutation]
	commits         int
	attemptedWrites int
	previewErr      error
	unverified      bool
}

func (s *interfaceAdminTestChangeSet) PreviewChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation]) (changeset.Preview, error) {
	if s.previewErr != nil {
		return changeset.Preview{}, s.previewErr
	}
	return s.Service.PreviewChangeSet(ctx, ops)
}

func (s *interfaceAdminTestChangeSet) CommitChangeSet(ctx context.Context, ops []changeset.Operation[switches.Mutation], expected *changeset.Preview) (changeset.Result, error) {
	s.commits++
	result, err := s.Service.CommitChangeSet(ctx, ops, expected)
	if result.Attempted {
		s.attemptedWrites++
	}
	if err == nil && s.unverified {
		result.Steps[0].Status = "acknowledged"
	}
	return result, err
}

func openInterfaceAdminFixture(t *testing.T) (*console, *bytes.Buffer) {
	t.Helper()
	dir, err := filepath.Abs("../drivers/switching/tplinkjetstream/testdata/sg2008")
	if err != nil {
		t.Fatal(err)
	}
	out := new(bytes.Buffer)
	c := &console{out: out}
	t.Cleanup(c.disconnect)
	target := (&url.URL{Scheme: "jetstream-fixture", Path: dir}).String()
	runInterfaceAdminCommands(t, c, "connect "+target)
	return c, out
}

func runInterfaceAdminCommands(t *testing.T, c *console, commands ...string) {
	t.Helper()
	for _, command := range commands {
		if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
}

func requireInterfaceAdminState(t *testing.T, c *console, port string, enabled bool) {
	t.Helper()
	rows, err := c.device.Status.PortStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Port == port && row.Enabled != nil && *row.Enabled == enabled {
			return
		}
	}
	t.Fatalf("running port %s does not have enabled=%t: %+v", port, enabled, rows)
}
