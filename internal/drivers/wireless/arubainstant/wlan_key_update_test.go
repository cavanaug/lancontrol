package arubainstant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

const replacementKeyFixture = "Replacement-Fixture-PSK"

func instantKeyUpdateRequest(key string) wireless.Mutation {
	req := instantCreateRequest()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	req.WLAN.Credentials[0].Passphrase = key
	return req
}

type instantKeyUpdateFixture struct {
	*instantRestoreFixture
	pendingKey string
	ignoreKey  bool
}

func (f *instantKeyUpdateFixture) Command(ctx context.Context, description, cmd string) (string, error) {
	if key, ok := strings.CutPrefix(cmd, "wpa-passphrase "); ok {
		if f.mode != "profile" || key != replacementKeyFixture {
			return "", errors.New("unexpected fixture key write")
		}
		f.staged = append(f.staged, cmd)
		f.writes = append(f.writes, cmd)
		f.pendingKey, f.desired = key, f.band
		return "", nil
	}
	out, err := f.instantRestoreFixture.Command(ctx, description, cmd)
	if cmd == "commit apply no-save" && err == nil && f.pendingKey != "" && !f.ignoreKey {
		f.key = f.pendingKey
	}
	return out, err
}

func keyUpdateAP(t *testing.T) (*AP, *instantKeyUpdateFixture) {
	t.Helper()
	ap, base := restoreBandAP(t)
	ap.verifiedOnly = true
	base.defaultOther = true
	base.networks = strings.Replace(base.networks, "VLAN 3997", "Default VLAN", 1)
	f := &instantKeyUpdateFixture{instantRestoreFixture: base}
	ap.ssh = f
	return ap, f
}

func TestInstantKeyUpdateChangesOnlyTheManagedKey(t *testing.T) {
	ap, f := keyUpdateAP(t)
	req := instantKeyUpdateRequest(replacementKeyFixture)
	preview, err := ap.Mutate(t.Context(), req, false)
	if err != nil || !preview.Changed || preview.Applied || len(f.writes) != 0 || f.key != keyFixture {
		t.Fatal("key preview did not remain read-only", err)
	}
	result, err := ap.Mutate(t.Context(), req, true)
	want := []string{"configure terminal", "wlan ssid-profile " + f.profile, "wpa-passphrase " + replacementKeyFixture, "exit", "exit"}
	if err != nil || !result.Applied || !result.Changed || result.SavedConfigurationVerified || f.commits != 1 || f.key != replacementKeyFixture || f.otherKey != otherRestoreKey || f.band != "5.0" || !slices.Equal(f.writes, want) {
		t.Fatal("key replacement did not verify the exact running change", err)
	}
	for _, change := range []wireless.Change{preview, result} {
		data, err := json.Marshal(change)
		if err != nil || strings.Contains(string(data), replacementKeyFixture) || strings.Contains(string(data), keyFixture) || strings.Contains(string(data), otherRestoreKey) {
			t.Fatal("public change leaked a credential")
		}
	}
	result, err = ap.Mutate(t.Context(), req, true)
	if err != nil || result.Changed || result.Applied || f.commits != 1 || !slices.Equal(f.writes, want) {
		t.Fatal("identical key request was not a native no-op", err)
	}
}

func TestInstantStagedKeyUpdateRechecksThePreviewedKey(t *testing.T) {
	ap, f := keyUpdateAP(t)
	ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: instantKeyUpdateRequest(replacementKeyFixture)}}
	preview, err := ap.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" || len(f.writes) != 0 {
		t.Fatal("staged key preflight was not read-only", err)
	}
	for _, scenario := range []string{"changed intent", "changed target key", "changed unrelated key", "new association"} {
		changed := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: instantKeyUpdateRequest(replacementKeyFixture)}}
		switch scenario {
		case "changed intent":
			changed[0].Mutation.WLAN.Credentials[0].Passphrase = keyFixture
		case "changed target key":
			f.key = replacementKeyFixture
		case "changed unrelated key":
			f.otherKey = "Different-Fixture-Key"
		case "new association":
			f.clients, f.activeClients = 1, 1
		}
		result, err := ap.CommitChangeSet(t.Context(), changed, &preview)
		var failure *wireless.Failure
		if !errors.As(err, &failure) || failure.Code != "conflict" || result.Attempted || len(f.writes) != 0 {
			t.Fatalf("%s: stale key plan was not refused: %v", scenario, err)
		}
		f.key, f.otherKey, f.clients, f.activeClients = keyFixture, otherRestoreKey, 0, 0
	}
	result, err := ap.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" || f.key != replacementKeyFixture || f.commits != 1 {
		t.Fatal("staged key update did not verify native readback", err)
	}
	for _, doc := range []any{preview, result} {
		data, err := json.Marshal(doc)
		if err != nil || strings.Contains(string(data), keyFixture) || strings.Contains(string(data), replacementKeyFixture) || strings.Contains(string(data), otherRestoreKey) {
			t.Fatal("staged key update reply disclosed a key")
		}
	}
	preview, err = ap.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "unchanged" {
		t.Fatal("same-key preview was not unchanged", err)
	}
	writes := len(f.writes)
	result, err = ap.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "unchanged" || f.commits != 1 || len(f.writes) != writes {
		t.Fatal("same-key commit was not a native no-op", err)
	}
}

func TestInstantFileKeyRestoreBindsIntentAndComparisonBaseline(t *testing.T) {
	for _, drift := range []string{"file baseline", "changed intent", "target changed", "comparison WLAN changed", "session preview"} {
		t.Run(drift, func(t *testing.T) {
			ap, f := keyUpdateAP(t)
			ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: instantKeyUpdateRequest(replacementKeyFixture)}}
			before, err := ap.RunningConfigForBackup(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if drift == "file baseline" {
				f.otherKey = "Different-Fixture-Key"
			}
			var failure *wireless.Failure
			preview, err := ap.PreviewConfigRestore(t.Context(), ops, before)
			if drift == "file baseline" {
				if !errors.As(err, &failure) || failure.ConflictReason != "stale_preview" || len(f.writes) != 0 {
					t.Fatal("file preview accepted stale comparison-only state", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			switch drift {
			case "changed intent":
				ops[0].Mutation.WLAN.Credentials[0].Passphrase = "Different-Fixture-Key"
			case "target changed":
				f.key = "Different-Fixture-Key"
			case "comparison WLAN changed":
				f.otherKey = "Different-Fixture-Key"
			case "session preview":
				preview, err = ap.PreviewChangeSet(t.Context(), ops)
				if err != nil {
					t.Fatal(err)
				}
			}
			result, err := ap.CommitConfigRestore(t.Context(), ops, &preview)
			if !errors.As(err, &failure) || failure.ConflictReason != "stale_preview" || result.Attempted || len(f.writes) != 0 {
				t.Fatal("stale file key plan reached native staging", err)
			}
		})
	}
}

func TestInstantKeyUpdatePreflightAndUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		alter      func(*instantKeyUpdateFixture, *wireless.Mutation)
		commits    int
	}{
		{"band change", "unsupported", func(_ *instantKeyUpdateFixture, m *wireless.Mutation) {
			m.WLAN.Bands = []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}
		}, 0},
		{"VLAN change", "unsupported", func(_ *instantKeyUpdateFixture, m *wireless.Mutation) { m.WLAN.VLAN = new(3998) }, 0},
		{"per-key VLAN", "unsupported", func(_ *instantKeyUpdateFixture, m *wireless.Mutation) { m.WLAN.Credentials[0].VLAN = new(3997) }, 0},
		{"associated client", "conflict", func(f *instantKeyUpdateFixture, _ *wireless.Mutation) { f.clients, f.activeClients = 1, 1 }, 0},
		{"unmanaged", "conflict", func(f *instantKeyUpdateFixture, _ *wireless.Mutation) { f.profile = "unexpected-profile" }, 0},
		{"pending edit", "conflict", func(f *instantKeyUpdateFixture, _ *wireless.Mutation) { f.staged = []string{"foreign pending edit"} }, 0},
		{"unrelated key drift", "apply_uncertain", func(f *instantKeyUpdateFixture, _ *wireless.Mutation) {
			f.onStageRead = func(f *instantRestoreFixture) { f.otherKey = "Different-Fixture-Key" }
		}, 0},
		{"incorrect key readback", "apply_uncertain", func(f *instantKeyUpdateFixture, _ *wireless.Mutation) { f.ignoreKey = true }, 1},
		{"lost acknowledgement", "apply_uncertain", func(f *instantKeyUpdateFixture, _ *wireless.Mutation) { f.failCommit = true }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, f := keyUpdateAP(t)
			req := instantKeyUpdateRequest(replacementKeyFixture)
			tc.alter(f, &req)
			result, err := ap.Mutate(t.Context(), req, true)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != tc.code || result.Applied || f.commits != tc.commits || strings.Contains(err.Error(), replacementKeyFixture) || strings.Contains(err.Error(), keyFixture) || strings.Contains(err.Error(), "Different-Fixture-Key") {
				t.Fatal("key update did not fail closed", err)
			}
			if tc.code != "apply_uncertain" && len(f.writes) != 0 || tc.code == "apply_uncertain" && !f.closed {
				t.Fatal("preflight reached a write or uncertainty did not close the native session")
			}
		})
	}
}
