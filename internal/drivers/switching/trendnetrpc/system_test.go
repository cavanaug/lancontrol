package trendnetrpc_test

import (
	"testing"
)

func TestStockRPCSystemInfo(t *testing.T) {
	for _, model := range []string{"TEG-3284WS", "TEG-3182WS"} {
		t.Run(model, func(t *testing.T) {
			f := newRSTPFixture(t)
			if model == "TEG-3182WS" {
				f.model, f.objectID = model, "1.3.6.1.4.1.28866.2.56"
				f.ports, f.copper, f.vlanBitmap = 18, 16, "ff:ff:c0:00:00:00:00:00"
			}
			f.extraManifest = `,"chunk-2d0e53b6":"d26d2f84"`
			f.readOverrides["sysSystemInfo"] = map[string]string{
				"sysInfoDescr": f.model, "sysInfoObjectID": f.objectID,
				"sysInfoFirmwareVersion": "1.00.003", "sysInfoBootloaderVersion": f.boot,
				"sysInfoSysName": "Fixture", "sysInfoSysLocation": "", "sysInfoSysContact": "Fixture contact",
			}
			f.readOverrides["sysSystemCtrl"] = map[string]string{
				"systemSwitchBaseMacAddress": "02-00-00-00-32-84",
			}
			conn := f.open(t, false)
			if conn.SystemInfoRead == nil || conn.SystemSettingsWrite != nil {
				t.Fatalf("exact identity should have reads but no writer when the stock chunk is unavailable: %+v", conn.Services)
			}
			got, err := conn.SystemInfoRead.SystemInfo(t.Context())
			if err != nil || got.ProductName != model || got.Description != f.model ||
				got.ObjectID != f.objectID || got.BaseMAC != "02:00:00:00:32:84" ||
				got.Settings == nil || got.Settings.Name == nil || *got.Settings.Name != "Fixture" ||
				got.Settings.Location == nil || *got.Settings.Location != "" ||
				got.Settings.Contact == nil || *got.Settings.Contact != "Fixture contact" ||
				got.SerialNumber != "" || got.UptimeSeconds != nil || got.CPUUtilizationPercent != nil {
				t.Fatalf("system info = %+v, %v", got, err)
			}
		})
	}
}
