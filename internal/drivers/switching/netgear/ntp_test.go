package netgear

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS308TNTPActivationPreservesPeersAndClockSettings(t *testing.T) {
	var mu sync.Mutex
	var rows []map[string]any
	var writes int
	active := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		command := r.URL.Query().Get("cmd")
		if r.Method == http.MethodGet {
			switch command {
			case "home_home":
				fmt.Fprint(w, `{"data":{"model":"GS308T","sysSN":"fixture-ntp-activate","xsrf":"fixture-token"}}`)
			case "sys_info":
				fmt.Fprint(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12"}}`)
			case "time_time":
				mode := 0
				poll := ""
				if active {
					mode, poll = 1, `,"uniPollInterval":6,"uniPollTimeout":5,"uniPollRetry":1`
				}
				fmt.Fprintf(w, `{"data":{"type":%d,"sntpMode":0,"sntpPort":123,"broadcastPollInterval":7,"tzName":"TST","tzDiff":-330%s}}`, mode, poll)
			case "time_sntp":
				fmt.Fprint(w, `{"data":{"servers":`)
				json.NewEncoder(w).Encode(append([]map[string]any{}, rows...))
				fmt.Fprint(w, `}}`)
			case "time_dls":
				fmt.Fprint(w, `{"data":{"type":0,"name":"TST","offset":0,"status":0}}`)
			default:
				http.NotFound(w, r)
			}
			return
		}
		writes++
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload) != 1 {
			t.Errorf("SNTP write form: %v", err)
		}
		for body := range payload {
			form, _ := url.ParseQuery(body)
			switch command {
			case "time_sntpAdd":
				rows = append(rows, map[string]any{
					"ip": form.Get("ip"), "type": json.Number(form.Get("type")),
					"port": json.Number(form.Get("port")), "pri": json.Number(form.Get("pri")), "ver": json.Number(form.Get("ver")),
				})
			case "time_time":
				const expected = "_de=1&_ds=1&broadcastPollInterval=7&sntpMode=0&sntpPort=123&type=1&tzHours=-5&tzMin=30&tzName=TST&uniPollInterval=6&uniPollRetry=1&uniPollTimeout=5&xsrf=fixture-token"
				if form.Encode() != expected {
					t.Errorf("activation form = %s; want %s", form.Encode(), expected)
				}
				active = true
			default:
				t.Errorf("unexpected write %s", command)
			}
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	defer server.Close()
	endpoint, _ := url.Parse(server.URL)
	d := &device{origin: endpoint, client: server.Client(), profile: profiles[0], serial: "fixture-ntp-activate"}
	activation := switches.NTPIntent{Mode: "unicast"}
	var guard *switches.NTPGuard
	if _, err := d.MutateNTP(t.Context(), activation, true); !errors.As(err, &guard) || guard.Reason != "ntp_primary_required" {
		t.Fatalf("activation with no primary: %v", err)
	}
	peers := []switches.NTPServer{
		{Host: "192.0.2.10", Port: 123, Priority: 1, Version: 4},
		{Host: "time.example.test", Port: 123, Priority: 2, Version: 4},
		{Host: "192.0.2.20", Port: 124, Priority: 3, Version: 3},
	}
	for i := range peers {
		result, err := d.MutateNTP(t.Context(), switches.NTPIntent{Add: &peers[i]}, true)
		after, ok := result.After.(switches.NTPConfig)
		if err != nil || !ok || after.Mode != "local" || !slices.Equal(after.Servers, peers[:i+1]) {
			t.Fatalf("add peer %d: %+v, %v", i, result, err)
		}
	}
	for i, apply := range []bool{false, true, true} {
		result, err := d.MutateNTP(t.Context(), activation, apply)
		after, ok := result.After.(switches.NTPConfig)
		mu.Lock()
		count := writes
		mu.Unlock()
		if err != nil || !ok || after.Mode != "unicast" || after.PollIntervalSeconds != 64 ||
			!slices.Equal(after.Servers, peers) || result.Changed != (i < 2) || count != 3+min(i, 1) {
			t.Fatalf("step %d: %+v, %v; writes = %d", i, result, err, count)
		}
	}
}

func TestGS308TNTPServerRoundTrip(t *testing.T) {
	const host = "192.0.2.20"
	var mu sync.Mutex
	rows := `[]`
	writes := 0
	omitTimezone := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		command := r.URL.Query().Get("cmd")
		if r.Method == http.MethodGet {
			switch command {
			case "home_home":
				fmt.Fprint(w, `{"data":{"model":"GS308T","sysSN":"fixture-ntp","xsrf":"fixture-token"}}`)
			case "sys_info":
				fmt.Fprint(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12"}}`)
			case "time_time":
				clock := `{"data":{"type":0,"sntpMode":0,"sntpPort":123,"broadcastPollInterval":6,"tzName":""`
				if !omitTimezone || writes < 3 {
					clock += `,"tzDiff":0`
				}
				fmt.Fprint(w, clock+`}}`)
			case "time_sntp":
				fmt.Fprintf(w, `{"data":{"servers":%s,"statuss":[]}}`, rows)
			case "time_dls":
				fmt.Fprint(w, `{"data":{"type":0,"name":"","offset":0,"status":0}}`)
			default:
				http.NotFound(w, r)
			}
			return
		}
		writes++
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload) != 1 {
			t.Errorf("SNTP write form: %v", err)
		}
		for body := range payload {
			form, _ := url.ParseQuery(body)
			switch command {
			case "time_sntpAdd":
				if form.Get("ip") != host || form.Get("type") != "0" || form.Get("pri") != "1" ||
					form.Get("port") != "123" || form.Get("ver") != "4" {
					t.Errorf("invalid SNTP Add form: %v", form)
				}
				rows = `[{"ip":"` + host + `","type":0,"port":123,"pri":1,"ver":4}]`
			case "time_sntpDel":
				if form.Get("selEntry") != "1" || form.Get("ip") != "" {
					t.Errorf("delete must select the server priority: %v", form)
				}
				rows = `[]`
			default:
				t.Errorf("unexpected write %s", command)
			}
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	defer server.Close()
	endpoint, _ := url.Parse(server.URL)
	d := &device{origin: endpoint, client: server.Client(), profile: profiles[0], serial: "fixture-ntp"}
	for index, intent := range []switches.NTPIntent{
		{Add: &switches.NTPServer{Host: host}},
		{Remove: host},
	} {
		for _, apply := range []bool{false, true} {
			result, err := d.MutateNTP(t.Context(), intent, apply)
			if err != nil || !result.Changed {
				t.Fatalf("apply=%t: %v, %v", apply, result, err)
			}
			mu.Lock()
			got := writes
			mu.Unlock()
			want := index
			if apply {
				want++
			}
			if got != want {
				t.Fatalf("apply=%t: writes=%d, want %d", apply, got, want)
			}
		}
	}
	mu.Lock()
	omitTimezone = true
	mu.Unlock()
	if _, err := d.MutateNTP(t.Context(), switches.NTPIntent{Add: &switches.NTPServer{Host: host}}, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("acknowledged write with incomplete clock readback returned %v", err)
	}
}
