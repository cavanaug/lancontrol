package netgear

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS308TManagementWebReadAndMutate(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	session := base64.StdEncoding.EncodeToString(append(bytes.Repeat([]byte("a"), 32), []byte("10001"+key.N.Text(16))...))

	var mu sync.Mutex
	admin, softTo, hardTo, maxSess := 1, 5, 24, 4
	writes := 0
	diverge := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		cmd := r.URL.Query().Get("cmd")
		switch {
		case r.Method == http.MethodGet && cmd == "home_login":
			io.WriteString(w, `{"data":{"model":"GS308T","title":"NETGEAR GS308T"}}`)
		case r.Method == http.MethodPost && cmd == "home_loginAuth":
			io.WriteString(w, `{"authId":42}`)
		case r.Method == http.MethodPost && cmd == "home_loginStatus":
			fmt.Fprintf(w, `{"data":{"status":"ok","firstLogin":false,"sess":%q}}`, session)
		case r.Method == http.MethodGet && cmd == "home_home":
			io.WriteString(w, `{"data":{"model":"GS308T","sysSN":"FIXTURE-GS308T","xsrf":"fixture-token-123","ports":[
				{"port":"g1"},{"port":"g2"},{"port":"g3"},{"port":"g4"},{"port":"g5"},{"port":"g6"},{"port":"g7"},{"port":"g8"},
				{"port":"l1"},{"port":"l2"},{"port":"l3"},{"port":"l4"},{"port":"l5"},{"port":"l6"},{"port":"l7"},{"port":"l8"},{"port":"All"}]}}`)
		case r.Method == http.MethodGet && cmd == "sys_info":
			io.WriteString(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12","txtBootVer":"1.0.0.1","sysSN":"FIXTURE-GS308T"}}`)
		case r.Method == http.MethodGet && cmd == httpAccessCommand:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"admin":       admin,
					"softTo":      softTo,
					"softTo_min":  0,
					"softTo_max":  60,
					"hardTo":      hardTo,
					"hardTo_min":  0,
					"hardTo_max":  168,
					"maxSess":     maxSess,
					"maxSess_min": 1,
					"maxSess_max": 4,
				},
			})
		case r.Method == http.MethodPost && cmd == httpAccessCommand:
			body, _ := io.ReadAll(r.Body)
			form, err := url.ParseQuery(string(body))
			if err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			writes++
			if !diverge {
				softTo, _ = strconv.Atoi(form.Get("softTo"))
				hardTo, _ = strconv.Atoi(form.Get("hardTo"))
				maxSess, _ = strconv.Atoi(form.Get("maxSess"))
				admin, _ = strconv.Atoi(form.Get("admin"))
			}
			io.WriteString(w, `{"status":"ok"}`)
		case r.Method == http.MethodPost && cmd == "home_logout":
			io.WriteString(w, `{"status":"ok"}`)
		default:
			io.WriteString(w, `{"data":{}}`)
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

	// Apply 15 minutes and confirm hardTo/maxSess/admin preserved.
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &fifteen},
	}, true); err != nil || !res.Changed || writes != 1 || softTo != 15 || hardTo != 24 || maxSess != 4 || admin != 1 {
		t.Fatalf("apply 15: res=%+v err=%v writes=%d soft=%d hard=%d max=%d admin=%d", res, err, writes, softTo, hardTo, maxSess, admin)
	}

	// Apply 0 (disable).
	zero := 0
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &zero},
	}, true); err != nil || !res.Changed || softTo != 0 {
		t.Fatalf("apply 0: res=%+v err=%v soft=%d", res, err, softTo)
	}

	// Out of range rejected.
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
