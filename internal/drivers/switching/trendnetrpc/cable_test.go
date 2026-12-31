package trendnetrpc_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestRPCCableTestAttributesExactlyOneTrigger(t *testing.T) {
	for _, tc := range []struct {
		name, port, previous, reported string
		want                           error
		writes                         int
	}{
		{name: "fresh requested port", port: "7", previous: "1", reported: "7", writes: 1},
		{name: "configured copper media only", port: "27", previous: "1", want: switches.ErrUnsupported},
		{name: "protected port", port: "1", previous: "2", want: switches.ErrConflict},
		{name: "already latest port", port: "7", previous: "7", want: switches.ErrConflict},
		{name: "stale table", port: "7", previous: "1", reported: "1", want: switches.ErrApplyUncertain, writes: 1},
		{name: "wrong port result", port: "7", previous: "1", reported: "6", want: switches.ErrApplyUncertain, writes: 1},
		{name: "duplicate pair", port: "7", previous: "1", reported: "7", want: switches.ErrApplyUncertain, writes: 1},
		{name: "lost trigger response", port: "7", previous: "1", reported: "7", want: switches.ErrApplyUncertain, writes: 1},
		{name: "3182WS stock range", port: "7", previous: "1", reported: "7", writes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-2d0e51fd":"09236a73"`
			global := map[string]string{"cableDiagTriggerIndex": tc.previous, "cableDiagLengthValue": "-1"}
			if tc.name == "3182WS stock range" {
				f.model, f.objectID, f.ports, f.copper = "TEG-3182WS", "1.3.6.1.4.1.28866.2.56", 18, 16
				f.vlanBitmap = "ff:ff:c0:00:00:00:00:00"
				f.extraManifest = `,"chunk-2d0e51fd":"29d21e6d"`
				delete(global, "cableDiagLengthValue")
				global["cableDiagLengthinRange"] = "2"
			}
			f.readOverrides["sysCableDiag"] = global
			pairs := []map[string]string{
				{"cableDiagPairIndex": "3", "cableDiagPairState": "4", "cableDiagPairLen": "12"},
				{"cableDiagPairIndex": "2", "cableDiagPairState": "2", "cableDiagPairLen": "13"},
				{"cableDiagPairIndex": "1", "cableDiagPairState": "1", "cableDiagPairLen": "0"},
				{"cableDiagPairIndex": "4", "cableDiagPairState": "5", "cableDiagPairLen": "-1"},
			}
			if tc.name == "duplicate pair" {
				pairs[0]["cableDiagPairIndex"] = "2"
			}
			f.readOverrides["cableDiagEntry"] = pairs
			f.applyNativeBatch = func(method string, rows []map[string]any) bool {
				want := []map[string]any{{"Template": "sysCableDiag", "cableDiagTriggerIndex": float64(7)}}
				if method != "CommonSet" || !reflect.DeepEqual(rows, want) {
					t.Errorf("unexpected cable test trigger: %s %v", method, rows)
				}
				global["cableDiagTriggerIndex"] = tc.reported
				return true
			}
			f.rejectNativeBatch = tc.name == "lost trigger response"
			services := f.open(t, false)
			if services.CableTest == nil {
				t.Fatal("missing qualified cable test service")
			}
			if tc.name != "3182WS stock range" && f.open(t, true).CableTest != nil {
				t.Fatal("fixture-qualified cable test advertised in verified-only mode")
			}
			result, err := services.CableTest.CableTest(t.Context(), tc.port)
			f.assertWrites(t, tc.writes)
			if !errors.Is(err, tc.want) {
				t.Fatalf("cable test: %+v, %v; want %v", result, err, tc.want)
			}
			if tc.want == nil {
				want := switches.CableTestResult{Port: "7", Pairs: []switches.CableTestPair{
					{Pair: "1", Status: "open", FaultMeters: new(float64(0))},
					{Pair: "2", Status: "short", FaultMeters: new(float64(13))},
					{Pair: "3", Status: "crosstalk", FaultMeters: new(float64(12))},
					{Pair: "4", Status: "unavailable"},
				}}
				if tc.name == "3182WS stock range" {
					want.LengthRangeMeters = &switches.CableRange{Min: 50, Max: 80}
				}
				if !reflect.DeepEqual(result, want) {
					t.Fatalf("cable test = %+v; want %+v", result, want)
				}
			}
		})
	}
}
