package tplinkjetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type replayFixture struct {
	t         *testing.T
	responses Responses
	expected  []replayRequest
	writes    int
	failAt    int
	ackOnly   bool
	diverge   bool
}

func (f *replayFixture) mutator() *replayMutator {
	return &replayMutator{
		read: func(context.Context) (Responses, error) { return f.responses, nil },
		send: f.write,
	}
}

func (f *replayFixture) write(_ context.Context, req replayRequest) error {
	f.t.Helper()
	f.writes++
	if f.writes > len(f.expected) {
		f.t.Fatalf("unexpected replay request %+v", req)
	}
	want := f.expected[f.writes-1]
	var body, wantBody any
	if err := json.Unmarshal(req.body, &body); err != nil {
		return err
	}
	if err := json.Unmarshal(want.body, &wantBody); err != nil {
		f.t.Fatal(err)
	}
	if req.path != want.path || !reflect.DeepEqual(body, wantBody) {
		f.t.Fatalf("request = %s %s; want %s %s", req.path, req.body, want.path, want.body)
	}
	if f.failAt == f.writes {
		return errors.New("simulated transport failure")
	}
	if f.ackOnly {
		return nil
	}
	next, err := applyReplayRequest(f.responses, req)
	if err != nil {
		return err
	}
	f.responses = next
	if f.diverge {
		updateFixtureRow(f.t, &f.responses.PortConfig, "key", "1/0/8", map[string]any{"flowControl": 1})
	}
	return nil
}

func patchRows(t *testing.T, source *[]byte, update func([]map[string]any) []map[string]any) {
	t.Helper()
	var env struct {
		Code int              `json:"errorcode"`
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(*source, &env); err != nil {
		t.Fatal(err)
	}
	*source = demoEnvelope(t, env.Code, update(env.Data))
}

func updateFixtureRow(t *testing.T, source *[]byte, field string, key any, updates map[string]any) {
	t.Helper()
	patchRows(t, source, func(rows []map[string]any) []map[string]any {
		for _, row := range rows {
			if row[field] == key {
				for name, value := range updates {
					row[name] = value
				}
				return rows
			}
		}
		t.Fatalf("missing fixture row %s=%v", field, key)
		return nil
	})
}

func TestReplayVLANLifecycle(t *testing.T) {
	f := replayFixture{
		t: t, responses: sg2008(t), expected: []replayRequest{
			{"/data/vlanCfg.json", []byte(`{"operation":"insert","new":[{"key":"key-00000000-0000-0000-0000-00000000002a","vlanid":42,"name":"guest","member1":"1/0/5","member2":"1/0/6,1/0/7"}]}`)},
			{"/data/vlanCfg.json", []byte(`{"operation":"update","new":[{"key":42,"vlanid":42,"name":"guests","member1":"1/0/6","member2":"1/0/5,1/0/7"}]}`)},
			{"/data/vlanCfg.json", []byte(`{"operation":"remove","key":[42]}`)},
		},
	}
	replay := f.mutator()
	ctx := context.Background()
	name, renamed := "guest", "guests"
	tagged, untagged := []string{"1/0/7", "1/0/6"}, []string{"1/0/5"}
	create := switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 42, Name: &name, Tagged: &tagged, Untagged: &untagged}}
	newTagged, newUntagged := []string{"1/0/5", "1/0/7"}, []string{"1/0/6"}
	update := switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 42, Name: &renamed, Tagged: &newTagged, Untagged: &newUntagged}}
	remove := switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 42}}
	if plan, err := replay.Mutate(ctx, create, false); err != nil || !plan.Changed || f.writes != 0 {
		t.Fatalf("create preview = %+v, %v; writes = %d", plan, err, f.writes)
	}
	for i, mutation := range []switches.Mutation{create, update, remove} {
		result, err := replay.Mutate(ctx, mutation, true)
		if err != nil || !result.Changed || f.writes != i+1 {
			t.Fatalf("%s apply = %+v, %v; writes = %d", mutation.Action, result, err, f.writes)
		}
		if mutation.Action == "update" {
			after, ok := result.After.(switches.VLAN)
			if !ok || after.Name != "guests" || fmt.Sprint(after.Tagged) != "[1/0/5 1/0/7]" || fmt.Sprint(after.Untagged) != "[1/0/6]" {
				t.Fatalf("updated VLAN = %+v", result.After)
			}
			if again, err := replay.Mutate(ctx, mutation, true); err != nil || again.Changed || f.writes != 2 {
				t.Fatalf("duplicate apply = %+v, %v; writes = %d", again, err, f.writes)
			}
		}
	}
}

func isolatedPortResponses(t *testing.T) Responses {
	t.Helper()
	responses := sg2008(t)
	updateFixtureRow(t, &responses.VLANs, "key", float64(1), map[string]any{"member1": "1/0/1-6,1/0/8"})
	updateFixtureRow(t, &responses.VLANs, "key", float64(20), map[string]any{"member1": "1/0/4,1/0/7", "member2": "1/0/8"})
	updateFixtureRow(t, &responses.PortVLANs, "key", "1/0/7", map[string]any{"pvid": 20})
	patchRows(t, &responses.VLANs, func(rows []map[string]any) []map[string]any {
		return append(rows, map[string]any{"key": 30, "vlanid": 30, "name": "test", "member1": "1/0/7", "member2": ""})
	})
	return responses
}

func TestReplayPortUpdateRevalidatesAndReadsBack(t *testing.T) {
	f := replayFixture{
		t: t, responses: isolatedPortResponses(t), expected: []replayRequest{
			{"/data/vlanPortCfg.json?tab=unit1", []byte(`{"operation":"update","new":[{"key":"1/0/7","pvid":30,"frame_type":1}]}`)},
			{"/data/swtPortCfg.json?tab=unit1", []byte(`{"operation":"update","new":[{"key":"1/0/7","status":0,"description":"guest access"}]}`)},
		},
	}
	replay := f.mutator()
	ctx := context.Background()
	pvid, admission, enabled, description := 30, "tagged-only", false, "guest access"
	intent := &switches.InterfaceIntent{Port: "1/0/7", PVID: &pvid, Admission: &admission, Enabled: &enabled, Description: &description}
	req := switches.Mutation{Resource: "interface", Action: "update", Interface: intent}
	intent.Expected = &switches.PortVLAN{Port: "1/0/7", PVID: 1, Admission: "all"}
	if _, err := replay.Mutate(ctx, req, true); !errors.Is(err, switches.ErrConflict) || f.writes != 0 {
		t.Fatalf("stale staged apply error = %v; writes = %d", err, f.writes)
	}
	intent.Expected.PVID = 20
	result, err := replay.Mutate(ctx, req, true)
	if err != nil || !result.Changed || f.writes != 2 {
		t.Fatalf("port apply = %+v, %v; writes = %d", result, err, f.writes)
	}
	port, ok := result.After.(switches.Interface)
	if !ok || port.PVID == nil || *port.PVID != 30 || port.Enabled == nil || *port.Enabled ||
		port.Description == nil || *port.Description != "guest access" || port.Admission != "tagged-only" {
		t.Fatalf("updated port = %+v", result.After)
	}
}

func TestReplayRejectsBeforeWriting(t *testing.T) {
	ctx := context.Background()
	enabled, badPVID, untaggedOnly, empty := false, 99, "untagged-only", ""
	for _, tt := range []struct {
		name string
		req  switches.Mutation
		want error
	}{
		{"management VLAN", switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 1}}, switches.ErrConflict},
		{"management member", switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/6", Enabled: &enabled}}, switches.ErrConflict},
		{"referenced PVID", switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 20}}, switches.ErrConflict},
		{"missing PVID", switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/7", PVID: &badPVID}}, switches.ErrConflict},
		{"unqualified admission", switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/7", Admission: &untaggedOnly}}, switches.ErrUnsupported},
		{"unqualified clear", switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/7", Description: &empty}}, switches.ErrUnsupported},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := replayFixture{t: t, responses: isolatedPortResponses(t)}
			updateFixtureRow(t, &f.responses.PortConfig, "key", "1/0/7", map[string]any{"description": "existing"})
			if _, err := f.mutator().Mutate(ctx, tt.req, true); !errors.Is(err, tt.want) || f.writes != 0 {
				t.Fatalf("apply error = %v, writes = %d; want %v with no write", err, f.writes, tt.want)
			}
		})
	}
}

func TestReplayPartialOrUnverifiedApplyIsUncertain(t *testing.T) {
	pvid, enabled := 30, false
	req := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/7", PVID: &pvid, Enabled: &enabled}}
	want := []replayRequest{
		{"/data/vlanPortCfg.json?tab=unit1", []byte(`{"operation":"update","new":[{"key":"1/0/7","pvid":30}]}`)},
		{"/data/swtPortCfg.json?tab=unit1", []byte(`{"operation":"update","new":[{"key":"1/0/7","status":0}]}`)},
	}
	for _, tt := range []struct {
		name    string
		failAt  int
		ackOnly bool
		diverge bool
		writes  int
	}{
		{"failure after partial apply", 2, false, false, 2},
		{"acknowledged but unchanged", 0, true, false, 1},
		{"unrelated config changed", 0, false, true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := replayFixture{t: t, responses: isolatedPortResponses(t), expected: want, failAt: tt.failAt, ackOnly: tt.ackOnly, diverge: tt.diverge}
			if _, err := f.mutator().Mutate(context.Background(), req, true); !errors.Is(err, switches.ErrApplyUncertain) || f.writes != tt.writes {
				t.Fatalf("apply error = %v; writes = %d", err, f.writes)
			}
		})
	}
}

func TestReplayAllowsLinkThatComesUpDuringApply(t *testing.T) {
	ctx := context.Background()
	f := replayFixture{t: t, responses: isolatedPortResponses(t), expected: []replayRequest{
		{"/data/vlanPortCfg.json?tab=unit1", []byte(`{"operation":"update","new":[{"key":"1/0/7","pvid":30}]}`)},
	}}
	replay := f.mutator()
	read := replay.read
	reads := 0
	replay.read = func(ctx context.Context) (Responses, error) {
		reads++
		if reads == 2 {
			updateFixtureRow(t, &f.responses.Ports, "port", "1/0/7", map[string]any{"linkStatus": 1})
		}
		return read(ctx)
	}
	pvid := 30
	req := switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/7", PVID: &pvid}}
	if _, err := replay.Mutate(ctx, req, true); err != nil || f.writes != 1 {
		t.Fatalf("apply error = %v; writes = %d", err, f.writes)
	}
}

func replayChangeSetOperations() []changeset.Operation[switches.Mutation] {
	name, ports, pvid := "guest", []string{"1/0/7"}, 42
	return []changeset.Operation[switches.Mutation]{
		{Step: 2, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 42, Name: &name, Untagged: &ports}}},
		{Step: 4, Mutation: switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/7", PVID: &pvid}}},
	}
}

func replayChangeSetRequests() []replayRequest {
	return []replayRequest{
		{"/data/vlanCfg.json", []byte(`{"operation":"insert","new":[{"key":"key-00000000-0000-0000-0000-00000000002a","vlanid":42,"name":"guest","member1":"1/0/7","member2":""}]}`)},
		{"/data/vlanPortCfg.json?tab=unit1", []byte(`{"operation":"update","new":[{"key":"1/0/7","pvid":42}]}`)},
	}
}

func assertReplayChangeSetStatuses(t *testing.T, steps []changeset.Step, ids []int, statuses ...string) {
	t.Helper()
	if len(steps) != len(ids) {
		t.Fatalf("got %d steps, want %d: %+v", len(steps), len(ids), steps)
	}
	for i, step := range steps {
		if step.Step != ids[i] || step.Status != statuses[i] {
			t.Errorf("step %d = %+v; want number %d and status %q", i, step, ids[i], statuses[i])
		}
	}
}

func TestReplayChangeSetUsesProjectedState(t *testing.T) {
	f := replayFixture{t: t, responses: isolatedPortResponses(t), expected: replayChangeSetRequests()}
	replay := f.mutator()
	ctx := context.Background()
	ops := replayChangeSetOperations()
	preview, err := replay.PreviewChangeSet(ctx, ops)
	if err != nil || f.writes != 0 || preview.Baseline == nil {
		t.Fatalf("preview = %+v, %v; writes = %d", preview, err, f.writes)
	}
	assertReplayChangeSetStatuses(t, preview.Steps, []int{2, 4}, "planned", "planned")
	port, ok := preview.Steps[1].After.(switches.Interface)
	if !ok || port.Port != "1/0/7" || port.PVID == nil || *port.PVID != 42 {
		t.Fatalf("projected port = %+v", preview.Steps[1].After)
	}

	result, err := replay.CommitChangeSet(ctx, ops, &preview)
	if err != nil || !result.Attempted || f.writes != 2 {
		t.Fatalf("commit = %+v, %v; writes = %d", result, err, f.writes)
	}
	assertReplayChangeSetStatuses(t, result.Steps, []int{2, 4}, "verified", "verified")
	for _, step := range result.Steps {
		if step.Persistence == nil || step.Persistence.SaveMode != "unknown" {
			t.Errorf("step %d persistence = %+v", step.Step, step.Persistence)
		}
	}
	vlan, ok := result.Steps[0].After.(switches.VLAN)
	if !ok || vlan.ID != 42 || vlan.Name != "guest" || !reflect.DeepEqual(vlan.Untagged, []string{"1/0/7"}) {
		t.Fatalf("verified VLAN = %+v", result.Steps[0].After)
	}
	port, ok = result.Steps[1].After.(switches.Interface)
	if !ok || port.PVID == nil || *port.PVID != 42 {
		t.Fatalf("verified port = %+v", result.Steps[1].After)
	}

	unchanged, err := replay.CommitChangeSet(ctx, ops[1:], nil)
	if err != nil || unchanged.Attempted || f.writes != 2 {
		t.Fatalf("no-op commit = %+v, %v; writes = %d", unchanged, err, f.writes)
	}
	assertReplayChangeSetStatuses(t, unchanged.Steps, []int{4}, "unchanged")
	if unchanged.Steps[0].Persistence != nil {
		t.Fatalf("no-op persistence = %+v", unchanged.Steps[0].Persistence)
	}
}

func TestReplayChangeSetStopsAfterUncertainStep(t *testing.T) {
	f := replayFixture{t: t, responses: isolatedPortResponses(t), expected: replayChangeSetRequests(), failAt: 2}
	ops := replayChangeSetOperations()
	name := "guests"
	ops = append(ops, changeset.Operation[switches.Mutation]{Step: 7, Mutation: switches.Mutation{
		Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 42, Name: &name},
	}})
	result, err := f.mutator().CommitChangeSet(context.Background(), ops, nil)
	if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || f.writes != 2 {
		t.Fatalf("commit = %+v, %v; writes = %d", result, err, f.writes)
	}
	assertReplayChangeSetStatuses(t, result.Steps, []int{2, 4, 7}, "verified", "uncertain", "not_attempted")
	for _, step := range result.Steps[:2] {
		if step.Persistence == nil || step.Persistence.SaveMode != "unknown" {
			t.Errorf("step %d persistence = %+v", step.Step, step.Persistence)
		}
	}
	if result.Steps[1].After != nil || result.Steps[2].Persistence != nil {
		t.Fatalf("unverified portion claimed effects: %+v", result.Steps[1:])
	}
	state, err := decodeState(f.responses)
	if err != nil || state.vlans[42].Name != "guest" || state.ports["1/0/7"].pvid != 20 {
		t.Fatalf("partial configuration = %+v, %v", state, err)
	}
}

func TestReplayChangeSetRequiresNativeReadback(t *testing.T) {
	f := replayFixture{t: t, responses: isolatedPortResponses(t), expected: replayChangeSetRequests()[:1], ackOnly: true}
	result, err := f.mutator().CommitChangeSet(context.Background(), replayChangeSetOperations(), nil)
	if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || f.writes != 1 {
		t.Fatalf("commit = %+v, %v; writes = %d", result, err, f.writes)
	}
	assertReplayChangeSetStatuses(t, result.Steps, []int{2, 4}, "uncertain", "not_attempted")
}

func TestReplayChangeSetRejectsStalePreview(t *testing.T) {
	f := replayFixture{t: t, responses: isolatedPortResponses(t)}
	replay := f.mutator()
	ctx := context.Background()
	ops := replayChangeSetOperations()
	preview, err := replay.PreviewChangeSet(ctx, ops)
	if err != nil {
		t.Fatal(err)
	}
	updateFixtureRow(t, &f.responses.VLANs, "key", float64(20), map[string]any{"name": "changed"})
	result, err := replay.CommitChangeSet(ctx, ops, &preview)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted || f.writes != 0 {
		t.Fatalf("stale commit = %+v, %v; writes = %d", result, err, f.writes)
	}
}

func TestReplayChangeSetRejectsPreviewFromAnotherReplay(t *testing.T) {
	ctx := context.Background()
	ops := replayChangeSetOperations()
	first := replayFixture{t: t, responses: isolatedPortResponses(t)}
	preview, err := first.mutator().PreviewChangeSet(ctx, ops)
	if err != nil {
		t.Fatal(err)
	}
	second := replayFixture{t: t, responses: first.responses}
	result, err := second.mutator().CommitChangeSet(ctx, ops, &preview)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted || second.writes != 0 {
		t.Fatalf("foreign preview commit = %+v, %v; writes = %d", result, err, second.writes)
	}
}

func TestReplayChangeSetRejectsUnqualifiedLaterStepBeforeWriting(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*changeset.Operation[switches.Mutation])
		err    error
	}{
		{"unsupported force", func(op *changeset.Operation[switches.Mutation]) { op.Force = true }, switches.ErrUnsupported},
		{"unsupported isolation", func(op *changeset.Operation[switches.Mutation]) {
			isolated := true
			op.Mutation.Interface.Isolated = &isolated
		}, switches.ErrUnsupported},
		{"invalid dependency", func(op *changeset.Operation[switches.Mutation]) { *op.Mutation.Interface.PVID = 99 }, switches.ErrConflict},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := replayFixture{t: t, responses: isolatedPortResponses(t)}
			ops := replayChangeSetOperations()
			tt.change(&ops[1])
			ctx := context.Background()
			replay := f.mutator()
			if _, err := replay.PreviewChangeSet(ctx, ops); !errors.Is(err, tt.err) || f.writes != 0 {
				t.Fatalf("preview error = %v; writes = %d", err, f.writes)
			}
			result, err := replay.CommitChangeSet(ctx, ops, nil)
			if !errors.Is(err, tt.err) || result.Attempted || f.writes != 0 {
				t.Fatalf("commit = %+v, %v; writes = %d", result, err, f.writes)
			}
			assertReplayChangeSetStatuses(t, result.Steps, []int{2, 4}, "not_attempted", "failed_before_write")
		})
	}
}

func TestReplayChangeSetRechecksStateBetweenSteps(t *testing.T) {
	f := replayFixture{t: t, responses: isolatedPortResponses(t), expected: replayChangeSetRequests()[:1]}
	replay := f.mutator()
	read := replay.read
	readsAfterWrite := 0
	replay.read = func(ctx context.Context) (Responses, error) {
		if f.writes == 1 {
			readsAfterWrite++
			if readsAfterWrite == 2 {
				updateFixtureRow(t, &f.responses.VLANs, "key", float64(42), map[string]any{"member1": ""})
			}
		}
		return read(ctx)
	}
	result, err := replay.CommitChangeSet(context.Background(), replayChangeSetOperations(), nil)
	if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || f.writes != 1 {
		t.Fatalf("commit = %+v, %v; writes = %d", result, err, f.writes)
	}
	assertReplayChangeSetStatuses(t, result.Steps, []int{2, 4}, "verified", "failed_before_write")
	if result.Steps[1].Persistence != nil {
		t.Fatalf("unattempted port write persistence = %+v", result.Steps[1].Persistence)
	}
}
