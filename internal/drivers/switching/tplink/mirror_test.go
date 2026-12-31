package tplink

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

func TestStockMirroring(t *testing.T) {
	const page = `<script>
var max_port_num = 8;
var MirrEn = 1;
var MirrPort = 8;
var porttrunkid = [0,0,0,0,0,0,0,0,0,0]
var MirrMode = 0;
var mirr_info= {
ingress:[1,0,1,0,0,0,0,0,0,0],
egress:[0,1,1,0,0,0,0,0,0,0]}
var tip = "";
</script>`
	f := newWriteFixture(t)
	if f.connection.MirroringRead == nil {
		t.Fatal("missing stock mirroring reader")
	}
	f.mu.Lock()
	f.mirrorPage = page
	f.mu.Unlock()
	got, err := f.connection.MirroringRead.PortMirroring(t.Context())
	want := []switches.MirrorSession{{ID: 1, Enabled: true, DestinationPort: "8",
		RXSourcePorts: []string{"1", "3"}, TXSourcePorts: []string{"2", "3"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("mirror sessions = %+v, %v; want %+v", got, err, want)
	}
	for _, invalid := range []string{
		strings.Replace(page, "var MirrPort = 8;", "", 1),
		strings.Replace(page, "egress:[0,1,1,0,0,0,0,0,0,0]", "egress:[0,1,1,0,0,0,0,0,1,0]", 1),
		strings.Replace(page, "var MirrPort = 8;", "var MirrPort = 3;", 1),
	} {
		f.mu.Lock()
		f.mirrorPage = invalid
		f.mu.Unlock()
		if got, err := f.connection.MirroringRead.PortMirroring(t.Context()); err == nil || got != nil {
			t.Fatalf("invalid mirror page returned %+v, %v", got, err)
		}
	}
	if f.writeCount() != 0 {
		t.Fatal("mirror reads performed a write")
	}
}

func TestStockMirroringWriter(t *testing.T) {
	f := newWriteFixture(t)
	writer := f.connection.MirroringWrite
	if writer == nil {
		t.Fatal("missing stock mirroring writer")
	}
	if f.connection.FirmwareLimitations&switches.FirmwareSyslog == 0 || f.connection.SyslogRead != nil || f.connection.SyslogWrite != nil {
		t.Fatal("stock profile should report remote syslog as firmware unsupported")
	}
	page := func(enabled, destination int, rx, tx string) {
		f.mirrorPage = fmt.Sprintf(`<script>var max_port_num=8; var MirrEn=%d; var MirrPort=%d;
var mirr_info={ingress:[%s,0,0,0,0,0],egress:[%s,0,0,0,0,0]};</script>`,
			enabled, destination, rx, tx)
	}
	f.mu.Lock()
	page(1, 2, "0,0,1,0,0", "0,0,1,0,0")
	f.mu.Unlock()
	// Move the destination onto an old source and make the old destination
	// an RX-only source. Each handler must leave a valid intermediate state.
	intent := switches.MirrorIntent{
		ID: 1, DestinationPort: new("3"),
		RXSourcePorts: new([]string{"2"}), TXSourcePorts: new([]string{}),
	}
	check := func(intent switches.MirrorIntent, apply, changed bool, want error, writes int) {
		t.Helper()
		result, err := writer.SetPortMirroring(t.Context(), intent, apply)
		if !errors.Is(err, want) || err == nil && result.Changed != changed || f.writeCount() != writes {
			t.Fatalf("mirror apply=%t: %+v, err=%v, writes=%d; want changed=%t, %v, %d writes", apply, result, err, f.writeCount(), changed, want, writes)
		}
	}
	check(intent, false, true, nil, 0)
	if _, err := writer.SetPortMirroring(webmgmt.WithVerifiedOnly(t.Context()), intent, true); !errors.Is(err, switches.ErrUnsupported) || f.writeCount() != 0 {
		t.Fatalf("verified-only applied a fixture-qualified operation: %v", err)
	}
	live := switches.MirrorIntent{ID: 1, DestinationPort: new("8")}
	check(live, true, false, switches.ErrConflict, 0)
	lag := switches.MirrorIntent{ID: 1, DestinationPort: new("7")}
	check(lag, true, false, switches.ErrConflict, 0)
	stale := intent
	stale.Expected = &switches.MirrorSession{ID: 1, Enabled: false}
	check(stale, true, false, switches.ErrConflict, 0)
	f.mu.Lock()
	f.mirrorApply = func(path string, values url.Values) {
		var wantPath string
		var want url.Values
		switch f.writes {
		case 1:
			wantPath, want = "/mirrored_port_set.cgi", url.Values{"mirroredport": {"3"}, "ingressState": {"0"}, "egressState": {"0"}}
			page(1, 2, "0,0,0,0,0", "0,0,0,0,0")
		case 2:
			wantPath, want = "/mirror_enabled_set.cgi", url.Values{"state": {"1"}, "mirroringport": {"3"}}
			page(1, 3, "0,0,0,0,0", "0,0,0,0,0")
		case 3:
			wantPath, want = "/mirrored_port_set.cgi", url.Values{"mirroredport": {"2"}, "ingressState": {"1"}, "egressState": {"4"}}
			page(1, 3, "0,1,0,0,0", "0,0,0,0,0")
		default:
			t.Errorf("unexpected repeated mirror write: %s %v", path, values)
		}
		if path != wantPath || !reflect.DeepEqual(values, want) {
			t.Errorf("mirror write %d: %s %v; want %s %v", f.writes, path, values, wantPath, want)
		}
	}
	f.mu.Unlock()
	check(intent, true, true, nil, 3)
	check(intent, true, false, nil, 3)
	// The inverse has to be driven through fresh state and verified on every
	// request. An acknowledgement without matching readback at the second
	// handler stops it without retrying, rolling back, or adding sources.
	f.mu.Lock()
	f.mirrorApply = func(path string, values url.Values) {
		switch f.writes {
		case 4:
			if path != "/mirrored_port_set.cgi" || !reflect.DeepEqual(values, url.Values{"mirroredport": {"2"}, "ingressState": {"0"}, "egressState": {"4"}}) {
				t.Errorf("unexpected inverse source removal: %s %v", path, values)
			}
			page(1, 3, "0,0,0,0,0", "0,0,0,0,0")
		case 5:
			if path != "/mirror_enabled_set.cgi" || !reflect.DeepEqual(values, url.Values{"state": {"1"}, "mirroringport": {"2"}}) {
				t.Errorf("unexpected inverse destination request: %s %v", path, values)
			}
		default:
			t.Errorf("unexpected mirror request after failed intermediate step: %s %v", path, values)
		}
	}
	f.mu.Unlock()
	inverse := switches.MirrorIntent{ID: 1, DestinationPort: new("2"),
		RXSourcePorts: new([]string{"3"}), TXSourcePorts: new([]string{"3"})}
	check(inverse, true, false, switches.ErrApplyUncertain, 5)
	f.mu.Lock()
	f.mirrorApply = func(path string, values url.Values) {
		switch f.writes {
		case 6:
			if path != "/mirror_enabled_set.cgi" || !reflect.DeepEqual(values, url.Values{"state": {"1"}, "mirroringport": {"2"}}) {
				t.Errorf("unexpected mirror restore: %s %v", path, values)
			}
			page(1, 2, "0,0,0,0,0", "0,0,0,0,0")
		case 7:
			if path != "/mirrored_port_set.cgi" || !reflect.DeepEqual(values, url.Values{"mirroredport": {"3"}, "ingressState": {"1"}, "egressState": {"1"}}) {
				t.Errorf("unexpected mirror source restore: %s %v", path, values)
			}
			page(1, 2, "0,0,1,0,0", "0,0,1,0,0")
		default:
			t.Errorf("unexpected mirror restore request: %s %v", path, values)
		}
	}
	f.mu.Unlock()
	check(inverse, true, true, nil, 7)
	f.mu.Lock()
	f.mirrorApply = func(path string, values url.Values) {
		switch f.writes {
		case 8:
			if path != "/mirrored_port_set.cgi" || !reflect.DeepEqual(values, url.Values{"mirroredport": {"3"}, "ingressState": {"0"}, "egressState": {"0"}}) {
				t.Errorf("unexpected source clear: %s %v", path, values)
			}
			page(1, 2, "0,0,0,0,0", "0,0,0,0,0")
		case 9:
			if path != "/mirror_enabled_set.cgi" || !reflect.DeepEqual(values, url.Values{"state": {"0"}}) {
				t.Errorf("unexpected disable request: %s %v", path, values)
			}
			page(0, 0, "0,0,0,0,0", "0,0,0,0,0")
		case 10:
			if path != "/mirror_enabled_set.cgi" || !reflect.DeepEqual(values, url.Values{"state": {"1"}, "mirroringport": {"2"}}) {
				t.Errorf("unexpected enable request: %s %v", path, values)
			}
			page(1, 2, "0,0,0,0,0", "0,0,0,0,0")
		default:
			t.Errorf("unexpected mirror request: %s %v", path, values)
		}
	}
	f.mu.Unlock()
	check(switches.MirrorIntent{ID: 1, Enabled: new(false)}, true, true, nil, 9)
	check(switches.MirrorIntent{ID: 1, Enabled: new(true), DestinationPort: new("2")}, true, true, nil, 10)
}

func TestStockMirrorUnknownDHCPBinding(t *testing.T) {
	const managementPage = `<script>var ip_ds={state:1,maxVlan:4094,
ipStr:["192.0.2.20"],netmaskStr:["255.255.255.0"],gatewayStr:["0.0.0.0"]};</script>`
	const emptyMirror = `<script>var max_port_num=8; var MirrEn=0; var MirrPort=0;
var mirr_info={ingress:[0,0,0,0,0,0,0,0,0,0],egress:[0,0,0,0,0,0,0,0,0,0]};</script>`
	const destinationOnly = `<script>var max_port_num=8; var MirrEn=1; var MirrPort=7;
var mirr_info={ingress:[0,0,0,0,0,0,0,0,0,0],egress:[0,0,0,0,0,0,0,0,0,0]};</script>`
	const withSource = `<script>var max_port_num=8; var MirrEn=1; var MirrPort=7;
var mirr_info={ingress:[0,0,0,0,0,1,0,0,0,0],egress:[0,0,0,0,0,0,0,0,0,0]};</script>`
	const withLiveSource = `<script>var max_port_num=8; var MirrEn=1; var MirrPort=7;
var mirr_info={ingress:[0,0,0,0,0,0,0,1,0,0],egress:[0,0,0,0,0,0,0,0,0,0]};</script>`
	const withLiveDestination = `<script>var max_port_num=8; var MirrEn=1; var MirrPort=8;
var mirr_info={ingress:[0,0,0,0,0,0,0,0,0,0],egress:[0,0,0,0,0,0,0,0,0,0]};</script>`
	for _, test := range []struct {
		name             string
		beforeMirror     string
		destination, rx  string
		management       string
		changeAt         int
		lag, negotiated  int
		topologyDrift    bool
		linkAfterWrite   bool
		differentChassis bool
		wantErr          error
		wantReason       string
		wantWrites       int
	}{
		{name: "idle ports with unrelated live uplink", wantWrites: 2},
		{name: "explicit DHCP VLAN", management: strings.Replace(managementPage, "state:1", "state:1,vlan:1", 1), wantWrites: 2},
		{name: "new source is live", rx: "8", wantErr: switches.ErrConflict, wantReason: "source 8"},
		{name: "old source is live", beforeMirror: withLiveSource, wantErr: switches.ErrConflict, wantReason: "source 8"},
		{name: "old destination is live", beforeMirror: withLiveDestination, wantErr: switches.ErrConflict, wantReason: "destination 8"},
		{name: "new destination is live", destination: "8", wantErr: switches.ErrConflict, wantReason: "destination 8"},
		{name: "unknown source link", negotiated: 1, wantErr: switches.ErrConflict, wantReason: "source 6"},
		{name: "down source in a LAG", lag: 1, destination: "5", wantErr: switches.ErrConflict, wantReason: "source 6"},
		{name: "different chassis", differentChassis: true, wantErr: switches.ErrConflict, wantReason: "device identity changed"},
		{name: "invalid DHCP VLAN", management: strings.Replace(managementPage, "state:1", "state:1,vlan:0", 1), wantErr: switches.ErrConflict},
		{name: "DHCP VLAN absent from inventory", management: strings.Replace(managementPage, "state:1", "state:1,vlan:42", 1), wantErr: switches.ErrConflict},
		{name: "static without VLAN", management: strings.Replace(managementPage, "state:1", "state:0", 1), wantErr: switches.ErrConflict},
		{name: "malformed DHCP page", management: strings.Replace(managementPage, `ipStr:["192.0.2.20"]`, `ipStr:[]`, 1), wantErr: switches.ErrConflict},
		{name: "raw field changes before first step", changeAt: 2, wantErr: switches.ErrConflict, wantReason: "protected state changed"},
		{name: "raw field changes after first step", changeAt: 3, wantErr: switches.ErrApplyUncertain, wantWrites: 1},
		{name: "port configuration changes before first step", topologyDrift: true, wantErr: switches.ErrConflict, wantReason: "protected state changed"},
		{name: "source link comes up after first step", linkAfterWrite: true, wantErr: switches.ErrApplyUncertain, wantWrites: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newWriteFixture(t)
			f.mu.Lock()
			f.lag, f.port6Negotiated = test.lag, test.negotiated
			f.changeSpeedOnRecheck = test.topologyDrift
			if test.differentChassis {
				f.identityPage = strings.Replace(f.identityPage, "02-00-00-00-00-42", "02-00-00-00-00-43", 1)
			}
			f.mirrorPage = emptyMirror
			if test.beforeMirror != "" {
				f.mirrorPage = test.beforeMirror
			}
			managementReads := 0
			f.managementPage = func() string {
				managementReads++
				if test.management != "" {
					return test.management
				}
				if test.changeAt > 0 && managementReads >= test.changeAt {
					return strings.Replace(managementPage, "maxVlan:4094", "maxVlan:4093", 1)
				}
				return managementPage
			}
			f.mirrorApply = func(path string, values url.Values) {
				switch {
				case f.writes == 1 && path == "/mirror_enabled_set.cgi" &&
					reflect.DeepEqual(values, url.Values{"state": {"1"}, "mirroringport": {"7"}}):
					f.mirrorPage = destinationOnly
					if test.linkAfterWrite {
						f.port6Negotiated = 6
					}
				case f.writes == 2 && path == "/mirrored_port_set.cgi" &&
					reflect.DeepEqual(values, url.Values{"mirroredport": {"6"}, "ingressState": {"1"}, "egressState": {"4"}}):
					f.mirrorPage = withSource
				default:
					t.Errorf("unexpected mirror write: %s %v", path, values)
				}
			}
			f.mu.Unlock()
			intent := switches.MirrorIntent{ID: 1, Enabled: new(true), DestinationPort: new("7"), RXSourcePorts: new([]string{"6"})}
			if test.destination != "" {
				intent.DestinationPort = &test.destination
			}
			if test.rx != "" {
				intent.RXSourcePorts = new([]string{test.rx})
			}
			if test.wantErr == nil {
				plan, err := f.connection.MirroringWrite.SetPortMirroring(t.Context(), intent, false)
				if err != nil || !plan.Changed || f.writeCount() != 0 {
					t.Fatalf("idle mirror plan: %+v, %v; writes %d", plan, err, f.writeCount())
				}
				loopIntent := switches.LoopDetectionIntent{Enabled: new(false)}
				if _, err := f.connection.LoopConfigWrite.MutateLoopDetection(t.Context(), loopIntent, true); !errors.Is(err, switches.ErrConflict) ||
					!strings.Contains(err.Error(), "management IPv4 and VLAN are unconfirmed") || f.writeCount() != 0 {
					t.Fatalf("loop protection used the mirror fallback: %v; writes %d", err, f.writeCount())
				}
			}
			got, err := f.connection.MirroringWrite.SetPortMirroring(t.Context(), intent, true)
			if !errors.Is(err, test.wantErr) || f.writeCount() != test.wantWrites ||
				test.wantReason != "" && (err == nil || !strings.Contains(err.Error(), test.wantReason)) {
				t.Fatalf("mirror apply: %+v, %v, writes %d; want %v with reason %q, writes %d", got, err, f.writeCount(), test.wantErr, test.wantReason, test.wantWrites)
			}
			if err == nil {
				want := switches.MirrorSession{ID: 1, Enabled: true, DestinationPort: "7",
					RXSourcePorts: []string{"6"}, TXSourcePorts: []string{}}
				if !got.Changed || !got.After.(switches.MirrorSession).Equal(want) {
					t.Fatalf("verified mirror readback: %+v; want %+v", got, want)
				}
			}
		})
	}
}
