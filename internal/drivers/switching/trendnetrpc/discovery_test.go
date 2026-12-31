package trendnetrpc_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cavanaug/lancontrol/internal/drivers/switching"
)

func TestRPCDiscoveryReusesQualifiedIdentityAndBaseMAC(t *testing.T) {
	for _, tc := range []struct {
		name         string
		verifiedOnly bool
		uptime       any
		wantChange   bool
		wantReboot   bool
	}{
		{name: "full stock profile", uptime: "123456", wantChange: true, wantReboot: true},
		{name: "missing uptime", wantChange: true},
		{name: "malformed uptime", uptime: "invalid", wantChange: true},
		{name: "zero uptime", uptime: "0", wantChange: true},
		{name: "out-of-range uptime", uptime: "4294967296", wantChange: true},
		{name: "verified only", verifiedOnly: true, uptime: 123456, wantReboot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRSTPFixture(t)
			fixture.extraManifest = `,"chunk-56d1f948":"26d18b05"`
			identity := map[string]any{
				"sysInfoDescr": fixture.model, "sysInfoFirmwareVersion": "1.00.003", "sysInfoObjectID": fixture.objectID,
				"sysInfoBootloaderVersion": fixture.boot,
			}
			if tc.uptime != nil {
				identity["sysInfoUpTime"] = tc.uptime
			}
			fixture.readOverrides["sysSystemInfo"] = identity
			var macReads, identityReads atomic.Int32
			fixture.readPage = func(template string, _, _ int) any {
				switch template {
				case "sysSystemCtrl":
					macReads.Add(1)
				case "sysSystemInfo":
					identityReads.Add(1)
				}
				return nil
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/static/js/chunk-56d1f948.26d18b05.js" {
					_, _ = io.WriteString(w, `f3bf:function RpcFunc("CheckIPv4", RpcFunc("IpAddrModify", "multiIfIpIndex" "multiIfIpAddrAllocMethod" "multiIfIpAddr" "multiIfIpSubnetMask"`)
					return
				}
				fixture.ServeHTTP(w, r)
			}))
			defer server.Close()

			conn, err := switching.Open(t.Context(), server.URL, switching.Options{VerifiedOnly: tc.verifiedOnly},
				func(bool) (string, string, error) { return "fixture-user", "fixture-password", nil })
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.ManagementIPv4Read == nil || conn.ManagementIPv4Plan == nil || conn.ManagementIPv4Write == nil ||
				(conn.ChangeSet != nil) != tc.wantChange || (conn.Reboot != nil) != tc.wantReboot ||
				conn.StartupSave == nil || conn.StartupConfigRead == nil {
				t.Fatal("discovery did not preserve the expected profile capabilities")
			}
			if tc.verifiedOnly && (conn.ConfigBootWrite != nil || conn.FirmwareBootWrite != nil) {
				t.Fatal("verified-only discovery advertised fixture-only boot selector writes")
			}
			if got := macReads.Load(); got != 1 {
				t.Errorf("discovery read the base MAC %d times; want 1", got)
			}
			if got := identityReads.Load(); got != 1 {
				t.Errorf("discovery read the authenticated identity %d times; want 1", got)
			}
		})
	}
}
