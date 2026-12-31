package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestGS324TManagementWebReadAndMutate(t *testing.T) {
	var mu sync.Mutex
	softTo := 5
	hardTo := 24
	maxSess := 4
	admin := "Enable"
	writes := 0
	diverge := false
	statusReads := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<title>NETGEAR GS324T</title><form id="login-form" method="post" action="/base/cheetah_login.html">
<input type="hidden" name="CSRFToken" value="fixture-token"><input type="password" name="pwd"></form>`)
		case loginPath:
			io.WriteString(w, `<iframe name="maincontent"></iframe>`)
		case identityPath:
			io.WriteString(w, `<table><tr><td>Model Name</td><td>Software Version</td></tr>
<tr><td>GS324T</td><td>1.0.0.43</td></tr>
<tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">FIXTURESN123</td></tr></table>`)
		case statusPath:
			statusReads++
			changeSetPortStatusFixture(w, "Rack uplink")
		case httpConfigPath:
			fmt.Fprintf(w, `<form method="post" action="/httpConfiguration_rw.html">
<input type="hidden" name="CSRFToken" value="http-csrf">
<input type="radio" name="httpAdmin" value="Disable" checked="checked">
<input type="radio" name="httpAdmin" value="%s" checked>
<input type="text" name="httpSoftTimeout" value="%d">
<input type="text" name="httpHardTimeout" value="%d">
<input type="text" name="httpMaxSessions" value="%d">
</form>`, admin, softTo, hardTo, maxSess)
		case httpConfigWritePath:
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			if r.Form.Get("CSRFToken") != "http-csrf" || r.Form.Get("submt") != "16" {
				http.Error(w, "bad csrf or submt", http.StatusBadRequest)
				return
			}
			writes++
			if !diverge {
				v, err := strconv.Atoi(r.Form.Get("httpSoftTimeout"))
				if err != nil {
					http.Error(w, "bad soft timeout", http.StatusBadRequest)
					return
				}
				softTo = v
				hardTo, _ = strconv.Atoi(r.Form.Get("httpHardTimeout"))
				maxSess, _ = strconv.Atoi(r.Form.Get("httpMaxSessions"))
				admin = r.Form.Get("httpAdmin")
			}
			io.WriteString(w, `<html><body>ok</body></html>`)
		case logoutPath:
			io.WriteString(w, `logged out`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	conn, err := Connect(t.Context(), server.URL, true, func(bool) (string, string, error) {
		return "admin", "secret", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := t.Context()

	got, err := conn.ManagementWebRead.ManagementWeb(ctx)
	if err != nil || got.IdleTimeoutMinutes != 5 || !got.DisableSupported || got.MaxIdleTimeoutMinutes != 60 {
		t.Fatalf("ManagementWeb = %+v, err=%v", got, err)
	}

	// Dry-run sends zero writes.
	fifteen := 15
	res, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &fifteen},
	}, false)
	if err != nil || !res.Changed || writes != 0 {
		t.Fatalf("dry-run: res=%+v err=%v writes=%d", res, err, writes)
	}

	// Apply 15 minutes and verify hardTo/maxSess/admin preserved.
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &fifteen},
	}, true); err != nil || !res.Changed || writes != 1 || softTo != 15 || hardTo != 24 || maxSess != 4 || admin != "Enable" {
		t.Fatalf("apply 15: res=%+v err=%v writes=%d soft=%d hard=%d max=%d admin=%q", res, err, writes, softTo, hardTo, maxSess, admin)
	}

	// Apply 0 (disable timeout).
	zero := 0
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &zero},
	}, true); err != nil || !res.Changed || softTo != 0 {
		t.Fatalf("apply 0: res=%+v err=%v soft=%d", res, err, softTo)
	}

	// Above max rejected.
	tooBig := 61
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &tooBig},
	}, false); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("above max: got %v, want ErrInvalidRequest", err)
	}

	// Diverging readback returns ErrApplyUncertain.
	op := readsnapshot.Scope(ctx)
	if _, err := conn.Status.PortStatus(op); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	diverge = true
	mu.Unlock()
	ten := 10
	if _, err := conn.Mutate(op, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &ten},
	}, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("diverging readback: got %v, want ErrApplyUncertain", err)
	}
	if _, err := conn.Status.PortStatus(op); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if statusReads != 2 || writes != 3 {
		t.Fatalf("status reads = %d, writes = %d, want 2 independent status reads and 3 writes", statusReads, writes)
	}
}

func TestGS324TManagementWebChangeSet(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	var mu sync.Mutex
	softTo := 5
	hardTo := 24
	maxSess := 4
	admin := "Enable"
	tokenSeq := 0
	lastToken := ""
	writes := 0
	diverge := false
	serial := "FIXTURESN456"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<title>NETGEAR GS324T</title><form id="login-form" method="post" action="/base/cheetah_login.html">
<input type="hidden" name="CSRFToken" value="fixture-token"><input type="password" name="pwd"></form>`)
		case loginPath:
			io.WriteString(w, `<iframe name="maincontent"></iframe>`)
		case identityPath:
			fmt.Fprintf(w, `<table><tr><td>Model Name</td><td>Software Version</td></tr>
<tr><td>GS324T</td><td>1.0.0.43</td></tr>
<tr><td aid="1_10_1_left">Serial Number</td><td aid="1_10_1_right">%s</td></tr></table>`, serial)
		case httpConfigPath:
			tokenSeq++
			lastToken = fmt.Sprintf("http-csrf-%d", tokenSeq)
			fmt.Fprintf(w, `<form method="post" action="/httpConfiguration_rw.html">
<input type="hidden" name="CSRFToken" value="%s">
<input type="radio" name="httpAdmin" value="Disable" checked="checked">
<input type="radio" name="httpAdmin" value="%s" checked>
<input type="text" name="httpSoftTimeout" value="%d">
<input type="text" name="httpHardTimeout" value="%d">
<input type="text" name="httpMaxSessions" value="%d">
</form>`, lastToken, admin, softTo, hardTo, maxSess)
		case httpConfigWritePath:
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			if r.Form.Get("CSRFToken") != lastToken || r.Form.Get("submt") != "16" {
				http.Error(w, "bad csrf or submt", http.StatusBadRequest)
				return
			}
			writes++
			if !diverge {
				v, err := strconv.Atoi(r.Form.Get("httpSoftTimeout"))
				if err != nil {
					http.Error(w, "bad soft timeout", http.StatusBadRequest)
					return
				}
				softTo = v
				hardTo, _ = strconv.Atoi(r.Form.Get("httpHardTimeout"))
				maxSess, _ = strconv.Atoi(r.Form.Get("httpMaxSessions"))
				admin = r.Form.Get("httpAdmin")
			}
			io.WriteString(w, `<html><body>ok</body></html>`)
		case logoutPath:
			io.WriteString(w, `logged out`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	creds := func(bool) (string, string, error) { return "admin", "secret", nil }
	ctx := t.Context()

	// Verified-only mode must not advertise ChangeSet or ManagementWebChangeSet.
	verifiedConn, err := Connect(webmgmt.WithVerifiedOnly(ctx), server.URL, true, creds)
	if err != nil {
		t.Fatal(err)
	}
	if verifiedConn.ChangeSet != nil || verifiedConn.ManagementWebChangeSet {
		verifiedConn.Close()
		t.Fatalf("verified-only bound ChangeSet=%v ManagementWebChangeSet=%t",
			verifiedConn.ChangeSet != nil, verifiedConn.ManagementWebChangeSet)
	}
	verifiedConn.Close()

	conn, err := Connect(ctx, server.URL, true, creds)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.ChangeSet == nil || conn.ManagementWebWrite == nil || !conn.ManagementWebChangeSet {
		t.Fatalf("services: ChangeSet=%v ManagementWebWrite=%v ManagementWebChangeSet=%t",
			conn.ChangeSet != nil, conn.ManagementWebWrite != nil, conn.ManagementWebChangeSet)
	}

	mkOp := func(step, minutes int) changeset.Operation[switches.Mutation] {
		return changeset.Operation[switches.Mutation]{
			Step: step,
			Mutation: switches.Mutation{
				Resource:      "management_web",
				Action:        "update",
				ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &minutes},
			},
		}
	}

	// Reject out-of-range, duplicate, force, and wrong action during preview.
	if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{mkOp(1, 61)}); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("above max preview = %v, want ErrInvalidRequest", err)
	}
	if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{mkOp(1, 10), mkOp(2, 15)}); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("duplicate preview = %v, want ErrUnsupported", err)
	}
	forced := mkOp(1, 10)
	forced.Force = true
	if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{forced}); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("force preview = %v, want ErrUnsupported", err)
	}
	badAction := mkOp(1, 10)
	badAction.Mutation.Action = "create"
	if _, err := conn.ChangeSet.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{badAction}); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("bad action preview = %v, want ErrUnsupported", err)
	}

	// Preview planned change (5 -> 15) sends zero writes.
	ops := []changeset.Operation[switches.Mutation]{mkOp(1, 15)}
	preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
	if err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	wantBefore := switches.ManagementWeb{IdleTimeoutMinutes: 5, MinIdleTimeoutMinutes: 1, MaxIdleTimeoutMinutes: 60, DisableSupported: true}
	wantAfter := switches.ManagementWeb{IdleTimeoutMinutes: 15, MinIdleTimeoutMinutes: 1, MaxIdleTimeoutMinutes: 60, DisableSupported: true}
	if len(preview.Steps) != 1 || preview.Steps[0].Step != 1 || preview.Steps[0].Status != "planned" ||
		preview.Steps[0].Before != wantBefore || preview.Steps[0].After != wantAfter ||
		preview.Steps[0].Persistence != nil || len(preview.Steps[0].Warnings) == 0 || writes != 0 {
		t.Fatalf("unexpected preview = %+v (writes=%d)", preview, writes)
	}

	// Stale baseline: external softTimeout drift between preview and commit.
	mu.Lock()
	softTo = 12
	mu.Unlock()
	if res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview); !errors.Is(err, switches.ErrConflict) || res.Attempted || writes != 0 {
		t.Fatalf("stale softTimeout commit = %+v, %v (writes=%d), want ErrConflict", res, err, writes)
	}

	// Stale baseline: external hardTimeout drift (even when softTimeout matches) is rejected.
	mu.Lock()
	softTo = 5
	hardTo = 48
	mu.Unlock()
	if res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview); !errors.Is(err, switches.ErrConflict) || res.Attempted || writes != 0 {
		t.Fatalf("stale hardTimeout commit = %+v, %v (writes=%d), want ErrConflict", res, err, writes)
	}

	// Altered draft against original preview is rejected.
	mu.Lock()
	hardTo = 24
	mu.Unlock()
	if res, err := conn.ChangeSet.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{mkOp(1, 20)}, &preview); !errors.Is(err, switches.ErrConflict) || res.Attempted || writes != 0 {
		t.Fatalf("altered draft commit = %+v, %v (writes=%d), want ErrConflict", res, err, writes)
	}

	// Guarded commit verifies the apply lock is held and commits cleanly with rotating CSRF tokens.
	guarded, ok := conn.ChangeSet.(changeset.GuardedService[switches.Mutation])
	if !ok {
		t.Fatal("missing GuardedService on GS324T ChangeSet")
	}
	guardRan := false
	res, err := guarded.CommitGuardedChangeSet(ctx, ops, &preview, func(context.Context) error {
		guardRan = true
		lock, lockErr := lockWrite(serial)
		if lockErr == nil {
			lock.Close()
		}
		if !errors.Is(lockErr, switches.ErrConflict) {
			t.Errorf("guard ran without apply lock: %v", lockErr)
		}
		return nil
	})
	if err != nil || !guardRan || !res.Attempted || len(res.Steps) != 1 ||
		res.Steps[0].Status != "verified" || res.Steps[0].Before != wantBefore || res.Steps[0].After != wantAfter ||
		res.Steps[0].Persistence == nil || res.Steps[0].Persistence.SaveMode != "unknown" ||
		writes != 1 || softTo != 15 || hardTo != 24 || maxSess != 4 || admin != "Enable" {
		t.Fatalf("commit = %+v, err=%v guardRan=%t writes=%d state=(%d,%d,%d,%q)",
			res, err, guardRan, writes, softTo, hardTo, maxSess, admin)
	}

	// Independent readback confirms new timeout.
	fresh, err := conn.ManagementWebRead.ManagementWeb(ctx)
	if err != nil || fresh != wantAfter {
		t.Fatalf("readback = %+v, %v; want %+v", fresh, err, wantAfter)
	}

	// No-op reapply: preview and commit both report unchanged with zero additional writes.
	noopPreview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
	if err != nil || len(noopPreview.Steps) != 1 || noopPreview.Steps[0].Status != "unchanged" ||
		noopPreview.Steps[0].Before != wantAfter || noopPreview.Steps[0].After != wantAfter ||
		noopPreview.Steps[0].Persistence != nil || len(noopPreview.Steps[0].Warnings) != 0 {
		t.Fatalf("noop preview = %+v, err=%v", noopPreview, err)
	}
	noopRes, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &noopPreview)
	if err != nil || noopRes.Attempted || len(noopRes.Steps) != 1 || noopRes.Steps[0].Status != "unchanged" ||
		noopRes.Steps[0].Persistence != nil || writes != 1 {
		t.Fatalf("noop commit = %+v, err=%v writes=%d", noopRes, err, writes)
	}

	// Disable (0 minutes) works through ChangeSet.
	disableOps := []changeset.Operation[switches.Mutation]{mkOp(2, 0)}
	disablePreview, err := conn.ChangeSet.PreviewChangeSet(ctx, disableOps)
	if err != nil || len(disablePreview.Steps) != 1 || disablePreview.Steps[0].Status != "planned" {
		t.Fatalf("disable preview = %+v, err=%v", disablePreview, err)
	}
	disableRes, err := conn.ChangeSet.CommitChangeSet(ctx, disableOps, &disablePreview)
	if err != nil || !disableRes.Attempted || disableRes.Steps[0].Status != "verified" || softTo != 0 || writes != 2 {
		t.Fatalf("disable commit = %+v, err=%v softTo=%d writes=%d", disableRes, err, softTo, writes)
	}

	// Diverging readback reports ErrApplyUncertain with uncertain status and attempted=true.
	mu.Lock()
	diverge = true
	mu.Unlock()
	divergeOps := []changeset.Operation[switches.Mutation]{mkOp(3, 25)}
	divergePreview, err := conn.ChangeSet.PreviewChangeSet(ctx, divergeOps)
	if err != nil {
		t.Fatal(err)
	}
	divergeRes, err := conn.ChangeSet.CommitChangeSet(ctx, divergeOps, &divergePreview)
	if !errors.Is(err, switches.ErrApplyUncertain) || !divergeRes.Attempted || len(divergeRes.Steps) != 1 ||
		divergeRes.Steps[0].Status != "uncertain" || divergeRes.Steps[0].Persistence == nil ||
		divergeRes.Steps[0].Persistence.SaveMode != "unknown" {
		t.Fatalf("diverging commit = %+v, err=%v", divergeRes, err)
	}
}

func TestGS324TMixedVLANAndManagementWebChangeSet(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	base := isolatedCapabilityFixture("ChangeSetWeb")

	var mu sync.Mutex
	softTo := 5
	writes := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/ipConfiguration.html", pvidPath, pvidPath + "/a1", vlanPath:
			mirrorGuardFixture(w, r, false, false, false)
		case statusPath:
			changeSetPortStatusFixture(w, "Rack 2 uplink")
		case httpConfigPath:
			fmt.Fprintf(w, `<form method="post" action="/httpConfiguration_rw.html">
<input type="hidden" name="CSRFToken" value="http-csrf">
<input type="radio" name="httpAdmin" value="Disable" checked="checked">
<input type="radio" name="httpAdmin" value="Enable" checked>
<input type="text" name="httpSoftTimeout" value="%d">
<input type="text" name="httpHardTimeout" value="24">
<input type="text" name="httpMaxSessions" value="4">
</form>`, softTo)
		case httpConfigWritePath:
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			v, err := strconv.Atoi(r.Form.Get("httpSoftTimeout"))
			if err != nil {
				http.Error(w, "bad soft timeout", http.StatusBadRequest)
				return
			}
			writes++
			softTo = v
			io.WriteString(w, `<html><body>ok</body></html>`)
		default:
			base.serve(t, w, r)
		}
	}))
	defer server.Close()

	ctx := t.Context()
	conn, err := Connect(ctx, server.URL, true, func(bool) (string, string, error) {
		return "", "fixture-password", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	fifteen := 15
	ops := []changeset.Operation[switches.Mutation]{
		{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: &switches.VLANIntent{ID: 1, Name: new("Default")}}},
		{Step: 2, Mutation: switches.Mutation{Resource: "management_web", Action: "update", ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &fifteen}}},
		changeSetPortOperation(3, switches.InterfaceIntent{Port: "g20", Description: new("Rack 2 uplink")}),
	}

	preview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
	if err != nil || len(preview.Steps) != 3 ||
		preview.Steps[0].Status != "unchanged" || preview.Steps[1].Status != "planned" || preview.Steps[2].Status != "unchanged" || writes != 0 {
		t.Fatalf("mixed preview = %+v, err=%v writes=%d", preview, err, writes)
	}

	res, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &preview)
	if err != nil || !res.Attempted || len(res.Steps) != 3 ||
		res.Steps[0].Status != "unchanged" || res.Steps[1].Status != "verified" || res.Steps[2].Status != "unchanged" ||
		writes != 1 || softTo != 15 {
		t.Fatalf("mixed commit = %+v, err=%v writes=%d softTo=%d", res, err, writes, softTo)
	}

	// Reapply is a clean no-op across all three steps.
	reapplyPreview, err := conn.ChangeSet.PreviewChangeSet(ctx, ops)
	if err != nil || reapplyPreview.Steps[0].Status != "unchanged" || reapplyPreview.Steps[1].Status != "unchanged" || reapplyPreview.Steps[2].Status != "unchanged" {
		t.Fatalf("mixed reapply preview = %+v, err=%v", reapplyPreview, err)
	}
	reapplyRes, err := conn.ChangeSet.CommitChangeSet(ctx, ops, &reapplyPreview)
	if err != nil || reapplyRes.Attempted || writes != 1 {
		t.Fatalf("mixed reapply commit = %+v, err=%v writes=%d", reapplyRes, err, writes)
	}
}
