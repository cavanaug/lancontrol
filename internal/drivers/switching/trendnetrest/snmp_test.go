package trendnetrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const testSNMPBase = "/api/system/settings/snmp"
const fixtureEngineID = "8000aca203020000000082"

func TestStockSNMPPreviewAndEnableLast(t *testing.T) {
	conn, fixture := newSNMPFixture(t)
	before, err := conn.SNMPRead.SNMPConfig(t.Context())
	if err != nil || before.Enabled || len(before.Users) != 0 {
		t.Fatalf("initial native SNMP state = %+v, %v", before, err)
	}
	intent := testSNMPIntent(&before)
	preview, err := conn.SNMPWrite.ProvisionSNMP(t.Context(), intent, false)
	if err != nil || !preview.Changed || len(fixture.writes) != 0 {
		t.Fatalf("preview: changed=%t, writes=%v, error=%v", preview.Changed, fixture.writes, err)
	}
	result, err := conn.SNMPWrite.ProvisionSNMP(t.Context(), intent, true)
	if err != nil || !result.Changed {
		t.Fatalf("apply: changed=%t, error=%v", result.Changed, err)
	}
	if !reflect.DeepEqual(fixture.writes, []string{"/users", "/groups", "/accesses", ""}) {
		t.Fatalf("requests = %v; wanted user, group, read-only access, then agent enable", fixture.writes)
	}
	visible, _ := json.Marshal(result)
	if strings.Contains(string(visible), "FixtureAuth73") || strings.Contains(string(visible), "FixturePriv52") {
		t.Fatal("result contains a passphrase")
	}
}

func TestStockSNMPRejectsLegacyEnablementAndDoesNotEnableOnFailedReadback(t *testing.T) {
	for _, mode := range []string{"legacy", "unverified access", "user request rejected", "verified-only"} {
		t.Run(mode, func(t *testing.T) {
			conn, fixture := newSNMPFixture(t)
			ctx := t.Context()
			want := switches.ErrConflict
			switch mode {
			case "legacy":
				fixture.communities = 1
			case "unverified access":
				fixture.ignoreAccess = true
				want = switches.ErrApplyUncertain
			case "user request rejected":
				fixture.rejectUser = true
				want = switches.ErrApplyUncertain
			case "verified-only":
				ctx = webmgmt.WithVerifiedOnly(ctx)
				want = switches.ErrUnsupported
			}
			_, err := conn.SNMPWrite.ProvisionSNMP(ctx, testSNMPIntent(nil), true)
			if !errors.Is(err, want) || fixture.enabled {
				t.Fatalf("got %v, enabled=%t; want %v and agent disabled", err, fixture.enabled, want)
			}
			if strings.Contains(err.Error(), "FixtureAuth73") {
				t.Fatal("native error exposed an authentication passphrase")
			}
			if (mode == "legacy" || mode == "verified-only") && len(fixture.writes) != 0 {
				t.Fatalf("preflight sent writes: %v", fixture.writes)
			}
		})
	}
}

func TestStockSNMPRejectsChangedBaselineOnApply(t *testing.T) {
	conn, fixture := newSNMPFixture(t)
	before, err := conn.SNMPRead.SNMPConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	intent := testSNMPIntent(&before)
	if _, err := conn.SNMPWrite.ProvisionSNMP(t.Context(), intent, false); err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.enabled = true
	fixture.mu.Unlock()
	if _, err := conn.SNMPWrite.ProvisionSNMP(t.Context(), intent, true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("stale SNMP candidate: %v", err)
	}
	if len(fixture.writes) != 0 {
		t.Fatalf("stale candidate sent writes: %v", fixture.writes)
	}
}

func TestStockSNMPRejectsChangedCommunityAtSameCount(t *testing.T) {
	conn, fixture := newSNMPFixture(t)
	fixture.enabled, fixture.communities, fixture.communityName = true, 1, "FixtureCommunity1"
	before, err := conn.SNMPRead.SNMPConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fixture.mu.Lock()
	fixture.communityName = "FixtureCommunity2"
	fixture.mu.Unlock()
	if _, err := conn.SNMPWrite.ProvisionSNMP(t.Context(), testSNMPIntent(&before), true); !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("changed community with the same count: %v", err)
	}
}

func TestStockSNMPReadsNumericViewMask(t *testing.T) {
	conn, fixture := newSNMPFixture(t)
	fixture.numericMask = true
	cfg, err := conn.SNMPRead.SNMPConfig(t.Context())
	if err != nil || len(cfg.Views) != 1 || cfg.Views[0].Mask != "1" {
		t.Fatalf("numeric stock view mask: %v, %v", cfg.Views, err)
	}
}

func TestStockSNMPPreservesConcurrentEngineIDChange(t *testing.T) {
	conn, fixture := newSNMPFixture(t)
	fixture.changeEngineBeforeEnable = true
	_, err := conn.SNMPWrite.ProvisionSNMP(t.Context(), testSNMPIntent(nil), true)
	if !errors.Is(err, switches.ErrApplyUncertain) || fixture.enabled ||
		!reflect.DeepEqual(fixture.writes, []string{"/users", "/groups", "/accesses"}) {
		t.Fatalf("engine ID drift: %v, enabled=%t, writes=%v", err, fixture.enabled, fixture.writes)
	}
}

func TestStockSNMPPlainHTTPBindsOnlyRead(t *testing.T) {
	conn, _ := newSNMPFixtureWithServer(t, httptest.NewServer)
	if conn.SNMPRead == nil || conn.SNMPWrite != nil {
		t.Fatal("plain HTTP must only bind native SNMP reads")
	}
}

func testSNMPIntent(before *switches.SNMPConfig) switches.SNMPProvisionIntent {
	return switches.SNMPProvisionIntent{
		Group: "monitor", User: "labpoll", ReadView: "iso",
		AuthEnv: "TEST_SNMP_AUTH", PrivacyEnv: "TEST_SNMP_PRIV", Expected: before,
	}
}

type snmpFixture struct {
	mu                                sync.Mutex
	writes                            []string
	enabled, ignoreAccess, rejectUser bool
	communities                       int
	communityName, engineID           string
	numericMask                       bool
	changeEngineBeforeEnable          bool
	users, groups, accesses           []map[string]any
}

func newSNMPFixture(t *testing.T) (*switches.Connection, *snmpFixture) {
	t.Helper()
	return newSNMPFixtureWithServer(t, httptest.NewTLSServer)
}

func newSNMPFixtureWithServer(t *testing.T, start func(http.Handler) *httptest.Server) (*switches.Connection, *snmpFixture) {
	t.Helper()
	t.Setenv("TEST_SNMP_AUTH", "FixtureAuth73")
	t.Setenv("TEST_SNMP_PRIV", "FixturePriv52")
	fixture := &snmpFixture{
		users: []map[string]any{}, groups: []map[string]any{}, accesses: []map[string]any{},
		engineID: fixtureEngineID,
	}
	status := strings.Replace(deviceInfo, `"modelName":`, fmt.Sprintf(`"macAddr":%q,"modelName":`, fixtureDeviceMAC(0x82)), 1)
	handler, _ := newFixtureHandler(t, map[string]string{
		"/":              loginPage + `<script src="` + writeBundle + `"></script>`,
		systemStatusPath: status,
	}, func(w http.ResponseWriter, r *http.Request) bool {
		suffix, ok := strings.CutPrefix(r.URL.Path, testSNMPBase)
		if !ok {
			return false
		}
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("unauthenticated SNMP configuration request")
		}
		reply := map[string]any{"errCode": 0}
		switch r.Method {
		case http.MethodGet:
			switch suffix {
			case "":
				reply["snmpGlobalConfs"] = map[string]any{"enable": fixture.enabled, "engineID": fixture.engineID}
			case "/users":
				reply["snmpUserConfs"] = fixture.users
			case "/groups":
				reply["snmpGroupConfs"] = fixture.groups
			case "/accesses":
				reply["snmpAccessConfs"] = fixture.accesses
			case "/views":
				var mask any = "1"
				if fixture.numericMask {
					mask = 1
				}
				reply["snmpViewConfs"] = []map[string]any{{"viewName": "iso", "subTreeOid": "1", "subTreeMask": mask, "viewType": "Included"}}
			case "/communities":
				rows := make([]map[string]any, fixture.communities)
				for i := range rows {
					rows[i] = map[string]any{"comName": fixture.communityName, "securityName": "legacy"}
				}
				reply["snmpComConfs"] = rows
			case "/targetaddrs":
				reply["snmpTargetAddrConfs"] = []any{}
				if fixture.changeEngineBeforeEnable && len(fixture.accesses) != 0 {
					fixture.engineID = "8000aca203020000000099"
				}
			default:
				t.Errorf("unexpected SNMP GET %s", suffix)
			}
		case http.MethodPost:
			var rows []map[string]any
			if err := json.NewDecoder(r.Body).Decode(&rows); err != nil || len(rows) != 1 {
				t.Error("SNMP setter did not submit one native row")
				http.Error(w, "invalid write", http.StatusBadRequest)
				return true
			}
			fixture.writes = append(fixture.writes, suffix)
			switch suffix {
			case "/users":
				row := rows[0]
				if row["authPassword"] != "FixtureAuth73" || row["encryptKey"] != "FixturePriv52" ||
					row["authProtocol"] != "SHA" || row["encryptProtocol"] != "AES_CFB128" ||
					row["privilegeMode"] != "Priv" || row["engineID"] != fixtureEngineID {
					t.Error("unexpected user security or engine settings")
				}
				if fixture.rejectUser {
					http.Error(w, "rejected authentication passphrase FixtureAuth73", http.StatusBadRequest)
					return true
				}
				fixture.users = rows // Model a reply that contains fields that must not be displayed.
			case "/groups":
				if rows[0]["securityMode"] != "v3" || rows[0]["securityName"] != "labpoll" {
					t.Error("unexpected group membership")
				}
				fixture.groups = rows
			case "/accesses":
				row := rows[0]
				if row["readView"] != "iso" || row["writeView"] != "" || row["notifyView"] != "" ||
					row["securityMode"] != "v3" || row["privilegeMode"] != "Priv" {
					t.Error("expected an authPriv read-only view")
				}
				if !fixture.ignoreAccess {
					fixture.accesses = rows
				}
			default:
				t.Errorf("unexpected SNMP POST %s", suffix)
			}
		case http.MethodPatch:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || suffix != "" ||
				body["engineID"] != fixtureEngineID || body["enable"] != true {
				t.Error("unexpected agent enable request")
			}
			fixture.writes = append(fixture.writes, suffix)
			fixture.enabled = true
		default:
			t.Errorf("unexpected SNMP method %s", r.Method)
		}
		json.NewEncoder(w).Encode(map[string]any{"restful_res": reply})
		return true
	})
	server := start(handler)
	t.Cleanup(server.Close)
	origin, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	driver := &device{origin: origin, client: server.Client()}
	conn, err := driver.open(t.Context(), credentials(t), []profile{withFixtureWriteDigest(profiles[0])})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn, fixture
}
