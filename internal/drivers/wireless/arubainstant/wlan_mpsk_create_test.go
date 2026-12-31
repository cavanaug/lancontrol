package arubainstant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func instantMPSKRequest() wireless.Mutation {
	return wireless.Mutation{Version: 1, Operation: wireless.CreateWLAN, WLAN: &wireless.WLAN{
		SSID: writeSSID, Security: wireless.WPA2, Bands: []wireless.Band{wireless.Band5GHz},
		Credentials: []wireless.Credential{
			{Passphrase: "First-Fixture-Key", VLAN: new(3996)},
			{Passphrase: "Second-Fixture-Key", VLAN: new(3997)},
			{Passphrase: "Third-Fixture-Key", VLAN: new(3998)},
			{Passphrase: "Fourth-Fixture-Key", VLAN: new(3999)},
		},
	}}
}

// Model separate native running, pending, and operational surfaces. Only
// a committed delta updates the running projections and the active BSS.
type instantMPSKFixture struct {
	*instantCreateFixture
	pending, running           []string
	projectionSuffix           string
	alterPending, alterRunning func([]string) []string
	privateRead                func(string) string
	commitHook                 func()
	keyRead                    int
	swarmReads                 int
	failSwarmRead              int
}

func mpskAP(t *testing.T) (*AP, *instantMPSKFixture) {
	t.Helper()
	ap, base := createAP(t)
	ap.verifiedOnly = false
	f := &instantMPSKFixture{instantCreateFixture: base}
	ap.ssh = f
	return ap, f
}

func (f *instantMPSKFixture) Command(ctx context.Context, description, cmd string) (string, error) {
	if filter, ok := strings.CutSuffix(cmd, instantKeyFilterWithMPSK); ok {
		out, err := f.Command(ctx, description, filter+instantKeyFilter)
		return out + "\nwlan mpsk-local " + f.profile + "\n type guest", err
	}
	if strings.HasPrefix(cmd, "show running-config no-encrypt | include ") && cmd != keyView {
		f.keyRead++
		if len(f.running) == 0 {
			return "", errors.New("fixture forbids premature private MPSK read")
		}
		filter, err := regexp.Compile(strings.TrimPrefix(cmd, "show running-config no-encrypt | include "))
		if err != nil {
			return "", errors.New("invalid private fixture filter")
		}
		// Model the device-side filter, including another MPSK section with
		// a colliding row label and an unrelated private value.
		var lines []string
		for _, line := range []string{"wlan mpsk-local existing", " mpsk-local-passphrase k1 Unrelated-MPSK-Canary foreign-role"} {
			if filter.MatchString(line) {
				return "", errors.New("private projection is not scoped to owned roles")
			}
		}
		for _, line := range f.running {
			if !strings.HasPrefix(line, "wlan ") {
				line = " " + line
			}
			if filter.MatchString(line) {
				lines = append(lines, line)
			}
		}
		out := strings.Join(lines, "\n")
		if f.privateRead != nil {
			out = f.privateRead(out)
		}
		return out, nil
	}
	if strings.HasPrefix(cmd, "show running-config | include ") && cmd != maskedView {
		lines := []string{"wlan ssid-profile secure", " opmode wpa2-psk-aes", ""}
		if len(f.running) == 0 && slices.Contains(f.pending, "wlan mpsk-local "+f.profile) {
			lines = append(lines, "wlan mpsk-local "+f.profile, "")
		}
		for _, line := range f.running {
			switch {
			case strings.HasPrefix(line, "wlan "):
				lines = append(lines, line)
			case line == "exit":
				lines = append(lines, "")
			case line == "disable": // An enabled running profile has only one status.
			case strings.HasPrefix(line, "mpsk-local-passphrase "):
				words := strings.Fields(line)
				lines = append(lines, " "+words[0]+" "+words[1]+" "+strings.Repeat("ab", 24)+" "+words[3])
			default:
				lines = append(lines, " "+line)
			}
		}
		return strings.Join(lines, "\n") + f.projectionSuffix, nil
	}
	switch cmd {
	case showMode:
		f.swarmReads++
		if f.swarmReads == f.failSwarmRead {
			return "", errors.New("First-Fixture-Key")
		}
	case "configure terminal":
		f.mode = "config"
		f.writes = append(f.writes, cmd)
		return instantConfigBanner, nil
	case "commit apply no-save":
		f.commits++
		if f.failCommit {
			return "", errors.New("First-Fixture-Key")
		}
		f.running, f.pending = slices.Clone(f.pending), nil
		if f.alterRunning != nil {
			f.running = f.alterRunning(f.running)
		}
		f.band = "5.0"
		if f.commitHook != nil {
			f.commitHook()
		}
		return "committing configuration...\nconfiguration committed.", nil
	case instantPending:
		pending := slices.Clone(f.pending)
		if f.alterPending != nil && len(pending) != 0 {
			pending = f.alterPending(pending)
		}
		return strings.Join(pending, "\n"), nil
	case showNetwork:
		out, err := f.writableInstant.Command(ctx, description, cmd)
		if f.band != "" {
			out = strings.Replace(out, "None  WPA2-AES  VLAN 3997  Enabled", "None  WPA2-AES  Default VLAN  Enabled", 1)
		}
		return out, err
	case showNetwork + " " + f.profile + ` | include ^(Name|ESSID|Band|Mode|Status|MPSK|MPSK-local)[[:space:]]*:`:
		return fmt.Sprintf("Name :%s\nESSID :%s\nBand :5.0\nMode :mpsk-local\nStatus :Enabled\nMPSK :Disabled\nMPSK-local :Enabled", f.profile, writeSSID), nil
	case showNetwork + " " + f.profile + instantRunningFields:
		return fmt.Sprintf("Name :%s\nESSID :%s\nBand :5.0\nMode :mpsk-local\nStatus :Enabled\nVLAN :\nMPSK :Disabled\nMPSK-local :Enabled", f.profile, writeSSID), nil
	case keyView, maskedView:
		if len(f.running) != 0 {
			key := f.otherKey
			if cmd == maskedView {
				key = strings.Repeat("ab", 24)
			}
			other := strings.TrimSuffix(strings.Replace(strings.Replace(keyProjection, keyFixture, key, 1), "\n vlan 3997", "", 1), "\n vlan example-wired-policy")
			return other + fmt.Sprintf("\n\nwlan ssid-profile %s\n enable\n type employee\n essid %s\n opmode mpsk-local\n rf-band 5.0", f.profile, writeSSID), nil
		}
	}
	if strings.HasPrefix(cmd, "show ") {
		return f.instantCreateFixture.Command(ctx, description, cmd)
	}
	f.writes = append(f.writes, cmd)
	if cmd == "exit" && f.mode == "config" {
		f.mode = "exec"
		return "", nil
	}
	switch {
	case strings.HasPrefix(cmd, "wlan access-rule ") && f.mode == "config":
		f.mode = "acl"
	case strings.HasPrefix(cmd, "wlan mpsk-local ") && f.mode == "config":
		f.mode = "mpsk"
	case strings.HasPrefix(cmd, "wlan ssid-profile ") && f.mode == "config":
		f.mode = "profile"
	case cmd == "exit" && f.mode != "exec":
		f.mode = "config"
	case f.mode == "acl" && (strings.HasPrefix(cmd, "vlan ") || cmd == "rule any any match any any any permit"):
	case f.mode == "mpsk" && strings.HasPrefix(cmd, "mpsk-local-passphrase "):
	case f.mode == "profile" && (slices.Contains([]string{"disable", "type employee", "opmode mpsk-local", "rf-band 5.0", "enable"}, cmd) || strings.HasPrefix(cmd, "essid ") || strings.HasPrefix(cmd, "mpsk-local ")):
	default:
		return "", errors.New("unexpected or wrong-mode native write")
	}
	f.pending = append(f.pending, cmd)
	return "", nil
}

func TestInstantMPSKCreateDraftPreviewsAndAppliesFourExactBindings(t *testing.T) {
	ap, f := mpskAP(t)
	req := instantMPSKRequest()
	caps, err := ap.Capabilities(t.Context())
	if err != nil || req.CheckCapabilities(caps) != nil {
		t.Fatal("draft API does not admit four explicit VLANs", err)
	}
	preview, err := ap.Mutate(t.Context(), req, false)
	if err != nil || !preview.Changed || preview.Applied || len(f.writes) != 0 || f.keyRead != 0 {
		t.Fatal("preview did not remain read-only", err)
	}
	result, err := ap.Mutate(t.Context(), req, true)
	if err != nil || !result.Applied || result.SavedConfigurationVerified || f.commits != 1 || f.keyRead == 0 || f.otherKey != otherRestoreKey {
		t.Fatal("did not verify all four bindings and the unrelated WLAN", err)
	}
	want := []string{"configure terminal"}
	for _, c := range req.WLAN.Credentials {
		want = append(want, fmt.Sprintf("wlan access-rule %s-v%d", f.profile[:24], *c.VLAN), fmt.Sprintf("vlan %d", *c.VLAN), "rule any any match any any any permit", "exit")
	}
	want = append(want, "wlan mpsk-local "+f.profile)
	for i, c := range req.WLAN.Credentials {
		want = append(want, fmt.Sprintf("mpsk-local-passphrase k%d %s %s-v%d", i+1, c.Passphrase, f.profile[:24], *c.VLAN))
	}
	want = append(want, "exit", "wlan ssid-profile "+f.profile, "disable", "type employee", "essid "+writeSSID, "opmode mpsk-local", "mpsk-local "+f.profile, "rf-band 5.0", "enable", "exit", "exit")
	if !slices.Equal(want, f.writes) {
		t.Fatal("unexpected native staging")
	}
	for _, value := range []any{result, preview} {
		b, err := json.Marshal(value)
		if err != nil || strings.Contains(string(b), "Fixture-Key") || strings.Contains(string(b), otherRestoreKey) {
			t.Fatal("public result retained a secret")
		}
	}
	var failure *wireless.Failure
	if _, err := ap.Mutate(t.Context(), req, true); !errors.As(err, &failure) || failure.ConflictReason != "ssid_already_exists" || f.commits != 1 || !slices.Equal(want, f.writes) {
		t.Fatal("duplicate create did not fail before staging", err)
	}
	if _, err := ap.RunningConfigForBackup(t.Context()); !errors.As(err, &failure) || failure.Code != "unsupported" {
		t.Fatal("private post-create readback incorrectly enabled Local MPSK backup", err)
	}
	del := wireless.Mutation{Version: 1, Operation: wireless.DeleteWLAN, SSID: req.WLAN.SSID}
	if _, err := ap.Mutate(t.Context(), del, true); err == nil || !slices.Equal(want, f.writes) || f.commits != 1 {
		t.Fatal("create support expanded the delete scope", err)
	}
}

func TestInstantMPSKStagedCreateBindsExactIntent(t *testing.T) {
	ap, f := mpskAP(t)
	ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: instantMPSKRequest()}}
	preview, err := ap.PreviewChangeSet(t.Context(), ops)
	if err != nil || len(preview.Steps) != 1 || len(f.writes) != 0 {
		t.Fatal("staged Local MPSK preview was not read-only", err)
	}
	want := `"credential_vlans":[3996,3997,3998,3999]`
	body, err := json.Marshal(preview)
	if err != nil || !strings.Contains(string(body), want) || strings.Contains(string(body), "Fixture-Key") {
		t.Fatal("the preview did not show exactly the non-secret VLAN mapping")
	}
	*ops[0].Mutation.WLAN.Credentials[2].VLAN = 4000
	var failure *wireless.Failure
	result, err := ap.CommitChangeSet(t.Context(), ops, &preview)
	if !errors.As(err, &failure) || failure.ConflictReason != "stale_preview" || result.Attempted || len(f.writes) != 0 {
		t.Fatal("changed key/VLAN intent reached native staging", err)
	}
	*ops[0].Mutation.WLAN.Credentials[2].VLAN = 3998
	f.otherKey = "Changed-Fixture-Key"
	result, err = ap.CommitChangeSet(t.Context(), ops, &preview)
	if !errors.As(err, &failure) || failure.ConflictReason != "state_changed" || result.Attempted || len(f.writes) != 0 {
		t.Fatal("stale native peer baseline reached staging", err)
	}
	f.otherKey = otherRestoreKey
	result, err = ap.CommitChangeSet(t.Context(), ops, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 1 || result.Steps[0].Status != "verified" || f.commits != 1 {
		t.Fatal("original staged Local MPSK create was not verified", err)
	}
}

func TestInstantMPSKCreateRefusesForeignReferencesToOwnedNames(t *testing.T) {
	ap, f := mpskAP(t)
	f.projectionSuffix = "\n\nwlan mpsk-local existing\n mpsk-local-passphrase k1 0000000000000000 " + f.profile[:24] + "-v3996"
	var failure *wireless.Failure
	if _, err := ap.Mutate(t.Context(), instantMPSKRequest(), true); !errors.As(err, &failure) || failure.ConflictReason != "wlan_namespace_taken" || len(f.writes) != 0 {
		t.Fatal("create would activate a pre-existing key's role reference", err)
	}
}

func TestInstantMPSKReadErrorsCannotExposeNativeText(t *testing.T) {
	ap, f := mpskAP(t)
	f.failSwarmRead = 2 // The unrelated private-baseline inventory read.
	_, err := ap.Mutate(t.Context(), instantMPSKRequest(), true)
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "operation_failed" || strings.Contains(err.Error(), "Fixture-Key") || len(f.writes) != 0 {
		t.Fatal("the driver did not redact a failed read")
	}
}

func TestInstantMPSKCreateNeverCommitsAnUnexpectedPendingDelta(t *testing.T) {
	ap, f := mpskAP(t)
	f.alterPending = func(lines []string) []string {
		return append(lines, "foreign pending edit")
	}
	change, err := ap.Mutate(t.Context(), instantMPSKRequest(), true)
	var failure *wireless.Failure
	if !errors.As(err, &failure) || failure.Code != "apply_uncertain" || change.Applied || f.commits != 0 || !f.closed || strings.Contains(err.Error(), "foreign pending") {
		t.Fatal("foreign staged changes were not safely rejected", err)
	}
}

func TestInstantMPSKCreateReportsUncertainWhenAnyBindingOrPeerDiffers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*instantMPSKFixture)
	}{
		{"wrong key", func(f *instantMPSKFixture) {
			f.privateRead = func(s string) string { return strings.Replace(s, "First-Fixture-Key", "Changed-Fixture-Key", 1) }
		}},
		{"wrong role VLAN", func(f *instantMPSKFixture) {
			f.alterRunning = func(lines []string) []string {
				lines[slices.Index(lines, "vlan 3998")] = "vlan 4000"
				return lines
			}
		}},
		{"unexpected extra key", func(f *instantMPSKFixture) {
			f.alterRunning = func(lines []string) []string {
				i := slices.IndexFunc(lines, func(s string) bool { return strings.HasPrefix(s, "mpsk-local-passphrase") })
				return slices.Insert(lines, i, "mpsk-local-passphrase k5 Changed-Fixture-Key foreign-role")
			}
		}},
		{"unrelated secured key changed", func(f *instantMPSKFixture) {
			f.commitHook = func() { f.otherKey = "Changed-Fixture-Key" }
		}},
		{"lost acknowledgement", func(f *instantMPSKFixture) { f.failCommit = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, f := mpskAP(t)
			tc.alter(f)
			change, err := ap.Mutate(t.Context(), instantMPSKRequest(), true)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != "apply_uncertain" || change.Applied || f.commits != 1 || !f.closed || strings.Contains(err.Error(), "Fixture-Key") {
				t.Fatal("unverified native commit was not reported as uncertain without retry", err)
			}
		})
	}
}

func TestInstantMPSKCreateGuardRejectsUnsupportedInputsWithoutNativeWrites(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		alter      func(*AP, *instantMPSKFixture, *wireless.Mutation)
	}{
		{"verified only", "unsupported", func(ap *AP, _ *instantMPSKFixture, _ *wireless.Mutation) { ap.verifiedOnly = true }},
		{"wrong band", "unsupported", func(_ *AP, _ *instantMPSKFixture, req *wireless.Mutation) {
			req.WLAN.Bands = []wireless.Band{wireless.Band2GHz}
		}},
		{"implicit VLAN", "unsupported", func(_ *AP, _ *instantMPSKFixture, req *wireless.Mutation) {
			req.WLAN.VLAN = new(3998)
			req.WLAN.Credentials[2].VLAN = nil
		}},
		{"unsafe key", "unsupported", func(_ *AP, _ *instantMPSKFixture, req *wireless.Mutation) {
			req.WLAN.Credentials[2].Passphrase = "Canary Fixture-Key"
		}},
		{"another profile", "conflict", func(_ *AP, f *instantMPSKFixture, _ *wireless.Mutation) {
			f.networks = strings.ReplaceAll(f.networks, "Test Lab", writeSSID)
			f.bss = strings.ReplaceAll(f.bss, "Test Lab", writeSSID)
		}},
		{"orphan role", "conflict", func(_ *AP, f *instantMPSKFixture, _ *wireless.Mutation) {
			f.projectionSuffix = "\n\nwlan access-rule " + strings.ToUpper(f.profile[:24]) + "-v3998\n vlan 10"
		}},
		{"orphan MPSK", "conflict", func(_ *AP, f *instantMPSKFixture, _ *wireless.Mutation) {
			f.projectionSuffix = "\n\nwlan mpsk-local " + f.profile
		}},
		{"pending", "conflict", func(_ *AP, f *instantMPSKFixture, _ *wireless.Mutation) { f.pending = []string{"foreign edit"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ap, f := mpskAP(t)
			req := instantMPSKRequest()
			tc.alter(ap, f, &req)
			_, err := ap.Mutate(t.Context(), req, true)
			var failure *wireless.Failure
			if !errors.As(err, &failure) || failure.Code != tc.code || len(f.writes) != 0 || f.commits != 0 || strings.Contains(err.Error(), "Fixture-Key") {
				t.Fatal("ineligible create did not fail before staging", err)
			}
			if ap.verifiedOnly {
				caps, err := ap.Capabilities(t.Context())
				if err != nil || caps.PPSK || caps.CredentialVLAN {
					t.Fatal("verified-only exposed unqualified Local MPSK flags")
				}
			}
		})
	}
}
