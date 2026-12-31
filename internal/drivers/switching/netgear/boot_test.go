package netgear

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestGS308TFirmwareSelection(t *testing.T) {
	for _, tc := range []struct {
		name, target, initial, version2 string
		ignoreWrite                     bool
		want                            error
	}{
		{name: "select", target: "image2", initial: "image1", version2: "1.0.5.11"},
		{name: "cancel pending change", target: "image1", initial: "image2", version2: "1.0.5.11"},
		{name: "no-op", target: "image1", initial: "image1", version2: "1.0.5.11"},
		{name: "empty image", target: "image2", initial: "image1", want: switches.ErrConflict},
		{name: "unchanged readback", target: "image2", initial: "image1", version2: "1.0.5.11", ignoreWrite: true, want: switches.ErrApplyUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			next, writes := tc.initial, 0
			index := "0"
			if tc.target == "image2" {
				index = "1"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method + " " + r.URL.Query().Get("cmd") {
				case "GET sys_info":
					fmt.Fprint(w, `{"data":{"txtVerModelName":"GS308T","txtSwVer":"1.0.5.12"}}`)
				case "GET home_home":
					fmt.Fprint(w, `{"data":{"model":"GS308T","sysSN":"fixture-boot","xsrf":"fixture-token"}}`)
				case "GET file_dualStatus":
					row := map[string]string{"img1Ver": "1.0.5.12", "curAct": "image1", "nextAct": next}
					if tc.version2 != "" {
						row["img2Ver"] = tc.version2
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"status": []map[string]string{row}}})
				case "GET file_dualConf":
					if r.URL.Query().Get("imgName") != index {
						t.Error("did not read the target image form")
					}
					fmt.Fprint(w, `{"data":{"actImg":"image1","imgDescriptor":"fixture & backup"}}`)
				case "POST file_dualConf":
					writes++
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 {
						t.Errorf("invalid native form: %v", err)
					}
					want := url.Values{"_ds": {"1"}, "_de": {"1"}, "xsrf": {"fixture-token"},
						"imgName": {index}, "imgActive": {"on"}, "imgDescriptor": {"fixture & backup"}}
					for data := range body {
						form, err := url.ParseQuery(data)
						if err != nil || !reflect.DeepEqual(form, want) {
							t.Errorf("firmware activation form = %v, %v; want %v", form, err, want)
						}
					}
					if !tc.ignoreWrite {
						next = tc.target
					}
					fmt.Fprint(w, `{"status":"ok"}`)
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			origin, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			d := &device{origin: origin, client: server.Client(), profile: profiles[0], serial: "fixture-boot"}
			request := switches.Mutation{Resource: "boot_firmware", Action: "update",
				BootFirmware: &switches.BootSelection{NextBoot: tc.target}}
			preview, err := d.Mutate(t.Context(), request, false)
			previewErr := tc.want
			if tc.ignoreWrite {
				previewErr = nil
			}
			if !errors.Is(err, previewErr) || (err == nil && preview.Changed != (tc.target != tc.initial)) {
				t.Fatalf("preview: %+v, %v", preview, err)
			}
			mu.Lock()
			got := writes
			mu.Unlock()
			if got != 0 {
				t.Fatal("preview made a native write")
			}
			result, err := d.Mutate(t.Context(), request, true)
			if !errors.Is(err, tc.want) {
				t.Fatalf("apply: %+v, %v; want %v", result, err, tc.want)
			}
			if err == nil {
				actual, err := d.FirmwareBoot(t.Context())
				if err != nil || actual.NextBoot != tc.target || actual.Current != "image1" || !reflect.DeepEqual(result.After, actual) {
					t.Fatalf("readback: %+v, %v", actual, err)
				}
			}
		})
	}
}
