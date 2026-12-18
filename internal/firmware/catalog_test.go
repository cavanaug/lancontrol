package firmware

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestDecodeCatalogSeparatesQualifiedAndVendorVersions(t *testing.T) {
	const doc = `{
		"schema_version": 1,
		"openwrt": {"version":"25.12.6","source":"https://downloads.openwrt.org/releases/","checked_on":"2026-12-17"},
		"switches": [
			{"vendor":"TRENDnet","model":"TEG-3102WS","hardware":"v1.0R","qualified_firmware":"v1.00.16",
			 "latest_vendor_release":{"version":"v1.00.17","source":"https://example.test/firmware","checked_on":"2026-12-17"}},
			{"vendor":"TRENDnet","model":"TEG-3102WS","hardware":"v2.0R",
			 "latest_vendor_release":{"version":"v2.00.01","source":"https://example.test/firmware","checked_on":"2026-12-17"}}
		]
	}`
	catalog, err := decodeCatalog(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.check("TRENDnet", "TEG-3102WS", "v1.0R", "v1.00.16"); err != nil {
		t.Fatalf("qualified firmware: %v", err)
	}
	for _, tc := range []struct{ hardware, release string }{
		{"v1.0R", "v1.00.17"},
		{"v2.0R", "v2.00.01"},
	} {
		if err := catalog.check("TRENDnet", "TEG-3102WS", tc.hardware, tc.release); !errors.Is(err, errUnqualified) {
			t.Errorf("vendor release %s (%s) should not qualify: %v", tc.release, tc.hardware, err)
		}
	}
}

func TestDecodeCatalogRejectsInvalidFile(t *testing.T) {
	const release = `"openwrt":{"version":"25.12.6","source":"https://downloads.openwrt.org/releases/","checked_on":"2026-12-17"}`
	const entry = `{"vendor":"TRENDnet","model":"TEG-3102WS","hardware":"v1.0R","qualified_firmware":"v1.00.16"}`
	for _, tc := range []struct{ doc, want string }{
		{`{"schema_version":2,` + release + `,"switches":[` + entry + `]}`, "schema version"},
		{`{"schema_version":1,` + release + `,"switches":[` + entry + `,` + entry + `]}`, "duplicate"},
		{`{"schema_version":1,` + release + `,"switches":[]}`, "no switch entries"},
		{`{"schema_version":1,` + release + `,"switches":[` + entry + `]} {}`, "trailing data"},
	} {
		if _, err := decodeCatalog(tc.doc); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("decode %s: %v, want %q", tc.doc, err, tc.want)
		}
	}
}

func TestDecodeCatalogFrontPanels(t *testing.T) {
	const catalogHeader = `{
		"schema_version":1,
		"openwrt":{"version":"25.12.6","source":"https://downloads.openwrt.org/releases/","checked_on":"2026-12-17"},
		"switches":[{"vendor":"NETGEAR","model":"GS308T","hardware":"v1","qualified_firmware":"1.0.5.12"}],
		"front_panels":[`
	const model = `{"vendor":"NETGEAR","models":["GS308T"],"rates_mbps":[100,1000],`
	const banks = `"banks":[{"first":1,"last":4},{"first":5,"last":8}]}`
	for _, tc := range []struct{ name, entries, wantError string }{
		{"valid", model + banks, ""},
		{"duplicate model", model + banks + `,{"vendor":"netgear","models":["gs308t"],"rates_mbps":[1000],` + banks, "duplicate front panel"},
		{"overlapping banks", model + `"banks":[{"first":1,"last":4},{"first":4,"last":8}]}`, "overlapping"},
		{"invalid rows", model + `"banks":[{"first":1,"last":8,"rows":"middle"}]}`, "rows"},
		{"split outside chassis", model + `"split_after_columns":9,` + banks, "split"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeCatalog(catalogHeader + tc.entries + `]}`)
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("decode error = %v, want %q", err, tc.wantError)
			}
		})
	}
}

func TestCatalogChecksExactTPLinkBuild(t *testing.T) {
	for _, tc := range []struct {
		hardware, running string
		want, outdated    bool
	}{
		{"4.0", "1.0.0 Build 20211021 Rel.58928", true, false},
		{"4.0", "1.0.0 Build 20210930 Rel.99999", false, true},
		{"4.0", "1.0.0 Build 20211021 Rel.9000", false, true},
		{"4.0", "1.0.0 Build 20211022 Rel.00001", false, false},
		{"4.0", "1.0.0 beta", false, false},
		{"5.0", "1.0.0 Build 20210930 Rel.99999", false, false},
	} {
		err := Check("TP-Link", "TL-SG108E", tc.hardware, tc.running)
		var outdated *Outdated
		if (err == nil) != tc.want || errors.As(err, &outdated) != tc.outdated {
			t.Errorf("hardware %s, firmware %s: %v", tc.hardware, tc.running, err)
		}
	}
}

func TestOpenWrtAdvisoryUsesStableRelease(t *testing.T) {
	latestOpenWrtRelease := deviceCatalog.openWrtRelease
	for _, tc := range []struct {
		running, want string
	}{
		{latestOpenWrtRelease, ""},
		{"24.10.8", "upgrade to OpenWrt " + latestOpenWrtRelease},
		{"25.12.10", "Check the OpenWrt release index"},
		{"SNAPSHOT", "Check the OpenWrt release index"},
	} {
		var out bytes.Buffer
		WarnOpenWrt(WithWarningOutput(t.Context(), &out), tc.running)
		if tc.want == "" && out.Len() != 0 || tc.want != "" && !strings.Contains(out.String(), tc.want) {
			t.Errorf("release %s: warning = %q, want %q", tc.running, out.String(), tc.want)
		}
	}
}
