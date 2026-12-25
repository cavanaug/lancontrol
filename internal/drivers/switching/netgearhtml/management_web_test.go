package netgearhtml

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/cavanaug/switchctl/internal/switches"
)

func TestGS324TManagementWebReadAndMutate(t *testing.T) {
	var mu sync.Mutex
	softTo := 5
	hardTo := 24
	maxSess := 4
	admin := "Enable"
	writes := 0
	diverge := false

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
	mu.Lock()
	diverge = true
	mu.Unlock()
	ten := 10
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &ten},
	}, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("diverging readback: got %v, want ErrApplyUncertain", err)
	}
}
