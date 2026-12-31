package arubainstant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Add the exact filtered backup views to the same stateful native fixture
// that accepts band changes. The protected unrelated WLAN is not managed.
type instantRestoreFixture struct {
	*writableInstant
	key, otherKey string
	defaultOther  bool
	onStageRead   func(*instantRestoreFixture)
	onCommit      func(*instantRestoreFixture)
}

const otherRestoreKey = "Unrelated-Fixture-PSK"

func (f *instantRestoreFixture) Command(ctx context.Context, description, cmd string) (string, error) {
	switch cmd {
	case instantRunningWLANConfig:
		out := "version " + instantConfigVersion
		if strings.Contains(f.networks, "\nsecure") {
			out += "\nwlan ssid-profile secure\n essid Test Lab\n opmode wpa2-psk-aes\n rf-band all"
			if !f.defaultOther {
				out += "\n vlan 3997"
			}
		}
		if f.band != "" {
			out += fmt.Sprintf("\nwlan ssid-profile %s\n essid %s\n opmode wpa2-psk-aes\n vlan 3997\n rf-band %s", f.profile, writeSSID, f.band)
		}
		return out, nil
	case keyView, maskedView:
		if cmd == keyView && len(f.staged) != 0 && f.onStageRead != nil {
			f.onStageRead(f)
		}
		key := f.key
		if cmd == maskedView {
			key = keyMaskFixture
		}
		var other string
		if strings.Contains(f.networks, "\nsecure") {
			otherKey := f.otherKey
			if cmd == maskedView {
				otherKey = keyMaskFixture
			}
			other = strings.Replace(keyProjection, keyFixture, otherKey, 1)
			if f.defaultOther {
				other = strings.Replace(other, "\n vlan 3997", "", 1)
			}
			other = strings.TrimSuffix(other, "\n vlan example-wired-policy") + "\n"
		}
		return other + fmt.Sprintf("wlan ssid-profile %s\n enable\n type employee\n essid %s\n wpa-passphrase %s\n opmode wpa2-psk-aes\n vlan 3997\n rf-band %s", f.profile, writeSSID, key, f.band), nil
	case runningProfileRead:
		if f.defaultOther {
			return runningDetails, nil
		}
		return strings.Replace(runningDetails, "VLAN                   :", "VLAN                   :3997", 1), nil
	case showNetwork + " " + f.profile + instantRunningFields:
		return fmt.Sprintf("Name : %s\nESSID : %s\nStatus :Enabled\nMode :wpa2-psk-aes\nBand :%s\nVLAN :3997\nMPSK :Disabled\nMPSK-local :Disabled", f.profile, writeSSID, f.band), nil
	case "commit apply no-save":
		out, err := f.writableInstant.Command(ctx, description, cmd)
		if f.onCommit != nil {
			f.onCommit(f)
		}
		return out, err
	default:
		return f.writableInstant.Command(ctx, description, cmd)
	}
}

func restoreBandAP(t *testing.T) (*AP, *instantRestoreFixture) {
	t.Helper()
	ap, f := writeAP(t, "5.0")
	f.networks = strings.Replace(f.networks, "Default VLAN", "VLAN 3997", 1)
	f.extra = map[string]string{
		runningFilterProbe: "Networks\n" + strings.Split(exampleNetworks, "\n")[2],
		runningRFAudit:     runningRFDefaults,
	}
	native := &instantRestoreFixture{writableInstant: f, key: keyFixture, otherKey: otherRestoreKey}
	ap.ssh = native
	return ap, native
}

func restoreBandOps() []changeset.Operation[wireless.Mutation] {
	ops := bandChangeSet()
	ops[0].Mutation.WLAN.VLAN = new(3997)
	ops[0].Mutation.WLAN.Credentials = []wireless.Credential{{Passphrase: keyFixture}}
	return ops
}

func TestPrivateBandRestoreUsesGuardedNativeWriter(t *testing.T) {
	ap, f := restoreBandAP(t)
	ops := restoreBandOps()
	preview, err := ap.previewBackupBandRestore(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "planned" || len(f.writes) != 0 {
		t.Fatal("expected a read-only preview of a changing restore", err)
	}
	result, err := ap.commitBackupBandRestore(t.Context(), ops, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" || f.band != "all" || f.commits != 1 || f.key != keyFixture || len(f.writes) != 5 {
		t.Fatal("restore did not converge through one native band-only apply", err)
	}
	preview, err = ap.previewBackupBandRestore(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || preview.Steps[0].Status != "unchanged" {
		t.Fatal("restore re-preview did not confirm the configured key and band set", err)
	}
	result, err = ap.commitBackupBandRestore(t.Context(), ops, &preview)
	if err != nil || result.Attempted || f.commits != 1 || len(f.writes) != 5 {
		t.Fatal("no-op restore sent a write", err)
	}
}

func TestPrivateBandRestoreVerifiesKeysAroundNativeCommit(t *testing.T) {
	for _, when := range []string{"staging", "commit"} {
		t.Run(when, func(t *testing.T) {
			ap, f := restoreBandAP(t)
			ops := restoreBandOps()
			preview, err := ap.previewBackupBandRestore(t.Context(), ops)
			if err != nil {
				t.Fatal(err)
			}
			drift := func(f *instantRestoreFixture) { f.key = "changed-fixture-key" }
			wantCommits := 0
			if when == "staging" {
				f.onStageRead = drift
			} else {
				f.onCommit = drift
				wantCommits = 1
			}
			result, err := ap.commitBackupBandRestore(t.Context(), ops, &preview)
			if err == nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "uncertain" || f.commits != wantCommits || !f.closed || strings.Contains(err.Error(), keyFixture) || strings.Contains(err.Error(), f.key) {
				t.Fatal("credential drift was not caught or a commit was retried")
			}
		})
	}
}

func TestPrivateBandRestoreRejectsChangedKeyVLANOrRadioPolicy(t *testing.T) {
	for _, scenario := range []string{"backup changes key and band", "backup VLAN differs", "key drift", "RF policy drift", "pending drift"} {
		t.Run(scenario, func(t *testing.T) {
			ap, f := restoreBandAP(t)
			ops := restoreBandOps()
			switch scenario {
			case "backup changes key and band":
				ops[0].Mutation.WLAN.Credentials[0].Passphrase = "different-test-only-key"
			case "backup VLAN differs":
				ops[0].Mutation.WLAN.VLAN = new(3996)
			}
			preview, err := ap.previewBackupBandRestore(t.Context(), ops)
			switch scenario {
			case "backup changes key and band", "backup VLAN differs":
				var failure *wireless.Failure
				if !errors.As(err, &failure) || failure.Code != "unsupported" || len(f.writes) != 0 {
					t.Fatal("unsupported combined key/band change or VLAN replacement did not fail in preflight")
				}
				return
			case "key drift":
				f.key = "changed-fixture-key"
			case "RF policy drift":
				f.extra[runningRFAudit] = strings.Replace(runningRFDefaults, "a-channel 0 0", "a-channel 36E 12", 1)
			case "pending drift":
				f.staged = []string{"unrelated pending edit"}
			}
			if err != nil {
				t.Fatal("initial preview failed", err)
			}
			result, err := ap.commitBackupBandRestore(t.Context(), ops, &preview)
			if err == nil || result.Attempted || len(f.writes) != 0 || strings.Contains(err.Error(), keyFixture) {
				t.Fatal("stale restore reached native staging or exposed the test key")
			}
		})
	}
}
