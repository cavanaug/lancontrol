package switchcli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTRENDnetVisualReusesQualifiedReadSession(t *testing.T) {
	t.Setenv("SWITCHCTL_PASSWORD", "fixture-password")
	for _, tc := range []struct {
		name, stpMode string
		failLLDP      bool
		wantLLDP      int32
	}{
		{name: "RSTP with a neighbor", stpMode: "1", wantLLDP: 1},
		{name: "unavailable LLDP", stpMode: "1", failLLDP: true, wantLLDP: 1},
		{name: "disabled RSTP", stpMode: "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newAPITRENDnet(t)
			fixture.lagDescriptions = map[int]string{}
			var logins, logouts, identities, lldpReads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				result := func(data any) {
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": data})
				}
				switch r.URL.Path {
				case "/iss/specific/web_login_data.js":
					logins.Add(1)
				case "/wmi/logout":
					logouts.Add(1)
				case "/iss/specific/phyInfEntry.js":
					ports := make([]map[string]string, 0, 28)
					for port := 1; port <= 28; port++ {
						link := "2"
						if port == 2 || port == 7 {
							link = "1"
						}
						ports = append(ports, map[string]string{"phyInfIndex": strconv.Itoa(port),
							"phyInfportDescription": "", "phyInfAdminStatus": "1", "phyInfLinkStatus": link})
					}
					result(ports)
					return
				case "/iss/specific/rpc.js":
					raw, err := io.ReadAll(r.Body)
					form, formErr := url.ParseQuery(string(raw))
					var request struct {
						Method string
						Params struct{ Template string }
					}
					if err != nil || formErr != nil || form.Get("Gambit") != "fixture-session-token" ||
						json.Unmarshal([]byte(form.Get("RPC")), &request) != nil || request.Method != "CommonGet" {
						t.Error("unexpected native request")
						http.Error(w, "invalid request", http.StatusBadRequest)
						return
					}
					r.Body = io.NopCloser(bytes.NewReader(raw))
					switch request.Params.Template {
					case "sysSystemInfo":
						identities.Add(1)
					case "stpProtocolSetting":
						result(map[string]string{"stpStatus": tc.stpMode, "stpVersion": "2", "stpRootPort": "2"})
						return
					case "stpPortConfigurationEntry":
						ports := make([]map[string]string, 0, 28)
						for port := 1; port <= 28; port++ {
							role := "4"
							if port == 2 {
								role = "3"
							}
							ports = append(ports, map[string]string{"stpPort": strconv.Itoa(port),
								"stpPortState": "5", "stpPortRole": role})
						}
						result(ports)
						return
					case "lldpRemEntry":
						lldpReads.Add(1)
						if tc.failLLDP {
							http.Error(w, "unavailable", http.StatusServiceUnavailable)
							return
						}
						result([]map[string]string{{"lldpRemLocalPortNum": "7", "lldpRemChassisId": "fixture", "lldpRemPortId": "1"}})
						return
					}
				}
				fixture.ServeHTTP(w, r)
			}))
			defer server.Close()

			var out bytes.Buffer
			err := run(t.Context(), []string{"command", "--host", server.URL, "--username", "fixture-user",
				"--verified-only", "show", "visual"}, os.Stdin, &out, io.Discard)
			if err != nil || !strings.Contains(out.String(), "TEG-3284WS") {
				t.Fatalf("front panel did not render: %v", err)
			}
			if strings.Contains(out.String(), "▲ 02 ▲") != (tc.stpMode == "1") ||
				strings.Contains(out.String(), "▼ 07 ▼") != (tc.wantLLDP > 0 && !tc.failLLDP) {
				t.Fatal("front panel has incorrect topology markings")
			}
			if logins.Load() != 2 || logouts.Load() != 2 || identities.Load() != 2 {
				t.Errorf("expected discovery and one qualified visual read: logins=%d logouts=%d identity reads=%d",
					logins.Load(), logouts.Load(), identities.Load())
			}
			if lldpReads.Load() != tc.wantLLDP {
				t.Errorf("LLDP reads = %d; want %d", lldpReads.Load(), tc.wantLLDP)
			}
		})
	}
}
