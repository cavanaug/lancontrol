package trendnetrest

import (
	"errors"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockLLDPChangeSetProjection(t *testing.T) {
	conn, fixture := newFirmwareFixture(t)
	ctx := t.Context()
	if !conn.LLDPChangeSet {
		t.Fatal("exact stock profile did not advertise LLDP change sets")
	}
	start := switches.LLDPConfig{
		Enabled: true, AdvertisementIntervalSeconds: 30, HoldMultiplier: 4,
		ReinitDelaySeconds: 2, TransmitDelaySeconds: 2,
	}
	disabled := start
	disabled.Enabled = false
	want := disabled
	want.AdvertisementIntervalSeconds = 45
	enabled, interval := false, 45
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{Enabled: &enabled}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{
			AdvertisementIntervalSeconds: &interval, Expected: &disabled,
		}}},
		{Step: 3, Mutation: switches.Mutation{Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{Enabled: &enabled}}},
	}
	preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.count() != 0 || preview.Steps[0].Before != start || preview.Steps[0].After != disabled ||
		preview.Steps[1].Before != disabled || preview.Steps[1].After != want ||
		preview.Steps[2].After != want || preview.Steps[2].Status != "unchanged" {
		t.Fatalf("preview = %+v, writes = %d", preview, fixture.count())
	}
	ops[1].Mutation.LLDP.Expected = &start
	if _, err := conn.ChangeSet.PreviewChangeSet(ctx, ops); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("stale projected LLDP guard: %v", err)
	}
}

func TestStockLLDPChangeSetStepReadback(t *testing.T) {
	for _, test := range []struct {
		name       string
		stale      bool
		ignore     bool
		wantErr    error
		wantWrites int
	}{
		{name: "verified", wantWrites: 1},
		{name: "concurrent LLDP timer change", stale: true, wantErr: switches.ErrConflict},
		{name: "acknowledged without change", ignore: true, wantErr: switches.ErrApplyUncertain, wantWrites: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, fixture := newFirmwareFixture(t)
			ctx := t.Context()
			enabled, interval := false, 45
			req := switches.Mutation{Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{
				Enabled: &enabled, AdvertisementIntervalSeconds: &interval,
			}}
			ops := []changeset.Operation[switches.Mutation]{{Step: 1, Mutation: req}}
			preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
			if err != nil || len(preview.Steps) != 1 || fixture.count() != 0 {
				t.Fatalf("LLDP preview = %+v, %v (writes = %d)", preview, err, fixture.count())
			}
			fixture.mu.Lock()
			fixture.ignorePatch = test.ignore
			if test.stale {
				fixture.lldp["transmitDelay"] = 3
			}
			fixture.mu.Unlock()
			result, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
			if !errors.Is(err, test.wantErr) || fixture.count() != test.wantWrites {
				t.Fatalf("apply = %v, writes = %d; want %v, %d", err, fixture.count(), test.wantErr, test.wantWrites)
			}
			if test.wantErr != nil {
				return
			}
			want := switches.LLDPConfig{
				Enabled: false, AdvertisementIntervalSeconds: 45, HoldMultiplier: 4,
				ReinitDelaySeconds: 2, TransmitDelaySeconds: 2,
			}
			fresh, err := conn.LLDPRead.LLDPConfig(ctx)
			if err != nil || fresh != want || len(result.Steps) != 1 ||
				result.Steps[0].Status != "verified" || result.Steps[0].After != want {
				t.Fatalf("native LLDP readback = %+v, %v; batch returned %+v", fresh, err, result)
			}
			preview, err = conn.ChangeSet.PreviewChangeSet(ctx, ops)
			if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "unchanged" {
				t.Fatalf("reapplying matching LLDP setting planned %+v, %v", preview, err)
			}
			if _, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview); err != nil || fixture.count() != 1 {
				t.Fatalf("no-op apply = %v, writes = %d", err, fixture.count())
			}
		})
	}
}

func TestStockChangeSetLLDPReadIsOptional(t *testing.T) {
	conn, fixture := newFirmwareFixture(t)
	d := conn.ChangeSet.(*device)
	fixture.mu.Lock()
	delete(fixture.lldp, "transmitDelay")
	fixture.mu.Unlock()
	if state, err := d.readChangeSetState(t.Context(), false); err != nil || state.lldp != nil {
		t.Fatalf("unrelated batch read LLDP state: %+v, %v", state.lldp, err)
	}
	if _, err := d.readChangeSetState(t.Context(), true); err == nil {
		t.Fatal("LLDP batch accepted incomplete LLDP state")
	}
}

func TestChangeSetLLDPRequiresExactStockAndDraftWrites(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*device)
	}{
		{"related TPE model", func(d *device) { d.profile.model = "TPE-3102WS" }},
		{"unknown hardware", func(d *device) { d.profile.hardware = "v2.0R" }},
		{"unknown firmware", func(d *device) { d.profile.firmware = "v1.00.17" }},
		{"unknown protocol", func(d *device) { d.profile.protocol = "v3.01.348" }},
		{"verified-only", func(d *device) { d.layer2DraftWrites = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := &device{profile: profiles[0], writeUI: true, layer2DraftWrites: true, mac: "02:00:00:00:00:01"}
			test.change(d)
			if _, err := d.readChangeSetState(t.Context(), true); !errors.Is(err, switches.ErrUnsupported) {
				t.Fatalf("unqualified LLDP batch = %v", err)
			}
		})
	}
}
