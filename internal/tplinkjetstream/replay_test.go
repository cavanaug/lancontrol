package tplinkjetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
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
	newTagged := []string{"1/0/2"}
	for _, tt := range []struct {
		name string
		req  switches.Mutation
		want error
	}{
		{"management VLAN", switches.Mutation{Resource: "vlan", Action: "delete", VLAN: &switches.VLANIntent{ID: 1}}, switches.ErrConflict},
		{"management member", switches.Mutation{Resource: "interface", Action: "update", Interface: &switches.InterfaceIntent{Port: "1/0/6", Enabled: &enabled}}, switches.ErrConflict},
		{"link up", switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 20, Tagged: &newTagged}}, switches.ErrConflict},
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

func TestReplayRejectsStateChangeBetweenPlanningAndApply(t *testing.T) {
	ctx := context.Background()
	f := replayFixture{t: t, responses: isolatedPortResponses(t)}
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
	if _, err := replay.Mutate(ctx, req, true); !errors.Is(err, switches.ErrConflict) || f.writes != 0 {
		t.Fatalf("apply error = %v; writes = %d", err, f.writes)
	}
}
