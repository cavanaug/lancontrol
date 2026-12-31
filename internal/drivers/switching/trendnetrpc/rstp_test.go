package trendnetrpc_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cavanaug/lancontrol/internal/drivers/switching"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestStockRPCGlobalRSTPServices(t *testing.T) {
	for _, tc := range []struct {
		name              string
		verifiedOnly      bool
		change            func(*rstpFixture)
		canRead, canWrite bool
	}{
		{name: "exact", canRead: true, canWrite: true},
		{name: "verified only", verifiedOnly: true, canRead: true, canWrite: true},
		{name: "unverified boot", verifiedOnly: true, change: func(f *rstpFixture) { f.boot = "2.00.002" }, canRead: true},
		{name: "different boot", change: func(f *rstpFixture) { f.boot = "2.00.002" }, canRead: true, canWrite: true},
		{name: "different model", change: func(f *rstpFixture) { f.model = "TEG-3284WS-OTHER" }},
		{name: "different STP page", change: func(f *rstpFixture) { f.chunk = "deadbeef" }, canRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			if tc.change != nil {
				tc.change(f)
			}
			conn := f.open(t, tc.verifiedOnly)
			if (conn.RSTPConfigRead != nil) != tc.canRead || (conn.RSTPConfigWrite != nil) != tc.canWrite ||
				conn.RSTPPortWrite != nil || conn.Draft || conn.WriteCapabilityError != nil {
				t.Fatalf("unexpected capabilities: read=%t write=%t port write=%t draft=%t error=%v",
					conn.RSTPConfigRead != nil, conn.RSTPConfigWrite != nil, conn.RSTPPortWrite != nil, conn.Draft, conn.WriteCapabilityError)
			}
			if tc.canRead {
				got, err := conn.RSTPConfigRead.RSTPConfig(t.Context())
				want := switches.RSTPConfig{Protocol: "rstp", Priority: 40960, MaxAgeSeconds: 21,
					HelloTimeSeconds: 3, ForwardDelaySeconds: 16, TransmitHoldCount: 7}
				if err != nil || got != want {
					t.Fatalf("global configuration = %+v, %v; want %+v", got, err, want)
				}
			}
			f.assertWrites(t, 0)
		})
	}
}

func TestStockRPCGlobalRSTPApply(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newRSTPFixture(t)
	conn := f.open(t, true)
	writer := f.writer(t, conn)
	enabled, rstp := true, "rstp"
	intent := switches.RSTPIntent{Enabled: &enabled, Protocol: &rstp}
	preview, err := writer.MutateRSTP(t.Context(), intent, false)
	if err != nil || !preview.Changed {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	f.assertWrites(t, 0)

	for _, wantEnabled := range []bool{true, false} {
		intent.Enabled = &wantEnabled
		if !wantEnabled {
			intent.Protocol = nil
		}
		result, err := writer.MutateRSTP(t.Context(), intent, true)
		before, beforeOK := result.Before.(switches.RSTPConfig)
		after, afterOK := result.After.(switches.RSTPConfig)
		if err != nil || !result.Changed || !beforeOK || !afterOK || before.Enabled == wantEnabled || after.Enabled != wantEnabled ||
			after.Protocol != "rstp" || after.Priority != 40960 || after.HelloTimeSeconds != 3 || after.TransmitHoldCount != 7 {
			t.Fatalf("apply enabled=%t: %+v, %v", wantEnabled, result, err)
		}
	}
	writes := f.assertWrites(t, 2)
	want := map[string]string{
		"FuncName": "STPProtocol_Set", "stpStatus": "1", "stpVersion": "2", "stpBridgePriority": "40960",
		"stpBridgeMaxAge": "21", "stpBridgeHelloTime": "3", "stpBridgeForwardDelay": "16", "stpTxHoldCount": "7",
	}
	if !maps.Equal(writes[0], want) {
		t.Fatalf("enable payload = %v; want %v", writes[0], want)
	}
	want["stpStatus"] = "2"
	if !maps.Equal(writes[1], want) {
		t.Fatalf("disable payload = %v; want %v", writes[1], want)
	}
	result, err := writer.MutateRSTP(t.Context(), intent, true)
	if err != nil || result.Changed {
		t.Fatalf("no-op = %+v, %v", result, err)
	}
	f.assertWrites(t, 2)
}

func TestStockRPCGlobalRSTPLiveMaintenance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name, link, effect string
		expected           []string
		wantErr            error
		writes             int
	}{
		{name: "exact live set", link: "1", expected: []string{"7"}, writes: 1},
		{name: "unexpected live port", link: "1", expected: []string{"8"}, wantErr: switches.ErrConflict},
		{name: "missing live port", link: "2", expected: []string{"7"}, wantErr: switches.ErrConflict},
		{name: "unknown link", link: "0", expected: []string{"7"}, wantErr: switches.ErrConflict},
		{name: "late link drop", link: "1", effect: "late drop", expected: []string{"7"}, wantErr: switches.ErrConflict},
		{name: "link drop after apply", link: "1", effect: "wrong link", expected: []string{"7"}, wantErr: switches.ErrApplyUncertain, writes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.link, f.effect = tc.link, tc.effect
			writer := f.writer(t, f.open(t, false))
			enabled := true
			result, err := writer.MutateRSTP(t.Context(), switches.RSTPIntent{Enabled: &enabled, ExpectedLivePorts: &tc.expected}, true)
			if !errors.Is(err, tc.wantErr) || tc.wantErr == nil && !result.Changed {
				t.Fatalf("apply result = %+v, %v; want error %v", result, err, tc.wantErr)
			}
			f.assertWrites(t, tc.writes)
		})
	}
}

func TestStockRPCGlobalRSTPLiveNoOpRejectsLinkMismatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newRSTPFixture(t)
	f.config["stpStatus"] = "1"
	writer := f.writer(t, f.open(t, false))
	enabled, live := true, []string{"7"}
	_, err := writer.MutateRSTP(t.Context(), switches.RSTPIntent{Enabled: &enabled, ExpectedLivePorts: &live}, true)
	if !errors.Is(err, switches.ErrConflict) {
		t.Fatalf("no-op apply error = %v; want live link conflict", err)
	}
	f.assertWrites(t, 0)
}

func TestStockRPCGlobalRSTPRefusesBeforeWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		name   string
		change func(*rstpFixture, *switches.RSTPIntent)
		want   string
	}{
		{"active link", func(f *rstpFixture, _ *switches.RSTPIntent) { f.link = "1" }, "live ports: [7]"},
		{"unknown link", func(f *rstpFixture, _ *switches.RSTPIntent) { f.link = "0" }, "port 7"},
		{"late link change", func(f *rstpFixture, _ *switches.RSTPIntent) { f.lateLink = true }, "live ports: [7]"},
		{"BPDU passthrough enabled", func(f *rstpFixture, _ *switches.RSTPIntent) { f.bpdu = "1" }, "BPDU passthrough is enabled"},
		{"BPDU passthrough missing", func(f *rstpFixture, _ *switches.RSTPIntent) { f.bpdu = "" }, "BPDU passthrough is unknown"},
		{"LAG configured without members", func(f *rstpFixture, _ *switches.RSTPIntent) { f.lagMode = "3" }, "LAG 1"},
		{"unknown LAG mode", func(f *rstpFixture, _ *switches.RSTPIntent) { f.lagMode = "" }, "LAG 1"},
		{"disabled LAG still has members", func(f *rstpFixture, _ *switches.RSTPIntent) { f.lagMembers = "02:00:00:00:00:00:00:00" }, "LAG 1"},
		{"no mode change", func(f *rstpFixture, _ *switches.RSTPIntent) { f.config["stpVersion"] = "3" }, "already selected"},
		{"stale baseline", func(_ *rstpFixture, i *switches.RSTPIntent) { i.Expected = &switches.RSTPConfig{Protocol: "rstp"} }, "restage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			enabled, rstp := true, "rstp"
			intent := switches.RSTPIntent{Enabled: &enabled, Protocol: &rstp}
			tc.change(f, &intent)
			writer := f.writer(t, f.open(t, false))
			_, err := writer.MutateRSTP(t.Context(), intent, true)
			if !errors.Is(err, switches.ErrConflict) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("apply error = %v, want a conflict mentioning %q", err, tc.want)
			}
			f.assertWrites(t, 0)
		})
	}
}

func TestStockRPCGlobalRSTPReportsNativePrerequisites(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*rstpFixture)
	}{
		{"missing TC Protect", "rstp_native_prerequisite", func(f *rstpFixture) {
			delete(f.config, "stpBridgeTcProtect")
		}},
		{"missing port configuration", "rstp_native_prerequisite", func(f *rstpFixture) {
			f.readOverrides["stpPortConfigurationEntry"] = []string{}
		}},
		{"invalid startup image", "rstp_startup_backup_required", func(f *rstpFixture) {
			f.effect = "invalid startup image"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRSTPFixture(t)
			tc.change(f)
			writer := f.writer(t, f.open(t, true))
			_, err := writer.MutateRSTP(t.Context(), switches.RSTPIntent{Enabled: new(true)}, false)
			var conflict *switches.ConflictError
			if !errors.As(err, &conflict) || conflict.Reason != tc.reason {
				t.Fatalf("preview error = %v, want %q", err, tc.reason)
			}
			f.assertWrites(t, 0)
		})
	}
}

func TestStockRPCGlobalRSTPRequiresVerifiedReadback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, effect := range []string{"reject", "ignore", "wrong timer", "wrong TC Protect", "wrong port priority", "wrong BPDU", "wrong VLAN", "lost readback"} {
		t.Run(effect, func(t *testing.T) {
			f := newRSTPFixture(t)
			f.effect = effect
			writer := f.writer(t, f.open(t, false))
			enabled := true
			_, err := writer.MutateRSTP(t.Context(), switches.RSTPIntent{Enabled: &enabled}, true)
			if !errors.Is(err, switches.ErrApplyUncertain) {
				t.Fatalf("apply error = %v, want uncertain outcome", err)
			}
			f.assertWrites(t, 1)
		})
	}
}

func TestStockRPCGlobalRSTPChecksCancellationAfterSending(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := newRSTPFixture(t)
	f.interruptWrite = func(r *http.Request) {
		cancel()
		<-r.Context().Done()
	}
	writer := f.writer(t, f.open(t, false))
	enabled := true
	_, err := writer.MutateRSTP(ctx, switches.RSTPIntent{Enabled: &enabled}, true)
	if !errors.Is(err, switches.ErrApplyUncertain) || !errors.Is(err, context.Canceled) {
		t.Fatalf("apply error = %v, want uncertain cancellation", err)
	}
	f.assertWrites(t, 1)
}

func TestStockRPCGlobalRSTPRefusesBridgeEdits(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newRSTPFixture(t)
	writer := f.writer(t, f.open(t, false))
	enabled, priority := true, 32768
	_, err := writer.MutateRSTP(t.Context(), switches.RSTPIntent{Enabled: &enabled, Priority: &priority}, true)
	if !errors.Is(err, switches.ErrInvalidRequest) {
		t.Fatalf("bridge edit error = %v, want invalid request", err)
	}
	f.assertWrites(t, 0)
}

type rstpFixture struct {
	mu                                          sync.Mutex
	key                                         []byte
	model, boot, objectID, chunk, physicalChunk string
	ports, copper                               int
	vlanBitmap                                  string
	link, bpdu, effect                          string
	bpduByPort                                  map[int]string
	lagMode, lagMembers                         string
	lagActive, admission, ingress               string
	portAdmission                               map[int]string
	portDescriptions                            map[int]string
	readOverrides                               map[string]any
	readPage                                    func(string, int, int) any
	extraManifest                               string
	applyLayer2                                 func(map[string]string) bool
	applyNativeBatch                            func(string, []map[string]any) bool
	rejectNativeBatch                           bool
	lateLink                                    bool
	physicalReads                               int
	config                                      map[string]string
	writes                                      []map[string]string
	interruptWrite                              func(*http.Request)
	fdbChunk, fdbMode                           string
	fdbPage                                     http.HandlerFunc
}

func newRSTPFixture(t *testing.T) *rstpFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return &rstpFixture{
		key:   pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}),
		model: "TRENDnet TEG-3284WS", boot: "2.00.001", objectID: "1.3.6.1.4.1.28866.3.8",
		ports: 28, copper: 24, vlanBitmap: "ff:ff:ff:f0:00:00:00:00",
		chunk: "55ca2395", physicalChunk: "a41f2fa6",
		link: "2", bpdu: "2", lagMode: "4", lagMembers: "00:00:00:00:00:00:00:00",
		readOverrides: map[string]any{
			"sysSystemCtrl": map[string]string{"systemSwitchBaseMacAddress": "02-00-00-00-32-84"},
		},
		portAdmission: make(map[int]string),
		config: map[string]string{
			"stpStatus": "2", "stpVersion": "2", "stpBridgePriority": "40960", "stpBridgeMaxAge": "21",
			"stpBridgeHelloTime": "3", "stpBridgeForwardDelay": "16", "stpTxHoldCount": "7", "stpMaxHopCount": "22",
			"stpBridgeTcProtect": "2", "stpBridgeTcProtectCycle": "5", "stpBridgeTcProtectThreshold": "20",
			"stpRootPort": "0", "stpRootCost": "0",
		},
	}
}

func (f *rstpFixture) open(t *testing.T, verifiedOnly bool) *switches.Connection {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	conn, err := switching.Open(t.Context(), server.URL, switching.Options{AllowHTTP: true, VerifiedOnly: verifiedOnly},
		func(bool) (string, string, error) { return "fixture-user", "fixture-password", nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (f *rstpFixture) writer(t *testing.T, conn *switches.Connection) switches.RSTPWriter {
	t.Helper()
	if conn.RSTPConfigWrite == nil {
		t.Fatal("stock RSTP write service missing")
	}
	return conn.RSTPConfigWrite
}

func (f *rstpFixture) assertWrites(t *testing.T, want int) []map[string]string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.writes) != want {
		t.Fatalf("native writes = %v, want %d", f.writes, want)
	}
	return append([]map[string]string(nil), f.writes...)
}

func (f *rstpFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	result := func(value any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]int{"code": 0}, "result": value})
	}
	switch r.URL.Path {
	case "/iss/specific/web_pub_key_data.js":
		_, _ = w.Write(f.key)
	case "/iss/specific/web_login_data.js":
		_, _ = io.WriteString(w, `{"error":{"code":0},"gambit":"fixture-token"}`)
	case "/wmi/logout":
		_, _ = io.WriteString(w, "OK")
	case "/main.html":
		fmt.Fprintf(w, `<script>var chunks={"chunk-abc5378a":"%s","chunk-28d6a172":"%s","chunk-2d228c38":"%s"%s};</script><script src="/static/js/app.d38fe595.gzip.js"></script>`, f.chunk, f.physicalChunk, f.fdbChunk, f.extraManifest)
	case "/iss/specific/dynamic_fdb_table_data.js":
		if f.fdbPage == nil {
			http.NotFound(w, r)
			return
		}
		f.fdbPage(w, r)
	case "/iss1.conf":
		if f.effect == "invalid startup image" {
			_, _ = io.WriteString(w, "invalid startup image")
			return
		}
		image := make([]byte, 56)
		model := "TEG-3284WS"
		if f.model == "TEG-3182WS" {
			model = f.model
		}
		copy(image, model)
		copy(image[48:], "CKSUM:\x1c\x25")
		_, _ = w.Write(image)
	case "/iss/specific/phyInfEntry.js":
		f.physicalReads++
		rows := make([]map[string]string, 0, f.ports)
		for port := 1; port <= f.ports; port++ {
			media, link, bpdu, flow := "1", "2", "2", "1"
			if port > f.copper {
				media = "2"
			}
			if port == 7 {
				link, bpdu = f.link, f.bpdu
				if f.lateLink && f.physicalReads > 1 {
					link = "1"
				}
				if f.effect == "late drop" && f.physicalReads > 1 || f.effect == "wrong link" && len(f.writes) > 0 {
					link = "2"
				}
				if f.effect == "wrong flow" && len(f.writes) > 0 {
					flow = "2"
				}
			}
			if value, ok := f.bpduByPort[port]; ok {
				bpdu = value
			}
			row := map[string]string{"phyInfIndex": strconv.Itoa(port), "phyInfMediaType": media, "phyInfAdminStatus": "1",
				"phyInfLinkStatus": link, "phyInfportDescription": f.portDescriptions[port], "phyInfMode": "0", "phyInfSpeed": "3", "phyInfDuplex": "2",
				"phyInfFlowCtrl": flow, "phyInfEAPPassThrough": "1", "phyInfJumboFrameEnable": "2"}
			if port == 7 && (f.effect == "missing flow" || f.effect == "lost flow readback" && len(f.writes) != 0) {
				delete(row, "phyInfFlowCtrl")
			}
			if bpdu != "" {
				row["phyInfBPDUPassThrough"] = bpdu
			}
			rows = append(rows, row)
		}
		result(rows)
	case "/iss/specific/rpc.js":
		if r.Method != http.MethodPost {
			http.Error(w, "bad method", http.StatusBadRequest)
			return
		}
		// The device labels this form JSON, so parse the raw body explicitly.
		raw, _ := io.ReadAll(r.Body)
		form, err := url.ParseQuery(string(raw))
		var rpc struct {
			Method string
			Params json.RawMessage
		}
		if err != nil || form.Get("Gambit") != "fixture-token" || json.Unmarshal([]byte(form.Get("RPC")), &rpc) != nil {
			http.Error(w, "invalid RPC", http.StatusBadRequest)
			return
		}
		if rpc.Method == "CommonGet" {
			var get struct {
				Template string
				From, To int
			}
			if json.Unmarshal(rpc.Params, &get) == nil {
				if f.readPage != nil {
					if data := f.readPage(get.Template, get.From, get.To); data != nil {
						result(data)
						return
					}
				}
				if data := f.read(get.Template); data != nil {
					result(data)
					return
				}
			}
		} else if (rpc.Method == "BatchPost" || rpc.Method == "CommonSet") && f.applyNativeRows(rpc.Method, rpc.Params) {
			if f.rejectNativeBatch {
				http.Error(w, "response unavailable", http.StatusBadGateway)
				return
			}
			result(nil)
			return
		} else if rpc.Method == "CommonSet" {
			var fields map[string]string
			if json.Unmarshal(rpc.Params, &fields) == nil && f.applyLayer2 != nil {
				f.writes = append(f.writes, fields)
				if f.applyLayer2(fields) {
					result(nil)
					return
				}
			}
		} else {
			var fields map[string]string
			var batch []map[string]string
			if rpc.Method == "BatchPost" && json.Unmarshal(rpc.Params, &batch) == nil && len(batch) > 0 {
				f.writes = append(f.writes, batch[0])
				if f.applyBPDU(batch) || len(batch) == 1 && f.applyLayer2 != nil && f.applyLayer2(batch[0]) {
					result(nil)
					return
				}
			} else if rpc.Method != "BatchPost" || json.Unmarshal(rpc.Params, &fields) != nil {
				f.writes = append(f.writes, nil)
			} else {
				f.writes = append(f.writes, fields)
				if f.interruptWrite != nil {
					f.interruptWrite(r)
					return
				}
				if f.apply(fields) || f.applyLayer2 != nil && f.applyLayer2(fields) {
					result(nil)
					return
				}
			}
		}
		http.Error(w, "unhandled RPC", http.StatusBadRequest)
	default:
		http.NotFound(w, r)
	}
}

func (f *rstpFixture) applyNativeRows(method string, params json.RawMessage) bool {
	if f.applyNativeBatch == nil || len(params) == 0 || params[0] != '[' {
		return false
	}
	var rows []map[string]any
	if json.Unmarshal(params, &rows) != nil || len(rows) == 0 || !f.applyNativeBatch(method, rows) {
		return false
	}
	f.writes = append(f.writes, nil)
	return true
}

func (f *rstpFixture) read(template string) any {
	if value, ok := f.readOverrides[template]; ok {
		return value
	}
	switch template {
	case "sysSystemInfo":
		return map[string]string{"sysInfoDescr": f.model, "sysInfoFirmwareVersion": "1.00.003",
			"sysInfoBootloaderVersion": f.boot, "sysInfoObjectID": f.objectID}
	case "sysConfig":
		return map[string]int{"configCurrStartUpConfigID": 1}
	case "vlanGlobal":
		return map[string]string{"vlanFwdTabMode": f.fdbMode}
	case "multiIfMainEntry":
		if f.effect == "management unavailable" || f.effect == "management lost" && len(f.writes) > 0 {
			return nil
		}
		return []map[string]string{{"multiIfMainIndex": "1", "multiIfIpBindVlanId": "1", "multiL3VlanIfName": "System",
			"multiIfMainRowStatus": "1", "multiIfMainAdminStatus": "1", "multiIfMainOperStatus": "1"}}
	case "multiIfIpEntry":
		return []map[string]string{{"multiIfIpIndex": "1", "multiIfIpAddrAllocMethod": "1",
			"multiIfIpAddr": "192.0.2.2", "multiIfIpSubnetMask": "255.255.255.0"}}
	case "stpProtocolSetting":
		if f.effect == "lost readback" && len(f.writes) > 0 {
			return nil
		}
		return f.config
	case "stpPortConfigurationEntry":
		rows := make([]map[string]string, 0, f.ports)
		for port := 1; port <= f.ports; port++ {
			priority, state := "128", "0"
			if port == 7 && len(f.writes) > 0 {
				state = "2"
				if f.effect == "wrong port priority" {
					priority = "144"
				}
			}
			rows = append(rows, map[string]string{"stpPort": strconv.Itoa(port), "stpPortMstpState": "1",
				"stpPortPriority": priority, "stpPortAdminPathCost": "0", "stpPortEdge": "2", "stpPortAdminP2P": "2",
				"stpPortRestrictedRole": "2", "stpPortRestrictedTCN": "2", "stpPortState": state})
		}
		return rows
	case "dot1qVlanStaticEntry":
		name := "DefaultVLAN"
		if f.effect == "wrong VLAN" && len(f.writes) > 0 {
			name = "Changed"
		}
		return []map[string]string{{"Count": "1", "dot1qVlanStaticVlanId": "1", "dot1qVlanStaticName": name,
			"dot1qVlanStaticEgressPorts": f.vlanBitmap, "dot1qVlanStaticUntaggedPorts": f.vlanBitmap}}
	case "dot1qPortVlanEntry":
		rows := make([]map[string]string, 0, f.ports)
		for port := 1; port <= f.ports; port++ {
			row := map[string]string{"dot1qPortIndex": strconv.Itoa(port), "dot1qPvid": "1"}
			if f.admission != "" {
				row["dot1qPortAcceptableFrameTypes"] = f.admission
			}
			if admission := f.portAdmission[port]; admission != "" {
				row["dot1qPortAcceptableFrameTypes"] = admission
			}
			if f.ingress != "" {
				row["dot1qPortIngressFiltering"] = f.ingress
			}
			rows = append(rows, row)
		}
		return rows
	case "laPortChannelEntry":
		rows := make([]map[string]string, 0, 8)
		for slot := 1; slot <= 8; slot++ {
			mode, members := "4", "00:00:00:00:00:00:00:00"
			if slot == 1 {
				mode, members = f.lagMode, f.lagMembers
			}
			row := map[string]string{"laPortChannelIfIndex": strconv.Itoa(f.ports + slot), "laPortChannelMode": mode,
				"laPortChannelMemberList": members}
			if slot == 1 && f.lagActive != "" {
				row["laPortChannelActivePortList"] = f.lagActive
			}
			rows = append(rows, row)
		}
		return rows
	}
	return nil
}

func (f *rstpFixture) apply(fields map[string]string) bool {
	if fields["FuncName"] != "STPProtocol_Set" || f.effect == "reject" {
		return false
	}
	if f.effect != "ignore" {
		f.config["stpStatus"], f.config["stpRootPort"] = fields["stpStatus"], "7"
	}
	switch f.effect {
	case "wrong timer":
		f.config["stpBridgeHelloTime"] = "2"
	case "wrong TC Protect":
		f.config["stpBridgeTcProtect"] = "1"
	case "wrong BPDU":
		f.bpdu = "1"
	}
	return true
}
