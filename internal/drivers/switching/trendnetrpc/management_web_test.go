package trendnetrpc

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestManagementWebReadAndMutate(t *testing.T) {
	var mu sync.Mutex
	timeout := "10"
	writes := 0
	diverge := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(body))
		if r.URL.Path != rpcPath || r.Method != http.MethodPost || err != nil || form.Get("Gambit") != "fixture-token" {
			http.Error(w, "invalid RPC", http.StatusBadRequest)
			return
		}
		var raw struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal([]byte(form.Get("RPC")), &raw) != nil {
			http.Error(w, "bad rpc json", http.StatusBadRequest)
			return
		}
		var result any
		switch raw.Method {
		case "CommonGet":
			var p map[string]string
			_ = json.Unmarshal(raw.Params, &p)
			switch p["Template"] {
			case "sysSystemCtrl":
				result = map[string]string{
					"systemSwitchBaseMacAddress":   "02-00-00-00-32-84",
					"systemWebAutoTimeoutInterval": timeout,
				}
			default:
				http.Error(w, "unexpected template", http.StatusBadRequest)
				return
			}
		case "BatchPost":
			var rows []map[string]any
			if err := json.Unmarshal(raw.Params, &rows); err != nil || len(rows) != 1 || rows[0]["FuncName"] != "UserInterfaceSet" {
				http.Error(w, "unexpected BatchPost", http.StatusBadRequest)
				return
			}
			writes++
			if !diverge {
				timeout = rows[0]["systemWebAutoTimeoutInterval"].(string)
			}
			result = []any{}
		default:
			http.Error(w, "unexpected method", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": result})
	}))
	defer server.Close()

	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{
		origin:           origin,
		http:             server.Client(),
		profile:          &stock,
		managementWebMAC: "02:00:00:00:32:84",
	}
	s := &session{client: client, token: "fixture-token", profile: &stock, stock3284: true}
	ctx := t.Context()

	got, err := s.readManagementWeb(ctx)
	if err != nil || got.IdleTimeoutMinutes != 10 || got.MinIdleTimeoutMinutes != 3 || got.MaxIdleTimeoutMinutes != 60 || got.DisableSupported {
		t.Fatalf("readManagementWeb = %+v, err=%v", got, err)
	}

	// Range and disable checks.
	zero, two, sixtyOne := 0, 2, 61
	if _, err := client.MutateManagementWeb(ctx, switches.ManagementWebIntent{IdleTimeoutMinutes: &zero}, false); !errors.Is(err, switches.ErrUnsupported) {
		t.Fatalf("zero timeout: got %v, want ErrUnsupported", err)
	}
	if _, err := client.MutateManagementWeb(ctx, switches.ManagementWebIntent{IdleTimeoutMinutes: &two}, false); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("below min timeout: got %v, want ErrInvalidIntent", err)
	}
	if _, err := client.MutateManagementWeb(ctx, switches.ManagementWebIntent{IdleTimeoutMinutes: &sixtyOne}, false); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("above max timeout: got %v, want ErrInvalidIntent", err)
	}

	// Direct session write + readback + uncertain mismatch.
	twenty := 20
	res, err := s.mutateManagementWeb(ctx, switches.ManagementWebIntent{IdleTimeoutMinutes: &twenty}, false)
	if err != nil || !res.Changed || writes != 0 {
		t.Fatalf("dry-run: res=%+v err=%v writes=%d", res, err, writes)
	}
	res, err = s.mutateManagementWeb(ctx, switches.ManagementWebIntent{IdleTimeoutMinutes: &twenty}, true)
	if err != nil || !res.Changed || writes != 1 || timeout != "20" {
		t.Fatalf("apply 20: res=%+v err=%v writes=%d timeout=%q", res, err, writes, timeout)
	}
	// No-op reapply sends zero writes.
	res, err = s.mutateManagementWeb(ctx, switches.ManagementWebIntent{IdleTimeoutMinutes: &twenty}, true)
	if err != nil || res.Changed || writes != 1 {
		t.Fatalf("noop 20: res=%+v err=%v writes=%d", res, err, writes)
	}
	// Diverging readback returns *AttemptedError (mapped to ErrApplyUncertain).
	mu.Lock()
	diverge = true
	mu.Unlock()
	thirty := 30
	var attempt *AttemptedError
	if _, err := s.mutateManagementWeb(ctx, switches.ManagementWebIntent{IdleTimeoutMinutes: &thirty}, true); !errors.As(err, &attempt) {
		t.Fatalf("diverging readback: got %v, want *AttemptedError", err)
	}
}
