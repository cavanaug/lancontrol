package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockCLIListenersPreserveIndependentSettings(t *testing.T) {
	for _, model := range []draftFixtureModel{
		{"TEG-3102WS", "v1.0R", "v1.00.16", 8, 10, "v3.01.347"},
		draftFixtureModels[0], draftFixtureModels[1], draftFixtureModels[2], draftFixtureModels[5], draftFixtureModels[6],
	} {
		t.Run(model.model, func(t *testing.T) {
			p := withFixtureWriteDigest(profileForFixture(t, model))
			overrides := model.overrides(t)
			overrides["/"] = loginPage + fmt.Sprintf(`<script src="%s"></script>`, p.writeBundle.path)

			var mu sync.Mutex
			ssh, telnet, writes := true, true, 0
			target, _ := newFixture(t, overrides, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case p.writeBundle.path:
					_, _ = w.Write([]byte(fixtureBundle))
					return true
				case "/api/system/settings/session/cli":
				default:
					return false
				}
				mu.Lock()
				defer mu.Unlock()
				if r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("unexpected unauthenticated CLI settings request")
				}
				if r.Method == http.MethodGet {
					fmt.Fprintf(w, `{"restful_res":{"errCode":0,"webConfs":{"timeout":23,"sshEnable":%t,"telnetEnable":%t}}}`, ssh, telnet)
					return true
				}
				writes++
				want := map[string]any{"sshEnable": false}
				if writes != 1 {
					want = map[string]any{"telnetEnable": false}
				}
				if model.protocol != "v3.01.372" {
					want["timeout"] = float64(23)
					want["sshEnable"] = false
					want["telnetEnable"] = writes == 1
				}
				var payload map[string]any
				if err := json.NewDecoder(r.Body).Decode(&payload); r.Method != http.MethodPatch || err != nil || !reflect.DeepEqual(payload, want) {
					t.Errorf("CLI settings write %s %+v, error=%v; want PATCH %+v", r.Method, payload, err, want)
				}
				switch writes {
				case 1:
					ssh = false
				case 2:
					telnet = false
				case 3:
					// An acknowledgement without matching settings is uncertain.
					ssh = true
				}
				fmt.Fprint(w, `{"restful_res":{"errCode":0}}`)
				return true
			})
			conn, err := connect(t.Context(), target, true, credentials(t), []profile{p})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.SSHCLIWrite == nil || conn.TelnetCLIWrite == nil {
				t.Fatal("matched stock CLI listener setters are missing")
			}
			disabled := false
			sshReq := switches.Mutation{Resource: "ssh_cli", Action: "update", SSHCLI: &switches.CLIAccessIntent{Enabled: &disabled}}
			telnetReq := switches.Mutation{Resource: "telnet_cli", Action: "update", TelnetCLI: &switches.CLIAccessIntent{Enabled: &disabled}}
			for _, tc := range []struct {
				req            switches.Mutation
				apply, changed bool
				wantWrites     int
			}{
				{sshReq, false, true, 0},
				{sshReq, true, true, 1},
				{sshReq, true, false, 1},
				{telnetReq, true, true, 2},
			} {
				result, err := conn.Mutate(t.Context(), tc.req, tc.apply)
				mu.Lock()
				count := writes
				mu.Unlock()
				if err != nil || result.Changed != tc.changed || result.After != (switches.CLIAccess{Enabled: false}) || count != tc.wantWrites {
					t.Fatalf("%s apply=%t: %+v, error=%v, writes=%d", tc.req.Resource, tc.apply, result, err, count)
				}
			}
			mu.Lock()
			telnet = true
			mu.Unlock()
			if _, err := conn.Mutate(t.Context(), telnetReq, true); !errors.Is(err, switches.ErrApplyUncertain) {
				t.Fatalf("unverified CLI listener change returned %v", err)
			}
		})
	}
}
