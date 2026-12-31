package arubainstant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

const writeSSID = "Lab-WLAN"

const stockInstantAccessRule = `ACL Vlan     :0
ACL Captive Portal:disable
ACL ECP Profile   :default
CALEA             :disable
Redirect Blocked HTTPS Traffic  :disable
DPI Settings:disable
Bandwidth Limit   :none
Access Rules
------------
Source  Destination  Protocol  Type  Match  Protocol id:Action
------  -----------  --------  ----  -----  ------------------
any any IPv4/6 match any deny`

// writableInstant models stock staging separately from the running WLAN,
// its BSSes and its default role. It never prints a native command or reply.
type writableInstant struct {
	*fixture
	band, desired, profile, mode string
	staged                       []string
	writes                       []string
	commits, details             int
	ignoreCommit, failStage      bool
	failCommit, foreignPending   bool
	unstableCredential           bool
	malformedCredential          bool
	deleteLeavesACL              bool
	mpsk, mpskLocal              string
	acl                          string
	changeACLOnCommit            bool
	clients, activeClients       int
}

func (f *writableInstant) Command(ctx context.Context, description, cmd string) (string, error) {
	switch cmd {
	case showNetwork:
		raw := f.networks
		if f.band != "" {
			listed := "5ghz"
			if f.band == "all" {
				listed = "2.4ghz,5ghz"
			} else if f.band == "2.4" {
				listed = "2.4ghz"
			}
			raw += fmt.Sprintf("\n%s  %s  %d  employee  %s  None  WPA2-AES  VLAN 3997  Enabled  -  Default  Yes  N/A  N/A", f.profile, writeSSID, f.clients, listed)
		}
		return raw, nil
	case showBSS:
		raw := f.bss
		if f.band != "" {
			var extra string
			var count int
			if f.band != "2.4" {
				extra = fmt.Sprintf("02:00:00:00:02:01  %s  ?/?   192.0.2.2  5GHz/HE/80MHz  36E/18.0/31.7  ap  %d  02:00:00:00:00:01  0  23m:42s  T\n", writeSSID, f.activeClients)
				count++
			}
			if f.band != "5.0" {
				clients := 0
				if f.band == "2.4" {
					clients = f.activeClients
				}
				extra += fmt.Sprintf("02:00:00:00:02:02  %s  ?/?  192.0.2.2  2.4GHz/HE/20MHz  1/9.0/27.0  ap  %d  02:00:00:00:00:01  0  23m:42s  T\n", writeSSID, clients)
				count++
			}
			original := uniqueCount(bssCount, raw)
			if original == 0 {
				extra = "\n" + extra
			}
			raw = strings.Replace(raw, fmt.Sprintf("\nNum APs:%d", original), extra+fmt.Sprintf("\nNum APs:%d", original+count), 1)
		}
		return raw, nil
	case "show uncommitted-config":
		out := strings.Join(f.staged, "\n")
		if f.foreignPending && len(f.staged) > 0 {
			out += "\nunrelated pending change"
		}
		return out, nil
	case "show network " + f.profile:
		if f.band == "" {
			return "Network not found", nil
		}
		f.details++
		credential := "0123456789abcdef0123456789abcdef"
		if f.malformedCredential {
			credential = "never-print-this-native-value"
		}
		if f.unstableCredential {
			credential = fmt.Sprintf("%032x", f.details)
		}
		return fmt.Sprintf("Name : %s\nESSID : %s\nStatus                 :Enabled\nMode : wpa2-psk-aes\nBand : %s\nType : employee\nPassphrase : %s\nMPSK                   :%s\nMPSK-Local             :%s\nVLAN : 3997\nVLAN Type : numeric\n", f.profile, writeSSID, f.band, credential, f.mpsk, f.mpskLocal), nil
	case "show network " + writeSSID:
		if f.band == "" {
			return "Network not found", nil
		}
		return "present", nil
	case "show access-rule " + f.profile:
		if f.band != "" || f.deleteLeavesACL {
			return f.acl, nil
		}
		return "Access rule not found", nil
	case "show access-rule " + writeSSID:
		return "Access rule not found", nil
	case "configure terminal":
		f.writes = append(f.writes, cmd)
		f.mode = "config"
		return "We now support CLI commit model, please type \"commit apply\" for configuration to take effect.", nil
	case "exit":
		f.writes = append(f.writes, cmd)
		if f.mode == "profile" {
			f.mode = "config"
			f.staged = append(f.staged, cmd)
		} else {
			f.mode = "exec"
		}
		return "", nil
	case "wlan ssid-profile " + f.profile:
		f.mode = "profile"
	case "no wlan ssid-profile " + f.profile:
		f.desired = ""
	case "rf-band all", "rf-band 5.0", "rf-band 2.4":
		f.writes = append(f.writes, cmd)
		if f.failStage {
			return "", errors.New("sensitive untrusted native response")
		}
		f.desired = strings.TrimPrefix(cmd, "rf-band ")
		f.staged = append(f.staged, cmd)
		return "", nil
	case "commit apply no-save":
		f.commits++
		if f.failCommit {
			return "", errors.New("sensitive untrusted native response")
		}
		if !f.ignoreCommit {
			f.band = f.desired
		}
		if f.changeACLOnCommit {
			f.acl = strings.Replace(f.acl, "ACL Vlan     :0", "ACL Vlan     :1", 1)
		}
		f.staged = nil
		return "committing configuration...\nconfiguration committed.", nil
	default:
		if strings.HasPrefix(cmd, "show ") {
			return f.fixture.Command(ctx, description, cmd)
		}
		return "", errors.New("unexpected native write")
	}
	f.writes = append(f.writes, cmd)
	f.staged = append(f.staged, cmd)
	return "", nil
}

func writeAP(t *testing.T, band string) (*AP, *writableInstant) {
	t.Helper()
	f := &writableInstant{fixture: stock("Standalone"), profile: ownedInstantProfile(writeSSID), band: band, mode: "exec",
		mpsk: "Disabled", mpskLocal: "Disabled", acl: stockInstantAccessRule}
	ap, err := qualify(t.Context(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ap.Close)
	return ap, f
}

func TestInstantBandUpdateStagesOnlyBandAndVerifiesBSS(t *testing.T) {
	ap, f := writeAP(t, "5.0")
	f.unstableCredential = true
	req := wireless.Mutation{Version: 1, Operation: wireless.UpdateWLAN, SSID: writeSSID,
		WLAN: &wireless.WLAN{SSID: writeSSID, Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}}}
	plan, err := ap.Mutate(t.Context(), req, false)
	if err != nil || !plan.Changed || plan.Applied || len(f.writes) != 0 || f.commits != 0 {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	change, err := ap.Mutate(t.Context(), req, true)
	wantWrites := []string{"configure terminal", "wlan ssid-profile " + f.profile, "rf-band all", "exit", "exit"}
	if err != nil || !change.Changed || !change.Applied || change.SavedConfigurationVerified || f.commits != 1 || f.details < 2 || !slices.Equal(f.writes, wantWrites) {
		t.Fatalf("apply=%+v err=%v; unexpected native staging or readback", change, err)
	}
	change, err = ap.Mutate(t.Context(), req, true)
	if err != nil || change.Changed || change.Applied || f.commits != 1 || !slices.Equal(f.writes, wantWrites) {
		t.Fatalf("band-only no-op=%+v err=%v; unexpected native staging", change, err)
	}
}

func TestInstantDeletePreflightApplyAndNoOp(t *testing.T) {
	ap, f := writeAP(t, "5.0")
	req := wireless.Mutation{Version: 1, Operation: wireless.DeleteWLAN, SSID: writeSSID}
	plan, err := ap.Mutate(t.Context(), req, false)
	if err != nil || !plan.Changed || plan.Applied || f.band != "5.0" || len(f.writes) != 0 || f.commits != 0 {
		t.Fatalf("delete preview=%+v err=%v", plan, err)
	}
	result, err := ap.Mutate(t.Context(), req, true)
	want := []string{"configure terminal", "no wlan ssid-profile " + f.profile, "exit"}
	if err != nil || !result.Applied || result.SavedConfigurationVerified || f.band != "" || f.commits != 1 || !slices.Equal(f.writes, want) {
		t.Fatalf("delete apply=%+v err=%v", result, err)
	}
	result, err = ap.Mutate(t.Context(), req, true)
	if err != nil || result.Changed || result.Applied || f.commits != 1 || !slices.Equal(f.writes, want) {
		t.Fatalf("delete reapply=%+v err=%v", result, err)
	}
}

func TestInstantDeleteRejectsProtectedBaselineAndVerifiesACLRemoval(t *testing.T) {
	req := wireless.Mutation{Version: 1, Operation: wireless.DeleteWLAN, SSID: writeSSID}
	t.Run("last secured WLAN", func(t *testing.T) {
		ap, f := writeAP(t, "5.0")
		f.networks = strings.Split(f.networks, "\nsecure")[0]
		f.bss = strings.Split(f.bss, "\n02:00:00:00:01:01")[0] + "\nNum APs:0\nNum Associations:0"
		var failure *wireless.Failure
		if _, err := ap.Mutate(t.Context(), req, true); !errors.As(err, &failure) || failure.Code != "conflict" || len(f.writes) != 0 {
			t.Fatalf("delete of last secured WLAN returned %v, writes=%d", err, len(f.writes))
		}
	})
	t.Run("ACL remains after commit", func(t *testing.T) {
		ap, f := writeAP(t, "5.0")
		f.deleteLeavesACL = true
		var failure *wireless.Failure
		if change, err := ap.Mutate(t.Context(), req, true); !errors.As(err, &failure) || failure.Code != "apply_uncertain" || change.Applied || f.commits != 1 {
			t.Fatalf("delete partial result=%+v error=%v commits=%d", change, err, f.commits)
		}
	})
}

func TestInstantBandUpdateGuards(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		alter      func(*writableInstant, *wireless.Mutation)
	}{
		{"pending", "conflict", func(f *writableInstant, _ *wireless.Mutation) { f.staged = []string{"unrelated edit"} }},
		{"foreign profile", "conflict", func(f *writableInstant, _ *wireless.Mutation) { f.profile = "native-ssid" }},
		{"associated", "conflict", func(f *writableInstant, _ *wireless.Mutation) { f.clients, f.activeClients = 1, 1 }},
		{"MPSK enabled", "operation_failed", func(f *writableInstant, _ *wireless.Mutation) { f.mpsk = "Enabled" }},
		{"local MPSK enabled", "operation_failed", func(f *writableInstant, _ *wireless.Mutation) { f.mpskLocal = "Enabled" }},
		{"incomplete access rule", "operation_failed", func(f *writableInstant, _ *wireless.Mutation) {
			f.acl = strings.TrimSuffix(stockInstantAccessRule, "\nany any IPv4/6 match any deny")
		}},
		{"ambiguous access rule", "operation_failed", func(f *writableInstant, _ *wireless.Mutation) {
			f.acl = stockInstantAccessRule + "\n" + stockInstantAccessRule
		}},
		{"BSS reports a client that network does not", "operation_failed", func(f *writableInstant, _ *wireless.Mutation) { f.activeClients = 1 }},
		{"live mode changed", "operation_failed", func(f *writableInstant, _ *wireless.Mutation) { f.fixture.mode = "Cluster" }},
		{"VLAN change", "unsupported", func(_ *writableInstant, req *wireless.Mutation) { vlan := 123; req.WLAN.VLAN = &vlan }},
		{"credential request", "unsupported", func(_ *writableInstant, req *wireless.Mutation) {
			vlan := 3997
			req.WLAN.VLAN = &vlan
			req.WLAN.Credentials = []wireless.Credential{{Passphrase: "fixture-only-secret"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, f := writeAP(t, "5.0")
			req := wireless.Mutation{Version: 1, Operation: wireless.UpdateWLAN, SSID: writeSSID,
				WLAN: &wireless.WLAN{SSID: writeSSID, Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}}}
			tc.alter(f, &req)
			change, err := ap.Mutate(t.Context(), req, true)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != tc.code || change.Applied || len(f.writes) != 0 || f.commits != 0 {
				t.Fatalf("change=%+v error=%v", change, err)
			}
		})
	}
}

func TestInstantBandUpdateUncertainDoesNotRetry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		alter   func(*writableInstant)
		commits int
	}{
		{"stage error", func(f *writableInstant) { f.failStage = true }, 0},
		{"extra staged command", func(f *writableInstant) { f.foreignPending = true }, 0},
		{"lost commit acknowledgement", func(f *writableInstant) { f.failCommit = true }, 1},
		{"commit with no native change", func(f *writableInstant) { f.ignoreCommit = true }, 1},
		{"commit changed access rule metadata", func(f *writableInstant) { f.changeACLOnCommit = true }, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, f := writeAP(t, "5.0")
			tc.alter(f)
			req := wireless.Mutation{Version: 1, Operation: wireless.UpdateWLAN, SSID: writeSSID,
				WLAN: &wireless.WLAN{SSID: writeSSID, Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}}}
			change, err := ap.Mutate(t.Context(), req, true)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != "apply_uncertain" || strings.Contains(failure.Message, "sensitive") ||
				!change.Changed || change.Applied || !f.closed || f.commits != tc.commits {
				t.Fatalf("change=%+v commit attempts=%d; unexpected outcome", change, f.commits)
			}
		})
	}
}

func TestInstantBandPreviewReportsFailingGuardWithoutNativeValues(t *testing.T) {
	for _, tc := range []struct {
		guard string
		alter func(*writableInstant)
	}{
		{"WLAN summary and BSS client counts disagree", func(f *writableInstant) { f.activeClients = 1 }},
		{"WLAN detail did not verify the passphrase field", func(f *writableInstant) { f.malformedCredential = true }},
	} {
		t.Run(tc.guard, func(t *testing.T) {
			ap, f := writeAP(t, "5.0")
			tc.alter(f)
			req := wireless.Mutation{Version: 1, Operation: wireless.UpdateWLAN, SSID: writeSSID,
				WLAN: &wireless.WLAN{SSID: writeSSID, Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}}}
			_, err := ap.Mutate(t.Context(), req, false)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != "operation_failed" || failure.Message != "Aruba Instant "+tc.guard {
				t.Fatal("preview did not return the expected fixed diagnostic")
			}
			if len(f.writes) != 0 || f.commits != 0 {
				t.Fatal("preview sent a native write")
			}
		})
	}
}
