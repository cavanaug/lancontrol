package switchcli

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type descriptionSessionFixture struct {
	testPortDescriptions
	writes int
}

func (*descriptionSessionFixture) PortVLANs(context.Context) ([]switches.PortVLAN, error) {
	return []switches.PortVLAN{{Port: "8", PVID: 1}}, nil
}

func (f *descriptionSessionFixture) Mutate(_ context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	intent := request.Interface
	if intent.Port != "8" || intent.Description == nil || *intent.Description != "uplink Core" ||
		intent.ExpectedDescription == nil || *intent.ExpectedDescription != "Old" {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if !intent.Force {
		return switches.Result{}, switches.ErrConflict
	}
	if apply {
		f.writes++
	}
	return switches.Result{Changed: true}, nil
}

func TestDescriptionPreviewDoesNotCarryForceIntoCommit(t *testing.T) {
	f := &descriptionSessionFixture{testPortDescriptions: testPortDescriptions{
		{Port: "8", LinkUp: new(true), Description: new("Old")},
	}}
	var out bytes.Buffer
	conn := &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		Status: f, PortVLAN: f, InterfaceWrite: f, PortDescriptionForce: true,
	}}
	conn.BindStagedEdits()
	c := console{out: &out, device: conn}
	execute := func(command string) error { return c.execute(t.Context(), strings.Fields(command)) }
	for _, command := range []string{
		"configure session label", "interface 8", "description uplink Core", "exit", "commit --dry-run --force",
	} {
		if err := execute(command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	if f.writes != 0 || !strings.Contains(out.String(), "+ description uplink Core") ||
		!strings.Contains(out.String(), "management uplink") || strings.Contains(out.String(), "may interrupt traffic") {
		t.Fatalf("unexpected forced preview (writes=%d):\n%s", f.writes, &out)
	}
	if err := execute("commit"); !errors.Is(err, switches.ErrConflict) || f.writes != 0 {
		t.Fatalf("preview authorized plain commit: error=%v, writes=%d", err, f.writes)
	}
	if err := execute("commit --force"); err != nil || f.writes != 1 || c.pending() {
		t.Fatalf("forced commit: error=%v, writes=%d, pending=%t", err, f.writes, c.pending())
	}
}

type logicalDescriptionSessionFixture struct {
	descriptionSessionFixture
	description string
}

func (f *logicalDescriptionSessionFixture) LogicalPortDescription(_ context.Context, port string) (switches.LogicalDescription, error) {
	if port != "t8" {
		return switches.LogicalDescription{}, switches.ErrNotFound
	}
	return switches.LogicalDescription{Port: port, Description: f.description}, nil
}

func (f *logicalDescriptionSessionFixture) InterfaceDescriptions(ctx context.Context) ([]switches.PortStatus, error) {
	physical, err := f.PortStatus(ctx)
	return append(physical, switches.PortStatus{Port: "t8", Description: new(f.description)}), err
}

func (f *logicalDescriptionSessionFixture) Mutate(_ context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	intent := request.Interface
	if request.Resource != "interface" || request.Action != "update" || intent == nil ||
		intent.Port != "t8" || !intent.DescriptionOnly() || intent.Force {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if intent.ExpectedDescription == nil || *intent.ExpectedDescription != f.description {
		return switches.Result{}, switches.ErrConflict
	}
	changed := *intent.Description != f.description
	if apply && changed {
		f.writes++
		f.description = *intent.Description
	}
	return switches.Result{Changed: changed}, nil
}

func TestStagedLogicalDescriptionSetAndClear(t *testing.T) {
	f := &logicalDescriptionSessionFixture{description: "Old"}
	var out bytes.Buffer
	conn := &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		Status: f, PortVLAN: f, InterfaceWrite: f, PortDescriptionForce: true,
		InterfaceDescRead: f, LogicalDescEdit: f,
	}}
	conn.BindStagedEdits()
	c := console{out: &out, device: conn}
	run := func(commands ...string) {
		t.Helper()
		for _, command := range commands {
			if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
				t.Fatalf("%s: %v", command, err)
			}
		}
	}

	run("configure session label", "interface t8", "description Lab trunk", "exit", "commit --dry-run")
	if f.writes != 0 || f.description != "Old" || !strings.Contains(out.String(), "- description Old") ||
		!strings.Contains(out.String(), "+ description Lab trunk") {
		t.Fatalf("unexpected preview: %q, writes=%d, output=\n%s", f.description, f.writes, &out)
	}
	// Reselecting the same slot after exit must restore the logical submode.
	run("interface t8", "description Lab aggregate", "exit", "commit")
	if f.writes != 1 || f.description != "Lab aggregate" || c.pending() {
		t.Fatalf("staged set: %q, writes=%d, pending=%t", f.description, f.writes, c.pending())
	}

	out.Reset()
	run("configure session label", "interface t8", "no description", "exit", "commit --dry-run")
	if f.writes != 1 || f.description != "Lab aggregate" || !strings.Contains(out.String(), "- description Lab aggregate") ||
		strings.Contains(out.String(), "+ description") {
		t.Fatalf("unexpected clear preview: %q, writes=%d, output=\n%s", f.description, f.writes, &out)
	}
	run("commit")
	if f.writes != 2 || f.description != "" || c.pending() {
		t.Fatalf("staged clear: %q, writes=%d, pending=%t", f.description, f.writes, c.pending())
	}
}

func TestStagedLAGDescriptionShowsMemberEdits(t *testing.T) {
	c := console{device: &switches.Connection{}}
	before := switches.LogicalDescription{Port: "po1", Members: []switches.LAGMemberDescription{
		{Port: "2", Description: "left lag.desc-First"},
		{Port: "3", Description: "right lag.desc-Second"},
	}}
	draft := c.newLogicalDescriptionDraft(before)
	c.plan, c.configMode, c.stagedTarget = draft, "config-if", "interface po1"
	if c.pending() {
		t.Fatal("selecting a LAG must not clear inconsistent member suffixes")
	}
	if handled, err := c.configurePortDescription(t.Context(), []string{"description", "NAS", "backup"}); !handled || err != nil {
		t.Fatalf("setting LAG description: handled=%v, err=%v", handled, err)
	}
	change := c.plan.Change()
	want := []string{"interface 2", " description left lag.desc-NAS backup", "interface 3", " description right lag.desc-NAS backup"}
	if change.AfterSettings == nil || !slices.Equal(*change.AfterSettings, want) {
		t.Fatalf("wrong member edits: %+v", change)
	}
	if !slices.Equal(draft.request.Interface.ExpectedLAGMembers, before.Members) {
		t.Fatal("staged write lost the member baseline")
	}
	if handled, err := c.configurePortDescription(t.Context(), []string{"no", "description"}); !handled || err != nil {
		t.Fatalf("clearing LAG description: handled=%v, err=%v", handled, err)
	}
	change = c.plan.Change()
	want = []string{"interface 2", " description left", "interface 3", " description right"}
	if change.AfterSettings == nil || !slices.Equal(*change.AfterSettings, want) {
		t.Fatalf("wrong member edits when clearing: %+v", change)
	}
}

func TestStagedLogicalDescriptionRestrictedToQualifiedEditor(t *testing.T) {
	f := &logicalDescriptionSessionFixture{description: "Old"}
	var out bytes.Buffer
	conn := &switches.Connection{Session: testReadOnlySwitch{}, Services: switches.Services{
		Status: f, PortVLAN: f, InterfaceWrite: f, PortDescriptionForce: true, InterfaceDescRead: f,
	}}
	conn.BindStagedEdits()
	c := console{out: &out, device: conn}
	run := func(command string) error { return c.execute(t.Context(), strings.Fields(command)) }
	if err := run("configure session label"); err != nil {
		t.Fatal(err)
	}
	if err := run("interface t8"); err == nil {
		t.Fatal("the read-only description service enabled a logical draft")
	}
	conn.LogicalDescEdit = f
	if err := run("interface t8"); err != nil {
		t.Fatal(err)
	}
	if commands := c.configurationCommands(); !slices.Contains(commands, "no description") ||
		slices.Contains(commands, "switchport pvid ID") || slices.Contains(commands, "commit --force") {
		t.Fatalf("logical description completions: %v", commands)
	}
	for _, command := range []string{
		"switchport pvid 1", "switchport accept-frame all", "no switchport isolated", "shutdown",
		"qos cos 3", "spanning-tree portfast edge", "lacp timeout short", "poe disabled",
		"commit --force",
	} {
		if err := run(command); err == nil || f.writes != 0 || c.pending() {
			t.Fatalf("%s: error=%v, writes=%d, pending=%t", command, err, f.writes, c.pending())
		}
	}
	if err := run("description Lab"); err != nil {
		t.Fatal(err)
	}
	f.description = "Changed externally"
	if err := run("commit --dry-run"); !errors.Is(err, switches.ErrConflict) || f.writes != 0 {
		t.Fatalf("stale preview: error=%v, writes=%d", err, f.writes)
	}
	if err := run("commit"); !errors.Is(err, switches.ErrConflict) || f.writes != 0 || !c.pending() {
		t.Fatalf("stale apply: error=%v, writes=%d, pending=%t", err, f.writes, c.pending())
	}
	for _, command := range []string{
		"abort", "configure session label", "interface t8", "exit",
		"interface 8", "switchport pvid 2",
	} {
		if err := run(command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	if change := c.plan.Change(); change.AfterPort == nil || change.AfterPort.Port != "8" || change.AfterPort.PVID != 2 {
		t.Fatalf("expected the existing physical editor after exiting the logical interface: %+v", change)
	}
}

func TestConfigureTerminalKeepsLogicalInterfaceAfterApply(t *testing.T) {
	f := &logicalDescriptionSessionFixture{description: "Old"}
	c := console{out: &bytes.Buffer{}, device: &switches.Connection{
		Session:  testReadOnlySwitch{},
		Services: switches.Services{LogicalDescEdit: f, InterfaceWrite: f},
	}}
	run := func(command string) {
		t.Helper()
		if err := c.execute(t.Context(), strings.Fields(command)); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	run("configure terminal")
	run("interface t8")
	run("description Live")
	if f.description != "Live" || f.writes != 1 || c.pending() ||
		!slices.Contains(c.configurationCommands(), "no description") {
		t.Fatalf("first edit: description %q, writes %d, pending %t", f.description, f.writes, c.pending())
	}
	run("no description")
	if f.description != "" || f.writes != 2 || c.pending() {
		t.Fatalf("second edit: description %q, writes %d, pending %t", f.description, f.writes, c.pending())
	}
}
