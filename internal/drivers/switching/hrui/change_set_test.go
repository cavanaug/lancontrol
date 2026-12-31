package hrui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gofrs/flock"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func vlanAndPVIDChanges() []changeset.Operation[switches.Mutation] {
	name, ports, pvid := "Lab", []string{"3"}, 120
	return []changeset.Operation[switches.Mutation]{
		{Step: 4, Mutation: switches.Mutation{Resource: "vlan", Action: "create",
			VLAN: &switches.VLANIntent{ID: 120, Name: &name, Untagged: &ports}}},
		{Step: 7, Mutation: switches.Mutation{Resource: "interface", Action: "update",
			Interface: &switches.InterfaceIntent{Port: "3", PVID: &pvid}}},
	}
}

func TestStockSODOLAChangeSetBinding(t *testing.T) {
	for _, tc := range []struct {
		name         string
		verifiedOnly bool
	}{
		{name: "default"},
		{name: "verified-only", verifiedOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &writeSwitch{profile: sodolaWriteFixture, pvid: 1, admission: "All"}
			server := httptest.NewServer(http.HandlerFunc(fixture.serve))
			t.Cleanup(server.Close)
			ctx := t.Context()
			if tc.verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
				return "lab-admin", "demo", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Close)
			want := switches.Identity{Brand: "SODOLA", Model: "SL-SWTGW218AS", Hardware: "V1.1", Firmware: "V1.9"}
			if conn.Draft || conn.Session.Identity() != want {
				t.Fatalf("stock identity = %+v, draft = %t; want %+v, not draft", conn.Session.Identity(), conn.Draft, want)
			}
			if conn.VLAN == nil || conn.PortVLAN == nil || conn.VLANEdit == nil || conn.PortEdit == nil ||
				conn.VLANWrite == nil || conn.InterfaceWrite == nil || conn.ManagementIPv4Read == nil ||
				conn.ManagementIPv4Plan == nil || conn.ManagementIPv4Write == nil || conn.Backup == nil {
				t.Fatal("stock profile lost an independent reader, writer, or backup binding")
			}
			if tc.verifiedOnly {
				if conn.ChangeSet != nil || conn.AccessVLANChangeSet != nil {
					t.Error("verified-only exposes a batch writer on stock SODOLA")
				}
			} else if conn.ChangeSet == nil {
				t.Error("default policy did not bind the fixture-qualified change set")
			} else if preview, err := conn.ChangeSet.PreviewChangeSet(ctx, vlanAndPVIDChanges()); err != nil ||
				len(preview.Steps) != 2 || preview.Steps[0].Status != "planned" || preview.Steps[1].Status != "planned" {
				t.Errorf("default change-set preview = %+v, %v", preview, err)
			}
			if posts, _ := fixture.inspect(); posts != 0 {
				t.Errorf("policy check sent %d native writes", posts)
			}
		})
	}
}

func TestChangeSetProjectsCreatedVLANBeforePVID(t *testing.T) {
	conn, fixture := writeConnectionFixture(t)
	if conn.ChangeSet == nil {
		t.Fatal("SODOLA profile did not bind the change-set service")
	}
	ops := vlanAndPVIDChanges()
	if _, err := conn.InterfaceWrite.Mutate(t.Context(), ops[1].Mutation, false); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("one-shot plan accepted an absent PVID VLAN: %v", err)
	}
	preview, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 2 || preview.Steps[0].Step != 4 || preview.Steps[1].Step != 7 ||
		preview.Steps[0].Status != "planned" || preview.Steps[1].Status != "planned" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	if posts, _ := fixture.inspect(); posts != 0 {
		t.Fatalf("preview sent %d writes", posts)
	}
	wantVLAN := switches.VLAN{ID: 120, Name: "Lab", Tagged: []string{}, Untagged: []string{"3"}}
	if preview.Steps[0].Before != nil || !reflect.DeepEqual(preview.Steps[0].After, wantVLAN) {
		t.Fatalf("VLAN preview = %+v", preview.Steps[0])
	}
	port, ok := preview.Steps[1].After.(switches.Interface)
	if !ok || port.Port != "3" || port.PVID == nil || *port.PVID != 120 || port.Admission != "all" {
		t.Fatalf("PVID preview = %+v", preview.Steps[1])
	}
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 2 {
		t.Fatalf("commit = %+v, %v", result, err)
	}
	for _, step := range result.Steps {
		if step.Status != "verified" || step.Persistence == nil ||
			step.Persistence.SaveMode != "unknown" {
			t.Fatalf("step = %+v", step)
		}
	}
	if posts, name := fixture.inspect(); posts != 2 || name != "Lab" {
		t.Fatalf("got %d writes and VLAN name %q", posts, name)
	}
	result, err = conn.ChangeSet.CommitChangeSet(t.Context(), ops[1:], nil)
	if err != nil || result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "unchanged" ||
		result.Steps[0].Persistence != nil {
		t.Fatalf("no-op PVID commit = %+v, %v", result, err)
	}
	if posts, _ := fixture.inspect(); posts != 2 {
		t.Fatalf("no-op commit increased writes to %d", posts)
	}
}

func TestChangeSetRejectsInvalidLaterStepBeforeAnyWrite(t *testing.T) {
	conn, fixture := writeConnectionFixture(t)
	if conn.ChangeSet == nil {
		t.Fatal("SODOLA profile did not bind the change-set service")
	}
	ops := vlanAndPVIDChanges()
	// Tagged membership cannot satisfy the later PVID step.
	ops[0].Mutation.VLAN.Tagged, ops[0].Mutation.VLAN.Untagged = ops[0].Mutation.VLAN.Untagged, nil
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, nil)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted || len(result.Steps) != 2 ||
		result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
		t.Fatalf("invalid dependent commit = %+v, %v", result, err)
	}
	if posts, _ := fixture.inspect(); posts != 0 {
		t.Fatalf("invalid change set sent %d writes", posts)
	}
}

func TestChangeSetRejectsStalePreview(t *testing.T) {
	conn, fixture := writeConnectionFixture(t)
	if conn.ChangeSet == nil {
		t.Fatal("SODOLA profile did not bind the change-set service")
	}
	ops := vlanAndPVIDChanges()
	preview, err := conn.ChangeSet.PreviewChangeSet(t.Context(), ops)
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.admission = "Tag-only"
	fixture.mu.Unlock()
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), ops, &preview)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted {
		t.Fatalf("stale commit = %+v, %v", result, err)
	}
	if posts, _ := fixture.inspect(); posts != 0 {
		t.Fatalf("stale change set sent %d writes", posts)
	}
}

func TestChangeSetReportsEarlierVerifiedStepOnLaterFailure(t *testing.T) {
	for _, tc := range []struct {
		name               string
		replaceAfterVLAN   bool
		ignorePortWrite    bool
		wantStatus         string
		wantPosts          int
		wantPersistAttempt bool
	}{
		{name: "identity changes between writes", replaceAfterVLAN: true, wantStatus: "failed_before_write", wantPosts: 1},
		{name: "second write does not take effect", ignorePortWrite: true, wantStatus: "uncertain", wantPosts: 2, wantPersistAttempt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, fixture := openWriteFixture(t, &writeSwitch{profile: sodolaWriteFixture, pvid: 1, admission: "All",
				replaceAfterVLAN: tc.replaceAfterVLAN, ignorePortWrite: tc.ignorePortWrite})
			if conn.ChangeSet == nil {
				t.Fatal("SODOLA profile did not bind the change-set service")
			}
			result, err := conn.ChangeSet.CommitChangeSet(t.Context(), vlanAndPVIDChanges(), nil)
			if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || len(result.Steps) != 2 ||
				result.Steps[0].Status != "verified" || result.Steps[0].Persistence == nil ||
				result.Steps[1].Status != tc.wantStatus || (result.Steps[1].Persistence != nil) != tc.wantPersistAttempt {
				t.Fatalf("commit = %+v, %v", result, err)
			}
			if posts, name := fixture.inspect(); posts != tc.wantPosts || name != "Lab" {
				t.Fatalf("got %d writes and VLAN name %q", posts, name)
			}
		})
	}
}

func TestChangeSetStopsWhenVLANWriteUnexpectedlyChangesPVID(t *testing.T) {
	conn, fixture := openWriteFixture(t, &writeSwitch{profile: sodolaWriteFixture, pvid: 1, admission: "All", alterAfterVLAN: true})
	if conn.ChangeSet == nil {
		t.Fatal("SODOLA profile did not bind the change-set service")
	}
	result, err := conn.ChangeSet.CommitChangeSet(t.Context(), vlanAndPVIDChanges(), nil)
	if !errors.Is(err, switches.ErrApplyUncertain) || !result.Attempted || len(result.Steps) != 2 ||
		result.Steps[0].Status != "uncertain" || result.Steps[1].Status != "not_attempted" {
		t.Fatalf("commit = %+v, %v", result, err)
	}
	if posts, name := fixture.inspect(); posts != 1 || name != "Lab" {
		t.Fatalf("got %d writes and VLAN name %q", posts, name)
	}
}

func TestChangeSetUsesLegacySODOLAApplyLock(t *testing.T) {
	conn, fixture := writeConnectionFixture(t)
	writer, ok := conn.ChangeSet.(changeSetWriter)
	if !ok {
		t.Fatal("SODOLA profile did not bind the change-set service")
	}
	dir := t.TempDir()
	// Confirm that a lock held by another writer rejects the whole draft.
	lock := flock.New(filepath.Join(dir, "sodola-apply.lock"))
	locked, err := lock.TryLock()
	if err != nil || !locked {
		t.Fatalf("take legacy lock: %t, %v", locked, err)
	}
	t.Cleanup(func() { _ = lock.Unlock() })
	result, err := writer.commitChangeSet(t.Context(), vlanAndPVIDChanges(), nil, dir)
	if !errors.Is(err, switches.ErrConflict) || result.Attempted {
		t.Fatalf("locked commit = %+v, %v", result, err)
	}
	if posts, _ := fixture.inspect(); posts != 0 {
		t.Fatalf("locked change set sent %d writes", posts)
	}
}

func TestChangeSetUnqualifiedOnDraftProfiles(t *testing.T) {
	for _, profile := range draftWriteFixtures {
		t.Run(profile.model, func(t *testing.T) {
			conn, _ := openWriteFixture(t, &writeSwitch{profile: profile, pvid: 1, admission: "All"})
			if !conn.Draft || conn.ChangeSet != nil || conn.VLANWrite == nil || conn.InterfaceWrite == nil {
				t.Fatalf("draft or writer services changed: draft %t, session %v, VLAN writer %v, interface writer %v",
					conn.Draft, conn.ChangeSet, conn.VLANWrite, conn.InterfaceWrite)
			}
		})
	}
}
