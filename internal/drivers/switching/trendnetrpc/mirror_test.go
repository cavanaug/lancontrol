package trendnetrpc_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockRPCMirroring(t *testing.T) {
	f := newRSTPFixture(t)
	c := openNarrowReadClient(t, f)
	mirror := map[string]string{
		"mirrorStatus": "1", "mirrorToPort": "28",
		"mirrorIngressPortList": "80:80:00:00:00:00:00:00",
		"mirrorEgressPortList":  "00:80:00:20:00:00:00:00",
	}
	f.mu.Lock()
	f.readOverrides["sysMirror"] = mirror
	f.mu.Unlock()
	want := []switches.MirrorSession{{ID: 1, Enabled: true, DestinationPort: "28",
		RXSourcePorts: []string{"1", "9"}, TXSourcePorts: []string{"9", "27"}}}
	got, err := c.PortMirroring(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("mirror sessions = %+v, %v; want %+v", got, err, want)
	}
	f.mu.Lock()
	mirror["mirrorEgressPortList"] = "00:00:00:08:00:00:00:00" // Reserved physical port 29.
	f.mu.Unlock()
	if got, err := c.PortMirroring(t.Context()); err == nil || len(got) != 0 {
		t.Fatalf("reserved bit yielded %+v, %v", got, err)
	}
}

func TestRPCMirroringTogglesConfiguredSession(t *testing.T) {
	for _, tc := range []struct {
		name, effect string
		want         error
	}{
		{name: "verified transition"},
		{name: "ignored write", effect: "ignored write", want: switches.ErrApplyUncertain},
		{name: "protected management path", effect: "management uplink", want: switches.ErrConflict},
		{name: "aggregated source", effect: "LAG", want: switches.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-1d46bba2":"15b084f4"`
			f.readOverrides["sysMirror"] = map[string]string{
				"mirrorStatus": "2", "mirrorToPort": "7",
				"mirrorIngressPortList": "40:00:00:00:00:00:00:00",
				"mirrorEgressPortList":  "00:00:00:00:00:00:00:00",
			}
			f.applyLayer2 = func(fields map[string]string) bool {
				wantStatus := "1"
				if len(f.writes) == 2 {
					wantStatus = "2"
				}
				if len(fields) != 2 || fields["Template"] != "sysMirror" || fields["mirrorStatus"] != wantStatus {
					t.Errorf("unexpected native mirror write: %v", fields)
					return false
				}
				if tc.effect != "ignored write" {
					f.readOverrides["sysMirror"].(map[string]string)["mirrorStatus"] = fields["mirrorStatus"]
				}
				return true
			}
			switch tc.effect {
			case "management uplink":
				f.link = "1"
			case "LAG":
				f.lagMode, f.lagMembers = "1", "40:00:00:00:00:00:00:00"
			}
			conn := f.open(t, false)
			intent := switches.MirrorIntent{ID: 1, Enabled: new(true)}
			request := switchclient.Mutation{Resource: "mirror_sessions", Action: "update", Mirror: &intent}
			if conn.MirroringWrite == nil || !conn.MirroringRetainsConfig {
				t.Fatal("expected mirror edits with native retention on disable")
			}
			verified := f.open(t, true)
			if verified.MirroringRead == nil || verified.MirroringWrite != nil || verified.MirroringRetainsConfig {
				t.Fatal("expected only the hardware-qualified reader in verified-only mode")
			}
			client := openRPCFixtureClient(t, f, false)
			capabilities, err := client.Capabilities()
			if err != nil || !capabilities["mirror_sessions_write"] || !capabilities["mirror_sessions_toggle"] {
				t.Fatalf("API did not advertise its qualified toggle: %v", err)
			}
			noOp := request
			noOp.Mirror = &switches.MirrorIntent{ID: 1, DestinationPort: new("7")}
			if result, err := client.Apply(t.Context(), noOp); err != nil || result.Changed {
				t.Fatalf("unchanged disabled configuration = %+v, %v", result, err)
			}
			result, err := client.Plan(t.Context(), request)
			if errors.Is(tc.want, switches.ErrConflict) {
				if !errors.Is(err, tc.want) {
					t.Fatalf("protected port plan yielded %+v, %v", result, err)
				}
			} else if err != nil || !result.Changed {
				t.Fatalf("mirror preview = %+v, %v", result, err)
			}
			f.assertWrites(t, 0)
			result, err = client.Apply(t.Context(), request)
			if !errors.Is(err, tc.want) {
				t.Fatalf("mirror apply = %+v, %v; want %v", result, err, tc.want)
			}
			if errors.Is(tc.want, switches.ErrConflict) {
				f.assertWrites(t, 0)
				return
			}
			f.assertWrites(t, 1)
			if tc.want == nil {
				session := result.After.(switches.MirrorSession)
				if !result.Changed || !session.Enabled || session.DestinationPort != "7" ||
					!reflect.DeepEqual(session.RXSourcePorts, []string{"2"}) {
					t.Fatalf("configured mirror session = %+v", result)
				}
				if result, err := client.Apply(t.Context(), request); err != nil || result.Changed {
					t.Fatalf("unchanged mirror apply = %+v, %v", result, err)
				}
				f.assertWrites(t, 1)
				disable := switches.MirrorIntent{ID: 1, Enabled: new(false), Expected: &session}
				request.Mirror = &disable
				result, err := client.Apply(t.Context(), request)
				session.Enabled = false
				if err != nil || !result.Changed || !session.Equal(result.After.(switches.MirrorSession)) {
					t.Fatalf("disable did not retain the configured source and destination: %+v, %v", result, err)
				}
				f.assertWrites(t, 2)
			}
		})
	}
}

func TestRPCMirroringEditsSourceAndDestination(t *testing.T) {
	const emptyMask = "00:00:00:00:00:00:00:00"
	const source2 = "40:00:00:00:00:00:00:00"
	for _, scenario := range []struct {
		name                         string
		initial, destination, rx, tx string
		enable                       *bool
		ignore                       bool
		wantSteps                    int
		wantRejection                error
	}{
		{name: "enabled", initial: "1", destination: "7", rx: source2, tx: emptyMask, wantSteps: 1},
		{name: "activate from empty", initial: "2", destination: "0", rx: emptyMask, tx: emptyMask, enable: new(true), wantSteps: 2},
		{name: "preserve disabled", initial: "2", destination: "7", rx: source2, tx: emptyMask, wantRejection: switches.ErrUnsupported},
		{name: "preserve disabled from empty", initial: "2", destination: "0", rx: emptyMask, tx: emptyMask, wantRejection: switches.ErrUnsupported},
		{name: "activate with changed retained settings", initial: "2", destination: "7", rx: source2, tx: emptyMask, enable: new(true), wantRejection: switches.ErrConflict},
		{name: "activate with retained destination only", initial: "2", destination: "7", rx: emptyMask, tx: emptyMask, enable: new(true), wantRejection: switches.ErrConflict},
		{name: "activate with retained RX only", initial: "2", destination: "0", rx: source2, tx: emptyMask, enable: new(true), wantRejection: switches.ErrConflict},
		{name: "activate with retained TX only", initial: "2", destination: "0", rx: emptyMask, tx: source2, enable: new(true), wantRejection: switches.ErrConflict},
		{name: "ignored edit from empty", initial: "2", destination: "0", rx: emptyMask, tx: emptyMask, enable: new(true), ignore: true, wantSteps: 2},
		{name: "3182WS shared stock", initial: "1", destination: "7", rx: source2, tx: emptyMask, wantSteps: 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-1d46bba2":"15b084f4"`
			if scenario.name == "3182WS shared stock" {
				f.model, f.objectID, f.ports, f.copper = "TEG-3182WS", "1.3.6.1.4.1.28866.2.56", 18, 16
				f.vlanBitmap = "ff:ff:c0:00:00:00:00:00"
			}
			native := map[string]string{
				"mirrorStatus": scenario.initial, "mirrorToPort": scenario.destination,
				"mirrorIngressPortList": scenario.rx, "mirrorEgressPortList": scenario.tx,
			}
			f.readOverrides["sysMirror"] = native
			f.applyLayer2 = func(fields map[string]string) bool {
				if fields["Template"] != "sysMirror" || len(fields) != 2 {
					t.Errorf("unexpected native mirror switch: %v", fields)
					return false
				}
				native["mirrorStatus"] = fields["mirrorStatus"]
				return true
			}
			f.applyNativeBatch = func(method string, rows []map[string]any) bool {
				want := map[string]any{
					"FuncName": "MirrGlob_Set", "mirrorStatus": "1", "mirrorToPort": float64(8),
					"mirrorIngressPortList": "2000000000000000", "mirrorEgressPortList": "3000000000000000",
				}
				if method != "BatchPost" || len(rows) != 1 || !reflect.DeepEqual(rows[0], want) || native["mirrorStatus"] != "1" {
					t.Errorf("unexpected mirror batch %v at status %s", rows, native["mirrorStatus"])
					return false
				}
				if !scenario.ignore {
					native["mirrorToPort"] = "8"
					native["mirrorIngressPortList"] = "20:00:00:00:00:00:00:00"
					native["mirrorEgressPortList"] = "30:00:00:00:00:00:00:00"
				}
				return true
			}
			client := openRPCFixtureClient(t, f, false)
			intent := switches.MirrorIntent{
				ID: 1, Enabled: scenario.enable, DestinationPort: new("8"),
				RXSourcePorts: &[]string{"3"}, TXSourcePorts: &[]string{"4", "3"},
			}
			request := switchclient.Mutation{Resource: "mirror_sessions", Action: "update", Mirror: &intent}
			if scenario.wantRejection != nil {
				before, err := client.PortMirroring(t.Context())
				if err != nil || len(before) != 1 {
					t.Fatalf("baseline = %+v, %v", before, err)
				}
				if result, err := client.Plan(t.Context(), request); !errors.Is(err, scenario.wantRejection) {
					t.Errorf("preview = %+v, %v; want %v", result, err, scenario.wantRejection)
				}
				f.assertWrites(t, 0)
				if result, err := client.Apply(t.Context(), request); !errors.Is(err, scenario.wantRejection) {
					t.Errorf("apply = %+v, %v; want %v", result, err, scenario.wantRejection)
				}
				f.assertWrites(t, 0)
				if got, err := client.PortMirroring(t.Context()); err != nil || len(got) != 1 || !got[0].Equal(before[0]) {
					t.Fatalf("readback = %+v, %v; want unchanged %+v", got, err, before)
				}
				return
			}
			if preview, err := client.Plan(t.Context(), request); err != nil || !preview.Changed {
				t.Fatalf("preview = %+v, %v", preview, err)
			}
			f.assertWrites(t, 0)
			result, err := client.Apply(t.Context(), request)
			f.assertWrites(t, scenario.wantSteps)
			if scenario.ignore {
				if !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("ignored batch returned %+v, %v", result, err)
				}
				return
			}
			want := switches.MirrorSession{ID: 1, Enabled: scenario.initial == "1" || scenario.enable != nil,
				DestinationPort: "8", RXSourcePorts: []string{"3"}, TXSourcePorts: []string{"3", "4"}}
			if err != nil || !result.Changed || !want.Equal(result.After.(switches.MirrorSession)) {
				t.Fatalf("applied = %+v, %v; want %+v", result, err, want)
			}
			if noOp, err := client.Apply(t.Context(), request); err != nil || noOp.Changed {
				t.Fatalf("repeat = %+v, %v", noOp, err)
			}
			f.assertWrites(t, scenario.wantSteps)
		})
	}
}

func TestRPCMirroringRejectsUnsafeEditsBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name        string
		destination string
		sources     []string
		link        string
		want        error
	}{
		{name: "management destination", destination: "7", sources: []string{"5"}, link: "1", want: switches.ErrConflict},
		{name: "new protected source", destination: "8", sources: []string{"1"}, want: switches.ErrConflict},
		{name: "destination is a source", destination: "8", sources: []string{"8"}, want: switches.ErrInvalidRequest},
		{name: "duplicate source", destination: "8", sources: []string{"3", "3"}, want: switches.ErrInvalidRequest},
		{name: "last source removed", destination: "8", sources: []string{}, want: switches.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-1d46bba2":"15b084f4"`
			if tc.link != "" {
				f.link = tc.link
			}
			f.readOverrides["sysMirror"] = map[string]string{
				"mirrorStatus": "1", "mirrorToPort": "6",
				"mirrorIngressPortList": "40:00:00:00:00:00:00:00",
				"mirrorEgressPortList":  "00:00:00:00:00:00:00:00",
			}
			client := openRPCFixtureClient(t, f, false)
			intent := &switches.MirrorIntent{ID: 1, DestinationPort: &tc.destination, RXSourcePorts: &tc.sources}
			request := switchclient.Mutation{Resource: "mirror_sessions", Action: "update", Mirror: intent}
			if result, err := client.Plan(t.Context(), request); !errors.Is(err, tc.want) {
				t.Fatalf("unsafe preview = %+v, %v; want %v", result, err, tc.want)
			}
			if result, err := client.Apply(t.Context(), request); !errors.Is(err, tc.want) {
				t.Fatalf("unsafe apply = %+v, %v; want %v", result, err, tc.want)
			}
			f.assertWrites(t, 0)
		})
	}
}
