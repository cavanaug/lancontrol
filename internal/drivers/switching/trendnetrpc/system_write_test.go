package trendnetrpc

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestRPCSystemSettingsCommonSetAndFullReadback(t *testing.T) {
	var mu sync.Mutex
	settings := map[string]string{
		"sysInfoDescr": Model, "sysInfoObjectID": "1.3.6.1.4.1.28866.3.8",
		"sysInfoFirmwareVersion": Firmware, "sysInfoBootloaderVersion": "2.00.001",
		"sysInfoSysName": "Fixture", "sysInfoSysLocation": "Lab", "sysInfoSysContact": "Contact",
	}
	var writes []map[string]string
	diverge := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(body))
		var rpc struct {
			Method string
			Params map[string]string
		}
		if r.URL.Path != rpcPath || r.Method != http.MethodPost || err != nil ||
			form.Get("Gambit") != "fixture-token" || json.Unmarshal([]byte(form.Get("RPC")), &rpc) != nil {
			http.Error(w, "invalid RPC", http.StatusBadRequest)
			return
		}
		var result any
		switch {
		case rpc.Method == "CommonGet" && rpc.Params["Template"] == "sysSystemInfo":
			result = settings
		case rpc.Method == "CommonGet" && rpc.Params["Template"] == "sysSystemCtrl":
			result = map[string]string{"systemSwitchBaseMacAddress": "02-00-00-00-32-84"}
		case rpc.Method == "CommonSet" && rpc.Params["Template"] == "sysSystemInfo":
			writes = append(writes, rpc.Params)
			for _, key := range []string{"sysInfoSysName", "sysInfoSysLocation", "sysInfoSysContact"} {
				settings[key] = rpc.Params[key]
			}
			if diverge {
				settings["sysInfoSysLocation"] = "Wrong location"
			}
		default:
			t.Errorf("unexpected RPC: %+v", rpc)
			http.Error(w, "unexpected RPC", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": result})
	}))
	defer server.Close()
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{origin: origin, http: server.Client(), profile: &stock, systemSettingsMAC: "02:00:00:00:32:84"}
	s := &session{client: client, token: "fixture-token", profile: &stock, stock3284: true}
	ctx := t.Context()
	wantWrites := []map[string]string{{
		"Template": "sysSystemInfo", "sysInfoSysName": "Fixture", "sysInfoSysLocation": "Lab", "sysInfoSysContact": "",
	}}
	assertWrites := func(want []map[string]string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if !reflect.DeepEqual(writes, want) {
			t.Fatalf("CommonSet calls = %v, want %v", writes, want)
		}
	}
	intent := switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Contact: new("")}}
	result, err := s.mutateSystemSettings(ctx, intent, false)
	if err != nil || !result.Changed {
		t.Fatalf("preview: %+v, %v", result, err)
	}
	assertWrites(nil)
	baseline := result.Before.(switches.SystemSettings)
	intent.Expected = &baseline
	result, err = s.mutateSystemSettings(ctx, intent, true)
	if err != nil || !result.Changed {
		t.Fatalf("apply: %+v, %v", result, err)
	}
	assertWrites(wantWrites)
	if _, err = s.mutateSystemSettings(ctx, intent, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale apply: %v", err)
	}
	intent.Expected = nil
	if result, err = s.mutateSystemSettings(ctx, intent, true); err != nil || result.Changed {
		t.Fatalf("no-op: %+v, %v", result, err)
	}
	assertWrites(wantWrites)

	mu.Lock()
	diverge = true
	mu.Unlock()
	intent.Contact = new("Restored contact")
	var attempt *AttemptedError
	if _, err = s.mutateSystemSettings(ctx, intent, true); !errors.As(err, &attempt) {
		t.Fatalf("divergent readback: %v", err)
	}
	assertWrites(append(wantWrites, map[string]string{
		"Template": "sysSystemInfo", "sysInfoSysName": "Fixture", "sysInfoSysLocation": "Lab", "sysInfoSysContact": "Restored contact",
	}))
}
