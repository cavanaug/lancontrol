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

func instantCreateRequest() wireless.Mutation {
	return wireless.Mutation{Version: 1, Operation: wireless.CreateWLAN, WLAN: &wireless.WLAN{
		SSID: writeSSID, Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band5GHz},
		VLAN: new(3997), Credentials: []wireless.Credential{{Passphrase: keyFixture}},
	}}
}

type instantCreateFixture struct {
	*instantRestoreFixture
	stagedKey   string
	beforeStage func(*instantCreateFixture)
}

func (f *instantCreateFixture) Command(ctx context.Context, description, cmd string) (string, error) {
	if f.band == "" && (cmd == keyView || cmd == maskedView) {
		key := f.otherKey
		if cmd == maskedView {
			key = strings.Repeat("ab", 24)
		}
		out := strings.Replace(keyProjection, keyFixture, key, 1)
		if f.defaultOther {
			out = strings.Replace(out, "\n vlan 3997", "", 1)
		}
		return out, nil
	}
	switch cmd {
	case "configure terminal":
		if f.beforeStage != nil {
			f.beforeStage(f)
		}
	case "disable", "type employee", "essid " + writeSSID, "opmode wpa2-psk-aes", "wpa-passphrase " + keyFixture, "vlan 3997", "enable":
		if f.mode != "profile" {
			return "", errors.New("not in native WLAN profile mode")
		}
		f.writes = append(f.writes, cmd)
		f.staged = append(f.staged, cmd)
		if cmd == "wpa-passphrase "+keyFixture {
			f.stagedKey = keyFixture
		}
		return "", nil
	case "commit apply no-save":
		if f.stagedKey != "" {
			f.key, f.stagedKey = f.stagedKey, ""
		}
	}
	return f.instantRestoreFixture.Command(ctx, description, cmd)
}

func createAP(t *testing.T) (*AP, *instantCreateFixture) {
	t.Helper()
	ap, stock := restoreBandAP(t)
	ap.verifiedOnly = true
	stock.band, stock.key = "", ""
	stock.defaultOther = true
	stock.networks = strings.Replace(stock.networks, "VLAN 3997", "Default VLAN", 1)
	f := &instantCreateFixture{instantRestoreFixture: stock}
	ap.ssh = f
	return ap, f
}

func TestInstantCreatePreviewsSecuredWLANAndVerifiesRunningState(t *testing.T) {
	ap, f := createAP(t)
	req := instantCreateRequest()
	preview, err := ap.Mutate(t.Context(), req, false)
	if err != nil || !preview.Changed || preview.Applied || len(f.writes) != 0 || f.commits != 0 {
		t.Fatal("create did not produce a read-only plan", err)
	}
	result, err := ap.Mutate(t.Context(), req, true)
	want := []string{"configure terminal", "wlan ssid-profile " + f.profile, "disable", "type employee", "essid " + writeSSID,
		"opmode wpa2-psk-aes", "wpa-passphrase " + keyFixture, "vlan 3997", "rf-band 5.0", "enable", "exit", "exit"}
	if err != nil || !result.Changed || !result.Applied || result.SavedConfigurationVerified || f.commits != 1 || f.band != "5.0" ||
		f.key != keyFixture || f.otherKey != otherRestoreKey || !slices.Equal(f.writes, want) {
		t.Fatal("create did not verify one secured running profile and preserve its unrelated peer", err)
	}
	for _, change := range []wireless.Change{preview, result} {
		body, err := json.Marshal(change)
		if err != nil || strings.Contains(string(body), keyFixture) || strings.Contains(string(body), otherRestoreKey) {
			t.Fatal("public change included a private credential")
		}
	}
	var failure *wireless.Failure
	if _, err := ap.Mutate(t.Context(), req, true); !errors.As(err, &failure) || failure.Code != "conflict" || failure.ConflictReason != "ssid_already_exists" || !slices.Equal(f.writes, want) || f.commits != 1 {
		t.Fatal("duplicate POST must refuse rather than adopt or rewrite the existing WLAN", err)
	}
}

func TestInstantFileCreateRequiresTheOriginalComparisonBaseline(t *testing.T) {
	ap, f := createAP(t)
	ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: instantCreateRequest()}}
	var failure *wireless.Failure
	before, err := ap.RunningConfigForBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const changedKey = "Different-Fixture-Key"
	f.otherKey = changedKey
	if _, err := ap.PreviewConfigRestore(t.Context(), ops, before); !errors.As(err, &failure) || failure.ConflictReason != "stale_preview" || len(f.writes) != 0 {
		t.Fatal("file preview did not reject a changed comparison-only WLAN", err)
	}
	f.otherKey = otherRestoreKey
	preview, err := ap.PreviewConfigRestore(t.Context(), ops, before)
	if err != nil {
		t.Fatal(err)
	}
	f.otherKey = changedKey
	if result, err := ap.CommitConfigRestore(t.Context(), ops, &preview); !errors.As(err, &failure) || failure.Code != "conflict" || result.Attempted || len(f.writes) != 0 {
		t.Fatal("file commit did not recheck the comparison baseline", err)
	}
}

func TestInstantFileCreateRejectsGroupsAndForeignPreviews(t *testing.T) {
	ap, f := createAP(t)
	ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: instantCreateRequest()}}
	before, err := ap.RunningConfigForBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second := instantCreateRequest()
	second.WLAN.SSID = "Second-Lab-WLAN"
	group := append(slices.Clone(ops), changeset.Operation[wireless.Mutation]{Step: 2, Mutation: second})
	var failure *wireless.Failure
	if _, err := ap.PreviewConfigRestore(t.Context(), group, before); !errors.As(err, &failure) || failure.Code != "unsupported" {
		t.Fatal("grouped file creation was not refused", err)
	}
	session, err := ap.PreviewChangeSet(t.Context(), ops)
	if err != nil {
		t.Fatal(err)
	}
	file, err := ap.PreviewConfigRestore(t.Context(), ops, before)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := ap.CommitConfigRestore(t.Context(), ops, &session); !errors.As(err, &failure) || failure.ConflictReason != "stale_preview" || result.Attempted {
		t.Fatal("file commit accepted a session preview", err)
	}
	if result, err := ap.CommitChangeSet(t.Context(), ops, &file); !errors.As(err, &failure) || failure.ConflictReason != "stale_preview" || result.Attempted || len(f.writes) != 0 {
		t.Fatal("session commit accepted a file preview", err)
	}
}

func TestInstantStagedCreatePreviewsAndCommitsSecuredWLAN(t *testing.T) {
	ap, f := createAP(t)
	ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: instantCreateRequest()}}
	preview, err := ap.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" || preview.Steps[0].Before != nil || len(f.writes) != 0 {
		t.Fatal("staged create did not provide a read-only preview", err)
	}
	after, ok := preview.Steps[0].After.(sessionWLANState)
	if !ok || after.SSID != writeSSID || after.VLAN != 3997 || !slices.Equal(after.Bands, []wireless.Band{wireless.Band5GHz}) {
		t.Fatal("creation preview did not identify the target band and VLAN")
	}
	result, err := ap.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" || result.Steps[0].Persistence == nil ||
		result.Steps[0].Persistence.SaveMode != "separate_save" || f.commits != 1 || f.band != "5.0" || f.key != keyFixture || f.otherKey != otherRestoreKey {
		t.Fatal("staged create did not verify running state without a startup save", err)
	}
	for _, doc := range []any{preview, result} {
		body, err := json.Marshal(doc)
		if err != nil || strings.Contains(string(body), keyFixture) || strings.Contains(string(body), otherRestoreKey) {
			t.Fatal("creation reply included a private credential")
		}
	}
	var failure *wireless.Failure
	if _, err := ap.PreviewChangeSet(t.Context(), ops); !errors.As(err, &failure) || failure.ConflictReason != "ssid_already_exists" || f.commits != 1 {
		t.Fatal("duplicate staged create did not refuse the existing WLAN", err)
	}
}

func TestInstantStagedCreateRejectsStaleAndForeignPlans(t *testing.T) {
	for _, name := range []string{"missing preview", "foreign preview", "changed key", "changed VLAN", "changed step", "target created after preview", "stale native credential", "pending native edit", "lost acknowledgement"} {
		t.Run(name, func(t *testing.T) {
			ap, f := createAP(t)
			ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: instantCreateRequest()}}
			preview, err := ap.PreviewChangeSet(t.Context(), ops)
			if err != nil {
				t.Fatal(err)
			}
			expected, commits := &preview, 0
			switch name {
			case "missing preview":
				expected = nil
			case "foreign preview":
				ap, f = createAP(t)
			case "changed key":
				ops[0].Mutation.WLAN.Credentials[0].Passphrase = "Different-Fixture-Key"
			case "changed VLAN":
				*ops[0].Mutation.WLAN.VLAN = 3998
			case "changed step":
				ops[0].Step++
			case "target created after preview":
				f.band, f.key = "5.0", keyFixture
			case "stale native credential":
				f.otherKey = "Different-Fixture-Key"
			case "pending native edit":
				f.staged = []string{"foreign edit"}
			case "lost acknowledgement":
				f.failCommit, commits = true, 1
			}
			result, err := ap.CommitChangeSet(t.Context(), ops, expected)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || result.Attempted != (commits != 0) || f.commits != commits || strings.Contains(err.Error(), keyFixture) || strings.Contains(err.Error(), "Different-Fixture-Key") {
				t.Fatal("invalid create commit did not fail closed", err)
			}
			if commits == 0 && (len(f.writes) != 0 || failure.Code != "conflict") {
				t.Fatal("stale create reached native staging", err)
			}
			if commits != 0 && (failure.Code != "apply_uncertain" || len(result.Steps) != 1 || result.Steps[0].Status != "uncertain" || !f.closed) {
				t.Fatal("lost acknowledgement did not report an uncertain outcome", err)
			}
		})
	}
}

func TestInstantCreateGuardAndUncertainOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		alter      func(*instantCreateFixture, *wireless.Mutation)
		commits    int
	}{
		{"pending", "conflict", func(f *instantCreateFixture, _ *wireless.Mutation) { f.staged = []string{"foreign edit"} }, 0},
		{"orphan ACL", "conflict", func(f *instantCreateFixture, _ *wireless.Mutation) { f.deleteLeavesACL = true }, 0},
		{"unmanaged SSID", "conflict", func(f *instantCreateFixture, _ *wireless.Mutation) {
			f.networks = strings.Replace(f.networks, "Test Lab", writeSSID, 1)
			f.bss = strings.ReplaceAll(f.bss, "Test Lab", writeSSID)
		}, 0},
		{"WPA3", "unsupported", func(_ *instantCreateFixture, m *wireless.Mutation) { m.WLAN.Security = wireless.WPA3 }, 0},
		{"nonqualified band", "unsupported", func(_ *instantCreateFixture, m *wireless.Mutation) { m.WLAN.Bands = []wireless.Band{wireless.Band2GHz} }, 0},
		{"credential VLAN", "unsupported", func(_ *instantCreateFixture, m *wireless.Mutation) { m.WLAN.Credentials[0].VLAN = new(3997) }, 0},
		{"unsafe passphrase", "unsupported", func(_ *instantCreateFixture, m *wireless.Mutation) { m.WLAN.Credentials[0].Passphrase = "fixture|only" }, 0},
		{"foreign staged delta", "apply_uncertain", func(f *instantCreateFixture, _ *wireless.Mutation) { f.foreignPending = true }, 0},
		{"unrelated key changed while staging", "apply_uncertain", func(f *instantCreateFixture, _ *wireless.Mutation) {
			f.beforeStage = func(f *instantCreateFixture) { f.otherKey = "Changed-Fixture-Key" }
		}, 0},
		{"lost ack", "apply_uncertain", func(f *instantCreateFixture, _ *wireless.Mutation) { f.failCommit = true }, 1},
		{"wrong new key", "apply_uncertain", func(f *instantCreateFixture, _ *wireless.Mutation) {
			f.onCommit = func(f *instantRestoreFixture) { f.key = "Changed-Fixture-Key" }
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, f := createAP(t)
			req := instantCreateRequest()
			tc.alter(f, &req)
			result, err := ap.Mutate(t.Context(), req, true)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != tc.code || result.Applied || f.commits != tc.commits ||
				strings.Contains(err.Error(), keyFixture) || strings.Contains(err.Error(), otherRestoreKey) || strings.Contains(err.Error(), "Changed-Fixture-Key") {
				t.Fatal("creation did not fail safely with the expected outcome", err)
			}
			if tc.code == "apply_uncertain" && !f.closed || tc.code != "apply_uncertain" && len(f.writes) != 0 {
				t.Fatal("preflight reached staging, or uncertain apply left the session open")
			}
		})
	}
}
