package trendnetrpc_test

import (
	"errors"
	"maps"
	"strconv"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockRPCGlobalLLDPWrite(t *testing.T) {
	for _, fault := range []string{"", "timer changed", "port changed", "port missing"} {
		t.Run(fault, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := newRSTPFixture(t)
			f.extraManifest = `,"chunk-6870a5fc":"b22c0576"`
			global := map[string]string{"lldpSysStatus": "2", "lldpMsgTxInterval": "45",
				"lldpMsgTxHoldMultiplier": "5", "lldpReinitDelay": "3", "lldpTxDelay": "2"}
			ports := make([]map[string]string, 28)
			for i := range ports {
				ports[i] = map[string]string{"lldpPortConfigPortNum": strconv.Itoa(i + 1),
					"lldpPortConfigSubtype": "1", "lldpPortConfigAdminStatus": "3", "lldpPortConfigTLVsTxEnable": "00"}
			}
			f.readOverrides["lldpSystem"] = global
			f.readOverrides["lldpPortConfigEntry"] = ports
			if fault == "port missing" {
				f.readOverrides["lldpPortConfigEntry"] = ports[:27]
			}
			f.applyLayer2 = func(fields map[string]string) bool {
				if !maps.Equal(fields, map[string]string{"Template": "lldpSystem", "lldpSysStatus": "1"}) {
					t.Errorf("incorrect LLDP write: %v", fields)
					return false
				}
				global["lldpSysStatus"] = "1"
				switch fault {
				case "timer changed":
					global["lldpMsgTxInterval"] = "30"
				case "port changed":
					ports[6]["lldpPortConfigAdminStatus"] = "4"
				}
				return true
			}
			conn := f.open(t, true)
			request := switches.Mutation{Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{Enabled: new(true)}}
			preview, err := conn.Mutate(t.Context(), request, false)
			if fault == "port missing" {
				var conflict *switches.ConflictError
				if !errors.As(err, &conflict) || conflict.Reason != "lldp_port_settings_incomplete" {
					t.Fatalf("incomplete port preview: %+v, %v", preview, err)
				}
				f.assertWrites(t, 0)
				return
			}
			if err != nil || !preview.Changed || !preview.After.(switches.LLDPConfig).Enabled {
				t.Fatalf("preview: %+v, %v", preview, err)
			}
			f.assertWrites(t, 0)
			result, err := conn.Mutate(t.Context(), request, true)
			if fault != "" {
				if !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("expected uncertain apply, got %+v, %v", result, err)
				}
			} else {
				want := switches.LLDPConfig{Enabled: true, AdvertisementIntervalSeconds: 45, HoldMultiplier: 5, ReinitDelaySeconds: 3, TransmitDelaySeconds: 2}
				if err != nil || !result.Changed || result.After != want {
					t.Fatalf("apply: %+v, %v", result, err)
				}
				result, err = conn.Mutate(t.Context(), request, true)
				if err != nil || result.Changed {
					t.Fatalf("repeat apply: %+v, %v", result, err)
				}
			}
			f.assertWrites(t, 1)
		})
	}
}

func TestStockRPCLLDPWriterRequiresQualifiedBoot(t *testing.T) {
	f := newRSTPFixture(t)
	f.boot = "2.00.002"
	f.extraManifest = `,"chunk-6870a5fc":"b22c0576"`
	conn := f.open(t, true)
	request := switches.Mutation{Resource: "lldp", Action: "update", LLDP: &switches.LLDPIntent{Enabled: new(true)}}
	_, err := conn.Mutate(t.Context(), request, false)
	var unsupported *switches.WriteUnavailableError
	if conn.LLDPRead == nil || conn.LLDPWrite != nil || !errors.As(err, &unsupported) || unsupported.Reason != "writer_unqualified" {
		t.Fatalf("different boot unexpectedly qualified: read=%t write=%t error=%v", conn.LLDPRead != nil, conn.LLDPWrite != nil, err)
	}
	f.assertWrites(t, 0)
}
