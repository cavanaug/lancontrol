package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestManagementWebReadAndMutate(t *testing.T) {
	var mu sync.Mutex
	timeout := 5
	httpEnable, httpsEnable := true, false
	writes := 0
	dropNext := false

	p := withFixtureWriteDigest(profiles[0])
	status := strings.Replace(deviceInfo, `"modelName":`, fmt.Sprintf(`"macAddr":%q,"deviceName":"Old-Name","serialNo":"FIXTURE-SERIAL","upTime":12345,"modelName":`, fixtureDeviceMAC(0x74)), 1)
	target, _ := newFixture(t, map[string]string{"/": loginPage + `<script src="` + writeBundle + `"></script>`}, func(w http.ResponseWriter, r *http.Request) bool {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/system/status":
			fmt.Fprint(w, status)
			return true
		case r.Method == http.MethodGet && r.URL.Path == sessionWebPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"restful_res": map[string]any{
					"errCode": 0,
					"webConfs": map[string]any{
						"timeout":     timeout,
						"httpEnable":  httpEnable,
						"httpsEnable": httpsEnable,
					},
				},
			})
			return true
		case r.Method == http.MethodPatch && r.URL.Path == sessionWebPath:
			writes++
			if dropNext {
				dropNext = false
				fmt.Fprint(w, `{"restful_res":{"errCode":0}}`)
				return true
			}
			var body struct {
				Timeout     *int  `json:"timeout"`
				HTTPEnable  *bool `json:"httpEnable"`
				HTTPSEnable *bool `json:"httpsEnable"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Timeout == nil || body.HTTPEnable == nil || body.HTTPSEnable == nil {
				http.Error(w, "bad body", http.StatusBadRequest)
				return true
			}
			timeout = *body.Timeout
			httpEnable = *body.HTTPEnable
			httpsEnable = *body.HTTPSEnable
			fmt.Fprint(w, `{"restful_res":{"errCode":0}}`)
			return true
		}
		return false
	})

	conn, err := connect(t.Context(), target, true, credentials(t), []profile{p})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := t.Context()

	got, err := conn.ManagementWebRead.ManagementWeb(ctx)
	if err != nil || got.IdleTimeoutMinutes != 5 || !got.DisableSupported || got.MaxIdleTimeoutMinutes != 10000 {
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
	// Apply 15 minutes and verify readback + preserved httpEnable/httpsEnable.
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &fifteen},
	}, true); err != nil || !res.Changed || writes != 1 || !httpEnable || httpsEnable {
		t.Fatalf("apply 15: res=%+v err=%v writes=%d http=%v https=%v", res, err, writes, httpEnable, httpsEnable)
	}
	// Apply 0 (disable timeout) succeeds.
	zero := 0
	if res, err = conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &zero},
	}, true); err != nil || !res.Changed || timeout != 0 {
		t.Fatalf("apply 0: res=%+v err=%v timeout=%d", res, err, timeout)
	}
	// Out-of-range rejected.
	tooBig := 10001
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &tooBig},
	}, false); !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("above max: got %v, want ErrInvalidRequest", err)
	}
	// Dropped write returns ErrApplyUncertain.
	dropNext = true
	ten := 10
	if _, err := conn.Mutate(ctx, switches.Mutation{
		Resource: "management_web", Action: "update",
		ManagementWeb: &switches.ManagementWebIntent{IdleTimeoutMinutes: &ten},
	}, true); !errors.Is(err, switches.ErrApplyUncertain) {
		t.Fatalf("dropped write: got %v, want ErrApplyUncertain", err)
	}
}
