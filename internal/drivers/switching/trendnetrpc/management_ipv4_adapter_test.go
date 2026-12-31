package trendnetrpc_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cavanaug/lancontrol/internal/drivers/switching"
)

func TestTRENDnetRPCManagementIPv4ServiceBinding(t *testing.T) {
	for _, tc := range []struct {
		name                string
		verifiedOnly        bool
		matched             bool
		withPlan, withWrite bool
	}{
		{name: "stock IPv4 editor", matched: true, withPlan: true, withWrite: true},
		{name: "verified-only static address changes", matched: true, verifiedOnly: true, withPlan: true, withWrite: true},
		{name: "stock IPv4 reader without matching editor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRSTPFixture(t)
			fixture.readOverrides["sysSystemCtrl"] = map[string]string{"systemSwitchBaseMacAddress": "02-00-00-00-00-01"}
			if tc.matched {
				fixture.extraManifest = `,"chunk-56d1f948":"26d18b05"`
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.matched && r.URL.Path == "/static/js/chunk-56d1f948.26d18b05.js" {
					_, _ = io.WriteString(w, `{f3bf:function(){this.RpcFunc("CheckIPv4",o);this.RpcFunc("IpAddrModify",i,2e3);e["multiIfIpIndex"];e["multiIfIpAddrAllocMethod"];e["multiIfIpAddr"];e["multiIfIpSubnetMask"];}}`)
					return
				}
				fixture.ServeHTTP(w, r)
			}))
			defer server.Close()
			conn, err := switching.Open(t.Context(), server.URL, switching.Options{AllowHTTP: true, VerifiedOnly: tc.verifiedOnly},
				func(bool) (string, string, error) { return "fixture-user", "fixture-password", nil })
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if conn.ManagementIPv4Read == nil || (conn.ManagementIPv4Plan != nil) != tc.withPlan ||
				(conn.ManagementIPv4Write != nil) != tc.withWrite {
				t.Fatalf("reader=%t planner=%t writer=%t", conn.ManagementIPv4Read != nil, conn.ManagementIPv4Plan != nil, conn.ManagementIPv4Write != nil)
			}
		})
	}
}
