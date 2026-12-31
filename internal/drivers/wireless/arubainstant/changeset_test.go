package arubainstant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wificli"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func bandChangeSet() []changeset.Operation[wireless.Mutation] {
	return []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: wireless.Mutation{
		Version: 1, Operation: wireless.UpdateWLAN, SSID: writeSSID,
		WLAN: &wireless.WLAN{SSID: writeSSID, Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}},
	}}}
}

func TestArubaSessionBindsPreviewToRunningState(t *testing.T) {
	ap, f := writeAP(t, "5.0")
	service, ok := any(ap).(changeset.Service[wireless.Mutation])
	if !ok {
		t.Fatal("Aruba has no guarded WLAN session service")
	}
	ops := bandChangeSet()
	preview, err := service.PreviewChangeSet(t.Context(), ops)
	if err != nil || preview.Baseline == nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" || len(f.writes) != 0 {
		t.Fatalf("expected guarded read-only preview: %+v, %v", preview.Steps, err)
	}
	if body, err := json.Marshal(preview); err != nil || !strings.Contains(string(body), "5ghz") || !strings.Contains(string(body), "2.4ghz") || strings.Contains(string(body), "0123456789abcdef") {
		t.Fatal("preview did not show the bands or disclosed a native credential")
	}
	f.acl = strings.Replace(f.acl, "any deny", "any permit", 1)
	result, err := service.CommitChangeSet(t.Context(), ops, &preview)
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "conflict" || result.Attempted || len(f.writes) != 0 {
		t.Fatalf("stale preview reached native staging: %+v, %v", result, err)
	}
	preview, err = service.PreviewChangeSet(t.Context(), ops)
	if err != nil {
		t.Fatal(err)
	}
	result, err = service.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" || f.band != "all" || f.commits != 1 {
		t.Fatalf("guarded apply failed: %+v, %v", result, err)
	}
	preview, err = service.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "unchanged" {
		t.Fatalf("expected no-op preview: %+v, %v", preview.Steps, err)
	}
	writes := len(f.writes)
	result, err = service.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || result.Attempted || result.Steps[0].Status != "unchanged" || len(f.writes) != writes || f.commits != 1 {
		t.Fatalf("no-op was not preserved: %+v, %v", result, err)
	}
}

func TestArubaSessionRefusesUnqualifiedPlansBeforeStaging(t *testing.T) {
	for _, name := range []string{"no preview", "changed request", "foreign preview", "multiple operations", "force", "mode drift"} {
		t.Run(name, func(t *testing.T) {
			ap, f := writeAP(t, "5.0")
			service, ok := any(ap).(changeset.Service[wireless.Mutation])
			if !ok {
				t.Fatal("Aruba has no guarded WLAN session service")
			}
			ops := bandChangeSet()
			preview, err := service.PreviewChangeSet(t.Context(), ops)
			if err != nil {
				t.Fatal(err)
			}
			expected := &preview
			switch name {
			case "no preview":
				expected = nil
			case "foreign preview":
				other, _ := writeAP(t, "5.0")
				foreign, err := any(other).(changeset.Service[wireless.Mutation]).PreviewChangeSet(t.Context(), ops)
				if err != nil {
					t.Fatal(err)
				}
				expected = &foreign
			case "changed request":
				ops[0].Mutation.WLAN.VLAN = new(3997) // Even a matching explicit VLAN changes the intent.
			case "multiple operations":
				ops = append(ops, ops[0])
			case "force":
				ops[0].Force = true
			case "mode drift":
				f.fixture.mode = "Cluster"
			}
			if result, err := service.CommitChangeSet(t.Context(), ops, expected); err == nil || result.Attempted || len(f.writes) != 0 {
				t.Fatalf("blocked plan reached staging: %+v, %v", result, err)
			}
		})
	}
}

func TestArubaSessionMovesToAndFrom24GHzOnly(t *testing.T) {
	ap, f := writeAP(t, "5.0")
	steps := bandChangeSet()
	for i, tc := range []struct {
		before, after wireless.Band
		native        string
	}{{wireless.Band5GHz, wireless.Band2GHz, "2.4"}, {wireless.Band2GHz, wireless.Band5GHz, "5.0"}} {
		steps[0].Mutation.WLAN.Bands = []wireless.Band{tc.after}
		preview, err := ap.PreviewChangeSet(t.Context(), steps)
		if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" || f.commits != i {
			t.Fatalf("preview for %s: %+v, %v", tc.after, preview.Steps, err)
		}
		before := preview.Steps[0].Before.(sessionWLANState)
		after := preview.Steps[0].After.(sessionWLANState)
		if len(before.Bands) != 1 || before.Bands[0] != tc.before || len(after.Bands) != 1 || after.Bands[0] != tc.after || before.VLAN != after.VLAN {
			t.Fatalf("incorrect band or VLAN preview: %+v → %+v", before, after)
		}
		result, err := ap.CommitChangeSet(t.Context(), steps, &preview)
		if err != nil || len(result.Steps) != 1 || result.Steps[0].Status != "verified" || f.band != tc.native || f.commits != i+1 {
			t.Fatalf("commit for %s: %+v, %v", tc.after, result, err)
		}
	}
}

func TestArubaSessionUncertainNativeCommitIsNotRetried(t *testing.T) {
	ap, f := writeAP(t, "5.0")
	service, ok := any(ap).(changeset.Service[wireless.Mutation])
	if !ok {
		t.Fatal("Aruba has no guarded WLAN session service")
	}
	ops := bandChangeSet()
	preview, err := service.PreviewChangeSet(t.Context(), ops)
	if err != nil {
		t.Fatal(err)
	}
	f.failCommit = true
	result, err := service.CommitChangeSet(t.Context(), ops, &preview)
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "apply_uncertain" || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "uncertain" || f.commits != 1 {
		t.Fatalf("lost commit response was not treated as uncertain: %+v, %v", result, err)
	}
}

func TestArubaJSONLSessionQualifiedBandChange(t *testing.T) {
	for _, verified := range []bool{false, true} {
		ap, f := writeAP(t, "5.0")
		ap.verifiedOnly = verified
		caps, err := ap.Capabilities(t.Context())
		if err != nil || !caps.ChangeSetWrite {
			t.Fatalf("unexpected staged capability under verified-only=%t", verified)
		}
		cli := wificli.CLI{Connect: func(_ context.Context, target wificli.Target) (wireless.Backend, error) {
			if target.VerifiedOnly != verified {
				t.Fatal("verification policy did not reach the connector")
			}
			return ap, nil
		}}
		args := []string{"session", "--host", "fixture"}
		if verified {
			args = append(args, "--verified-only")
		}
		in := strings.NewReader(`{"op":"stage","method":"PATCH","path":"/wlans/` + writeSSID + `","body":{"security":"wpa2-personal","bands":["2.4ghz","5ghz"]}}
{"op":"preview"}
{"op":"commit","preview_id":1}
{"op":"exit"}
`)
		var out bytes.Buffer
		if exit := cli.LANAPI(t.Context(), args, in, &out, io.Discard); exit != 0 {
			t.Fatalf("session exited %d", exit)
		}
		var replies [4]struct {
			Error *wireless.Failure `json:"error"`
			Data  struct {
				PreviewID int              `json:"preview_id"`
				Steps     []changeset.Step `json:"steps"`
				Exited    bool             `json:"exited"`
			} `json:"data"`
		}
		dec := json.NewDecoder(&out)
		for i := range replies {
			if err := dec.Decode(&replies[i]); err != nil {
				t.Fatalf("reply %d: %v", i+1, err)
			}
		}
		if replies[0].Error != nil || replies[3].Error != nil || !replies[3].Data.Exited {
			t.Fatal("stage or exit failed")
		}
		if replies[1].Error != nil || replies[1].Data.PreviewID != 1 || replies[2].Error != nil || f.commits != 1 {
			t.Fatal("JSONL preview and commit did not complete")
		}
		steps := replies[2].Data.Steps
		if len(steps) != 1 || steps[0].Status != "verified" || steps[0].Persistence == nil || steps[0].Persistence.SaveMode != "separate_save" {
			t.Fatal("JSONL commit did not distinguish running state from persistence")
		}
	}
}
