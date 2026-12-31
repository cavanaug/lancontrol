package tplink

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

// TL-SG108E v4.0 / 1.0.0 Build 20211021 Rel.58928 exposes native save/reboot
// UI forms, so FirmwareFeatures advertises them (not FW_Unsupported), but
// Services must keep StartupConfigRead, StartupSave, and Reboot unbound until
// independent next-boot startup readback and fresh-boot evidence are qualified.
func TestTL108ESaveAndRebootRemainUnboundUntilIndependentEvidence(t *testing.T) {
	for _, verifiedOnly := range []bool{false, true} {
		name := "default"
		if verifiedOnly {
			name = "verified-only"
		}
		t.Run(name, func(t *testing.T) {
			f := newWriteFixture(t)
			ctx := t.Context()
			if verifiedOnly {
				ctx = webmgmt.WithVerifiedOnly(ctx)
			}
			conn, err := Connect(ctx, f.origin, true, func(bool) (string, string, error) {
				return "fixture-user", "fixture-password", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			if conn.StartupConfigRead != nil || conn.StartupSave != nil || conn.Reboot != nil {
				t.Fatalf("TL-SG108E must keep save/reboot unbound until qualified, got startupRead=%v startupSave=%v reboot=%v",
					conn.StartupConfigRead, conn.StartupSave, conn.Reboot)
			}
			if conn.FirmwareFeatures&switches.FirmwareStartupSave == 0 || conn.FirmwareFeatures&switches.FirmwareReboot == 0 {
				t.Fatalf("FirmwareFeatures must keep StartupSave and Reboot as open native features, got %#x", conn.FirmwareFeatures)
			}
			if conn.FirmwareLimitations&(switches.FirmwareStartupSave|switches.FirmwareReboot) != 0 {
				t.Fatalf("FirmwareLimitations must not mark StartupSave or Reboot as FW_Unsupported, got %#x", conn.FirmwareLimitations)
			}
			if conn.FirmwareLimitations&switches.FirmwareWebIdleTimeout == 0 ||
				conn.ManagementWebRead != nil || conn.ManagementWebWrite != nil {
				t.Fatalf("TL-SG108E web idle-timeout limitation/services mismatch: limitations=%#x read=%v write=%v",
					conn.FirmwareLimitations, conn.ManagementWebRead, conn.ManagementWebWrite)
			}
		})
	}
}

func TestTL108EInvalidBaseMACDisablesWriteServices(t *testing.T) {
	for _, tc := range []struct {
		name string
		mac  string
	}{
		{name: "empty", mac: ""},
		{name: "malformed", mac: "not-a-mac"},
		{name: "eight-byte", mac: "02-00-00-00-00-00-00-42"},
		{name: "multicast", mac: "01-00-00-00-00-42"},
		{name: "all-zero", mac: "00-00-00-00-00-00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriteFixture(t)
			f.mu.Lock()
			f.identityPage = strings.Replace(f.identityPage, "02-00-00-00-00-42", tc.mac, 1)
			f.mu.Unlock()

			conn, err := Connect(t.Context(), f.origin, true, func(bool) (string, string, error) {
				return "fixture-user", "fixture-password", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			if conn.VLANWrite != nil || conn.VLANModeWrite != nil || conn.InterfaceWrite != nil ||
				conn.ManagementIPv4Plan != nil || conn.ManagementIPv4Write != nil || conn.ChangeSet != nil ||
				conn.LoopConfigWrite != nil || conn.CableTest != nil || conn.MirroringWrite != nil ||
				conn.StartupSave != nil || conn.Reboot != nil {
				t.Fatalf("invalid base MAC %q bound write services: %+v", tc.mac, conn.Services)
			}
		})
	}
}

func TestTL108EReconnectVerificationNegativePaths(t *testing.T) {
	desired := switches.ManagementIPv4{
		Interface: "management", Mode: switches.IPv4DHCP, NameServers: []string{}, VLAN: 1,
	}
	before := switches.ManagementIPv4{
		Interface: "management", Mode: switches.IPv4Static, NameServers: []string{}, VLAN: 1,
		Configured: &switches.IPv4Network{Address: "192.0.2.20/24", Gateway: "192.0.2.1"},
		Effective:  &switches.IPv4Network{Address: "192.0.2.20/24", Gateway: "192.0.2.1"},
	}

	cases := []struct {
		name         string
		rootPage     string
		identityPage string
		ipPage       string
		stall        bool
		wantReadErr  error
		wantVerified bool
	}{
		{
			name:         "same device reconnect verifies",
			identityPage: `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"], firmwareStr:["1.0.0 Build 20211021 Rel.58928"], macStr:["02-00-00-00-00-42"], descriStr:["Lab_Switch"]};</script>`,
			ipPage:       `<script>var ip_ds = {state:1,vlan:1,maxVlan:4094,ipStr:["192.0.2.20"],netmaskStr:["255.255.255.0"],gatewayStr:["192.0.2.1"]};</script>`,
			wantVerified: true,
		},
		{
			name:         "wrong MAC identity on reconnect",
			identityPage: `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"], firmwareStr:["1.0.0 Build 20211021 Rel.58928"], macStr:["02-00-00-00-00-99"], descriStr:["Other_Switch"]};</script>`,
			ipPage:       `<script>var ip_ds = {state:1,vlan:1,maxVlan:4094,ipStr:["192.0.2.20"],netmaskStr:["255.255.255.0"],gatewayStr:["192.0.2.1"]};</script>`,
			wantReadErr:  switches.ErrConflict,
		},
		{
			name:        "wrong profile on reconnect",
			rootPage:    `<html><title>Unrelated Device</title></html>`,
			wantReadErr: switches.ErrConflict,
		},
		{
			name:         "unsupported firmware on reconnect",
			identityPage: `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"], firmwareStr:["1.0.0 Build 20990101 Rel.99999"], macStr:["02-00-00-00-00-42"], descriStr:["Lab_Switch"]};</script>`,
			wantReadErr:  switches.ErrConflict,
		},
		{
			name:         "mismatched management VLAN on reconnect",
			identityPage: `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"], firmwareStr:["1.0.0 Build 20211021 Rel.58928"], macStr:["02-00-00-00-00-42"], descriStr:["Lab_Switch"]};</script>`,
			ipPage:       `<script>var ip_ds = {state:1,vlan:2,maxVlan:4094,ipStr:["192.0.2.20"],netmaskStr:["255.255.255.0"],gatewayStr:["192.0.2.1"]};</script>`,
			wantReadErr:  switches.ErrConflict,
		},
		{
			name:        "timeout waiting for reconnect",
			stall:       true,
			wantReadErr: context.DeadlineExceeded,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newWriteFixture(t)
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.stall {
					<-r.Context().Done()
					return
				}
				switch r.URL.Path {
				case "/":
					if tc.rootPage != "" {
						fmt.Fprint(w, tc.rootPage)
						return
					}
					fmt.Fprint(w, `<script>var g_title='TL-SG108E';frmOp("name=topFrame src=Top.htm");frmOp("name=bottomLeftFrame src=Menu.htm")</script>`)
				case loginPath:
					fmt.Fprint(w, `<script>var logonInfo = new Array(0, 0);</script>`)
				case logoutPath:
				case identityPath:
					fmt.Fprint(w, tc.identityPage)
				case managementIPv4View:
					fmt.Fprint(w, tc.ipPage)
				default:
					http.NotFound(w, r)
				}
			}))
			defer peer.Close()

			peerURL, err := url.Parse(peer.URL)
			if err != nil {
				t.Fatal(err)
			}
			dev := f.connection.Session.(*device)
			// Point d.origin at a different hostname with the local peer's port so
			// verifyManagementIPv4 exercises the real Connect() reconnect path.
			dev.origin = &url.URL{Scheme: "http", Host: "192.0.2.20:" + peerURL.Port()}

			ctx := t.Context()
			if tc.stall {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 120*time.Millisecond)
				defer cancel()
			}

			actual, readErr := dev.verifyManagementIPv4(ctx, peerURL.Hostname())
			if tc.wantVerified {
				if readErr != nil {
					t.Fatalf("unexpected reconnect error: %v", readErr)
				}
				result, err := switches.FinishManagementIPv4(before, desired, actual, true, readErr)
				if err != nil || result.Verification != switches.IPv4Verified {
					t.Fatalf("FinishManagementIPv4 = %+v, %v; want verified", result, err)
				}
				return
			}
			if !errors.Is(readErr, tc.wantReadErr) {
				t.Fatalf("verifyManagementIPv4 error = %v; want %v", readErr, tc.wantReadErr)
			}
			// A conflict on reconnect (wrong MAC/profile/firmware/VLAN) must return
			// ErrApplyUncertain even when the write CGI acknowledged the request.
			if errors.Is(tc.wantReadErr, switches.ErrConflict) {
				if _, err := switches.FinishManagementIPv4(before, desired, actual, true, readErr); !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("acknowledged conflict returned %v; want ErrApplyUncertain", err)
				}
			}
			// A timeout without acknowledgment must return ErrApplyUncertain; with
			// acknowledgment it must report acknowledged without claiming verified.
			if errors.Is(tc.wantReadErr, context.DeadlineExceeded) {
				if _, err := switches.FinishManagementIPv4(before, desired, actual, false, readErr); !errors.Is(err, switches.ErrApplyUncertain) {
					t.Fatalf("unacknowledged timeout returned %v; want ErrApplyUncertain", err)
				}
				result, err := switches.FinishManagementIPv4(before, desired, actual, true, readErr)
				if err != nil || result.Verification != switches.IPv4Acknowledged || result.After != nil {
					t.Fatalf("acknowledged timeout = %+v, %v; want acknowledged without After", result, err)
				}
			}
		})
	}
}

func TestTL108EApplyManagementIPv4AndWriteNegativePaths(t *testing.T) {
	t.Run("identity changed before management IPv4 write", func(t *testing.T) {
		f := newWriteFixture(t)
		f.mu.Lock()
		f.identityPage = strings.Replace(f.identityPage, "02-00-00-00-00-42", "02-00-00-00-00-99", 1)
		f.mu.Unlock()
		req := switches.Mutation{
			Resource: "management_ipv4", Action: "update",
			ManagementIPv4: &switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP)},
		}
		if _, err := f.connection.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrConflict) || f.writeCount() != 0 {
			t.Fatalf("changed identity before write: err=%v writes=%d", err, f.writeCount())
		}
	})

	t.Run("stale static IPv4 readback after acknowledged write", func(t *testing.T) {
		f := newWriteFixture(t)
		f.mu.Lock()
		f.ignoreWrites = true
		f.mu.Unlock()
		req := switches.Mutation{
			Resource: "management_ipv4", Action: "update",
			ManagementIPv4: &switches.ManagementIPv4Intent{
				Mode: new(switches.IPv4Static), Address: new("192.0.2.20/25"), Gateway: new("192.0.2.2"),
			},
		}
		if _, err := f.connection.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrApplyUncertain) || f.writeCount() != 1 {
			t.Fatalf("stale static readback: err=%v writes=%d", err, f.writeCount())
		}
	})

	t.Run("management VLAN drift on post-write readback", func(t *testing.T) {
		f := newWriteFixture(t)
		f.mu.Lock()
		f.managementPage = func() string {
			if f.writes == 0 {
				return `<script>var ip_ds = {state:0,vlan:1,maxVlan:4094,ipStr:["192.0.2.20"],netmaskStr:["255.255.255.0"],gatewayStr:["192.0.2.1"]};</script>`
			}
			return `<script>var ip_ds = {state:1,vlan:2,maxVlan:4094,ipStr:["192.0.2.20"],netmaskStr:["255.255.255.0"],gatewayStr:["192.0.2.1"]};</script>`
		}
		f.mu.Unlock()
		req := switches.Mutation{
			Resource: "management_ipv4", Action: "update",
			ManagementIPv4: &switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP)},
		}
		if _, err := f.connection.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrApplyUncertain) || f.writeCount() != 1 {
			t.Fatalf("management VLAN drift on readback: err=%v writes=%d", err, f.writeCount())
		}
	})

	t.Run("identity changed during post-write readback", func(t *testing.T) {
		var mu sync.Mutex
		writes := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case "/":
				fmt.Fprint(w, `<script>var g_title='TL-SG108E';frmOp("name=topFrame src=Top.htm");frmOp("name=bottomLeftFrame src=Menu.htm")</script>`)
			case loginPath:
				fmt.Fprint(w, `<script>var logonInfo = new Array(0, 0);</script>`)
			case logoutPath:
			case identityPath:
				mac := "02-00-00-00-00-42"
				if writes > 0 {
					mac = "02-00-00-00-00-99"
				}
				fmt.Fprintf(w, `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"], firmwareStr:["1.0.0 Build 20211021 Rel.58928"], macStr:[%q], descriStr:["Lab_Switch"]};</script>`, mac)
			case managementIPv4View:
				mode := 0
				if writes > 0 {
					mode = 1
				}
				fmt.Fprintf(w, `<script>var ip_ds = {state:%d,vlan:1,maxVlan:4094,ipStr:["192.0.2.20"],netmaskStr:["255.255.255.0"],gatewayStr:["192.0.2.1"]};</script>`, mode)
			case "/ip_setting.cgi":
				writes++
				fmt.Fprint(w, `<script>var tip = "Operation successful.";</script>`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		conn, err := Connect(t.Context(), srv.URL, true, func(bool) (string, string, error) {
			return "fixture-user", "fixture-password", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		req := switches.Mutation{
			Resource: "management_ipv4", Action: "update",
			ManagementIPv4: &switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP)},
		}
		if _, err := conn.Mutate(t.Context(), req, true); !errors.Is(err, switches.ErrApplyUncertain) {
			t.Fatalf("identity drift on post-write readback returned %v; want ErrApplyUncertain", err)
		}
	})

	t.Run("timeout during unacknowledged post-write readback", func(t *testing.T) {
		var mu sync.Mutex
		writes := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			wCount := writes
			mu.Unlock()
			switch r.URL.Path {
			case "/":
				fmt.Fprint(w, `<script>var g_title='TL-SG108E';frmOp("name=topFrame src=Top.htm");frmOp("name=bottomLeftFrame src=Menu.htm")</script>`)
			case loginPath:
				fmt.Fprint(w, `<script>var logonInfo = new Array(0, 0);</script>`)
			case logoutPath:
			case identityPath:
				if wCount > 0 {
					<-r.Context().Done()
					return
				}
				fmt.Fprint(w, `<script>var info_ds = {hardwareStr:["TL-SG108E 4.0"], firmwareStr:["1.0.0 Build 20211021 Rel.58928"], macStr:["02-00-00-00-00-42"], descriStr:["Lab_Switch"]};</script>`)
			case managementIPv4View:
				fmt.Fprint(w, `<script>var ip_ds = {state:0,vlan:1,maxVlan:4094,ipStr:["192.0.2.20"],netmaskStr:["255.255.255.0"],gatewayStr:["192.0.2.1"]};</script>`)
			case "/ip_setting.cgi":
				mu.Lock()
				writes++
				mu.Unlock()
				// Missing "Operation successful." tip -> unacknowledged write.
				fmt.Fprint(w, `<script>var tip = "";</script>`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		conn, err := Connect(t.Context(), srv.URL, true, func(bool) (string, string, error) {
			return "fixture-user", "fixture-password", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		req := switches.Mutation{
			Resource: "management_ipv4", Action: "update",
			ManagementIPv4: &switches.ManagementIPv4Intent{Mode: new(switches.IPv4DHCP)},
		}
		if _, err := conn.Mutate(ctx, req, true); !errors.Is(err, switches.ErrApplyUncertain) {
			t.Fatalf("unacknowledged timeout returned %v; want ErrApplyUncertain", err)
		}
	})

	t.Run("change set rejects identity change before commit", func(t *testing.T) {
		f := newWriteFixture(t)
		name, ports := "Lab", []string{"2"}
		ops := []changeset.Operation[switches.Mutation]{
			{Step: 1, Mutation: switches.Mutation{Resource: "vlan", Action: "create", VLAN: &switches.VLANIntent{ID: 42, Name: &name, Untagged: &ports}}},
		}
		preview, err := f.connection.ChangeSet.PreviewChangeSet(t.Context(), ops)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.identityPage = strings.Replace(f.identityPage, "02-00-00-00-00-42", "02-00-00-00-00-99", 1)
		f.mu.Unlock()
		result, err := f.connection.ChangeSet.CommitChangeSet(t.Context(), ops, &preview)
		if !errors.Is(err, switches.ErrConflict) || result.Attempted || f.writeCount() != 0 {
			t.Fatalf("identity change before commit: result=%+v err=%v writes=%d", result, err, f.writeCount())
		}
	})
}
