package arubainstant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type instantNTPFixture struct {
	*fixture
	active, pending, name    string
	commits                  int
	stageDrift, failReadback bool
}

func (f *instantNTPFixture) Command(ctx context.Context, description, cmd string) (string, error) {
	switch {
	case cmd == "configure terminal" || cmd == "exit":
		f.commands = append(f.commands, cmd)
		return "", nil
	case cmd == "no ntp-server" || strings.HasPrefix(cmd, "ntp-server ") || strings.HasPrefix(cmd, "name "):
		f.commands = append(f.commands, cmd)
		f.pending = cmd
		return "", nil
	case cmd == instantPending:
		f.commands = append(f.commands, cmd)
		return f.pending, nil
	case cmd == instantNTPPeers:
		f.commands = append(f.commands, cmd)
		if f.stageDrift && f.pending != "" {
			return "ntp-server unexpected.example.test", nil
		}
		return f.active, nil
	case cmd == instantSystemName:
		f.commands = append(f.commands, cmd)
		return f.name, nil
	case cmd == "commit apply no-save":
		f.commands = append(f.commands, cmd)
		f.commits++
		if !f.failReadback {
			switch {
			case strings.HasPrefix(f.pending, "name "):
				f.name = f.pending
			case f.pending == "no ntp-server":
				f.active = ""
			default:
				f.active = f.pending
			}
		}
		f.pending = ""
		return "committing configuration...\nconfiguration committed.", nil
	default:
		return f.fixture.Command(ctx, description, cmd)
	}
}

func instantNTPWriteAP(t *testing.T) (*AP, *instantNTPFixture) {
	t.Helper()
	f := &instantNTPFixture{fixture: stock("Standalone"), name: "name fixture-ap"}
	f.extra = map[string]string{instantNTPStatus: instantNTPStatusFixture}
	ap, err := qualify(t.Context(), f, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ap.Close)
	return ap, f
}

func TestInstantNTPPreviewApplyAndRestoreDefaultPeers(t *testing.T) {
	ap, f := instantNTPWriteAP(t)
	writer := ap.WiredConnection().NTPWrite
	if writer == nil {
		t.Fatal("verified Standalone does not supply the NTP writer")
	}
	add := switches.NTPIntent{Add: &switches.NTPServer{Host: "192.0.2.53"}}
	preview, err := writer.MutateNTP(t.Context(), add, false)
	if err != nil || !preview.Changed || f.active != "" || f.commits != 0 || slices.Contains(f.commands, "configure terminal") {
		t.Fatal("NTP preview did not remain read-only", err)
	}
	apply, err := writer.MutateNTP(t.Context(), add, true)
	if err != nil || !apply.Changed || f.active != "ntp-server 192.0.2.53" || f.commits != 1 {
		t.Fatal("NTP write was not independently verified", err)
	}
	if result, err := writer.MutateNTP(t.Context(), add, true); err != nil || result.Changed || f.commits != 1 {
		t.Fatal("NTP reapply was not a no-op", err)
	}
	if result, err := writer.MutateNTP(t.Context(), switches.NTPIntent{Remove: "192.0.2.53"}, true); err != nil || !result.Changed || f.active != "" || f.commits != 2 {
		t.Fatal("removing the last explicit peer did not restore defaults", err)
	}
}

func TestInstantSystemNamePreviewApplyAndReverse(t *testing.T) {
	ap, f := instantNTPWriteAP(t)
	writer := ap.WiredConnection().SystemSettingsWrite
	if writer == nil || writer.WritableSystemSettings() != switches.SystemName {
		t.Fatal("only the verified system name should be writable")
	}
	desired := switches.SystemSettingsIntent{SystemSettings: switches.SystemSettings{Name: new("new-fixture-ap")}}
	if result, err := writer.MutateSystemSettings(t.Context(), desired, false); err != nil || !result.Changed || f.commits != 0 || slices.Contains(f.commands, "configure terminal") {
		t.Fatal("system-name preview did not remain read-only", err)
	}
	stale := desired
	stale.Expected = &switches.SystemSettings{Name: new("stale-fixture-ap")}
	if _, err := writer.MutateSystemSettings(t.Context(), stale, true); !errors.Is(err, switches.ErrConflict) || f.commits != 0 || slices.Contains(f.commands, "configure terminal") {
		t.Fatal("stale system name reached native staging", err)
	}
	if result, err := writer.MutateSystemSettings(t.Context(), desired, true); err != nil || !result.Changed || f.name != "name new-fixture-ap" || f.commits != 1 {
		t.Fatal("system-name change was not verified", err)
	}
	if result, err := writer.MutateSystemSettings(t.Context(), desired, true); err != nil || result.Changed || f.commits != 1 {
		t.Fatal("system-name reapply was not a no-op", err)
	}
	desired.SystemSettings.Name = new("fixture-ap")
	if result, err := writer.MutateSystemSettings(t.Context(), desired, true); err != nil || !result.Changed || f.name != "name fixture-ap" || f.commits != 2 {
		t.Fatal("original system name was not restored", err)
	}
}

func TestInstantNTPRejectsDriftAndReportsUncertainReadback(t *testing.T) {
	for _, name := range []string{"pending", "stale baseline", "unsupported options", "staging drift", "readback mismatch"} {
		t.Run(name, func(t *testing.T) {
			ap, f := instantNTPWriteAP(t)
			intent := switches.NTPIntent{Add: &switches.NTPServer{Host: "192.0.2.53"}}
			want, commits := switches.ErrConflict, 0
			switch name {
			case "pending":
				f.pending = "unrelated change"
			case "stale baseline":
				intent.Expected = &switches.NTPConfig{Mode: "local"}
			case "unsupported options":
				intent.Add.Version = 4
				want = switches.ErrUnsupported
			case "staging drift":
				f.stageDrift, want = true, switches.ErrApplyUncertain
			case "readback mismatch":
				f.failReadback, want, commits = true, switches.ErrApplyUncertain, 1
			}
			writer := ap.WiredConnection().NTPWrite
			if writer == nil {
				t.Fatal("no qualified writer")
			}
			if _, err := writer.MutateNTP(t.Context(), intent, true); !errors.Is(err, want) || f.commits != commits || f.closed != errors.Is(want, switches.ErrApplyUncertain) {
				t.Fatal("NTP guard returned the wrong write outcome", err)
			}
		})
	}
}
