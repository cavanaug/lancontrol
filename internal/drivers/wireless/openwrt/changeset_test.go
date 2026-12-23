package openwrt

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cavanaug/switchctl/internal/changeset"
	"github.com/cavanaug/switchctl/internal/wireless"
)

const (
	changeSetSecondSSID = "fixture secondary"
	changeSetSecondKey  = "fixture-secondary-key"
)

func wlanChangeSetService(t *testing.T, d *Device) changeset.Service[wireless.Mutation] {
	t.Helper()
	service, ok := any(d).(changeset.Service[wireless.Mutation])
	if !ok {
		t.Fatal("OpenWrt device does not implement WLAN change sets")
	}
	return service
}

func fixtureWLANTwoCreates() []changeset.Operation[wireless.Mutation] {
	first, second := fixtureCreate(), fixtureCreate()
	second.WLAN.SSID = changeSetSecondSSID
	second.WLAN.Credentials[0].Passphrase = changeSetSecondKey
	*second.WLAN.VLAN = 40
	return []changeset.Operation[wireless.Mutation]{{Step: 2, Mutation: first}, {Step: 5, Mutation: second}}
}

func fixtureSecondWLANConfig(config, network string) string {
	section := ownedWLANSection(changeSetSecondSSID, "radio1")
	return strings.Replace(config, `},"network":`, `,"`+section+`":{".type":"wifi-iface",".anonymous":false,
		"device":"radio1","mode":"ap","ssid":"fixture secondary","encryption":"psk2",
		"network":"`+network+`","key":"fixture-secondary-key"}},"network":`, 1)
}

func fixtureSecondWLANRuntime(runtime, network string) string {
	section := ownedWLANSection(changeSetSecondSSID, "radio1")
	before := strings.TrimSuffix(runtime, `]}}`)
	if !strings.HasSuffix(before, `[`) {
		before += ","
	}
	return before + `{"section":"` + section + `","ifname":"phy1-ap2",
		"ssid":"fixture secondary","mode":"ap","encryption":"psk2","network":["` + network + `"]}]}}`
}

func assertWLANChangeSetRedacted(t *testing.T, value any) {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil || strings.Contains(string(body), "fixture'PSK") || strings.Contains(string(body), changeSetSecondKey) {
		t.Fatal("wireless change set output was not serializable without secrets")
	}
}

func mutationCommandCount(f *mutationFixture, label string) int {
	count := 0
	for _, command := range f.commands {
		if command == label {
			count++
		}
	}
	return count
}

func TestWLANChangeSetCreatesDistinctSSIDsInOneTransaction(t *testing.T) {
	device, f := newMutationFixture(t)
	service := wlanChangeSetService(t, device)
	operations := fixtureWLANTwoCreates()

	preview, err := service.PreviewChangeSet(t.Context(), operations)
	if err != nil || len(preview.Steps) != 2 || preview.Steps[0].Step != 2 || preview.Steps[1].Step != 5 {
		t.Fatalf("could not preview both steps in order: %v", err)
	}
	for _, step := range preview.Steps {
		if step.Status != "planned" || step.Before != nil || step.After == nil || len(step.Warnings) == 0 {
			t.Fatal("preview did not show the planned WLAN and persistence warnings")
		}
	}
	if f.writeCommand != "" || mutationCommandCount(f, "WLAN mutation configuration") != 1 ||
		mutationCommandCount(f, "WLAN mutation runtime") != 1 {
		t.Fatal("preview must use one config and runtime baseline with no writes")
	}
	assertWLANChangeSetRedacted(t, preview)
	f.config = append(f.config, fixtureSecondWLANConfig(fixtureManagedConfig(mutationFixtureKey, "guest"), "iot"))
	f.runtime = append(f.runtime, fixtureSecondWLANRuntime(fixtureManagedRuntime("guest"), "iot"))

	result, err := service.CommitChangeSet(t.Context(), operations, &preview)
	if err != nil || !result.Attempted || len(result.Steps) != 2 {
		t.Fatalf("could not commit both WLANs: %v", err)
	}
	for _, step := range result.Steps {
		if step.Status != "verified" || step.Persistence == nil || step.Persistence.SaveMode != "automatic" {
			t.Fatalf("step %d was not verified with automatic save", step.Step)
		}
	}
	if mutationCommandCount(f, "WLAN mutation apply") != 1 ||
		strings.Count(f.writeCommand, "commit wireless") != 1 ||
		!strings.Contains(f.writeCommand, "network.interface.guest status") ||
		!strings.Contains(f.writeCommand, "network.interface.iot status") {
		t.Fatal("the WLANs did not share one guarded native commit")
	}
	edits := f.payload()
	if len(edits) != 14 || edits[0].Section != fixtureBSS ||
		edits[7].Section != ownedWLANSection(changeSetSecondSSID, "radio1") {
		t.Fatal("transaction did not contain both scoped WLAN deltas in order")
	}
	assertWLANChangeSetRedacted(t, result)
}

func TestWLANChangeSetRejectsRepeatedSSIDAndStalePreview(t *testing.T) {
	t.Run("repeated SSID", func(t *testing.T) {
		device, f := newMutationFixture(t)
		operations := fixtureWLANTwoCreates()
		operations[1].Mutation.WLAN.SSID = operations[0].Mutation.WLAN.SSID
		result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), operations, nil)
		assertMutationCode(t, err, "unsupported")
		if result.Attempted || f.writeCommand != "" || result.Steps[0].Status != "not_attempted" ||
			result.Steps[1].Status != "failed_before_write" {
			t.Fatal("an overlapping plan reached the write path")
		}
	})
	t.Run("stale preview", func(t *testing.T) {
		device, f := newMutationFixture(t)
		service := wlanChangeSetService(t, device)
		operations := fixtureWLANTwoCreates()
		preview, err := service.PreviewChangeSet(t.Context(), operations)
		if err != nil {
			t.Fatal(err)
		}
		f.config[0] = strings.Replace(f.config[0], wifiFixtureHash, networkFixtureHash, 1)
		result, err := service.CommitChangeSet(t.Context(), operations, &preview)
		assertMutationCode(t, err, "conflict")
		if result.Attempted || f.writeCommand != "" {
			t.Fatal("a stale preview reached the write path")
		}
	})
	t.Run("credential intent changed", func(t *testing.T) {
		device, f := newMutationFixture(t)
		service := wlanChangeSetService(t, device)
		operations := fixtureWLANTwoCreates()
		preview, err := service.PreviewChangeSet(t.Context(), operations)
		if err != nil {
			t.Fatal(err)
		}
		operations[1].Mutation.WLAN.Credentials[0].Passphrase = "changed-fixture-key"
		result, err := service.CommitChangeSet(t.Context(), operations, &preview)
		assertMutationCode(t, err, "conflict")
		if result.Attempted || f.writeCommand != "" {
			t.Fatal("a different credential intent matched the preview")
		}
	})
	t.Run("different device", func(t *testing.T) {
		first, _ := newMutationFixture(t)
		second, f := newMutationFixture(t)
		operations := fixtureWLANTwoCreates()
		preview, err := wlanChangeSetService(t, first).PreviewChangeSet(t.Context(), operations)
		if err != nil {
			t.Fatal(err)
		}
		result, err := wlanChangeSetService(t, second).CommitChangeSet(t.Context(), operations, &preview)
		assertMutationCode(t, err, "conflict")
		if result.Attempted || f.writeCommand != "" {
			t.Fatal("a preview crossed device sessions")
		}
	})
}

func TestWLANChangeSetRejectsAnUnexpectedRunningSectionBeforeWrite(t *testing.T) {
	device, f := newMutationFixture(t)
	// The section name belongs to the requested SSID, but this running
	// interface is not owned by the saved configuration or named by the request.
	f.runtime[0] = strings.Replace(fixtureManagedRuntime("guest"), "fixture's guest", "unexpected AP", 1)
	result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), fixtureWLANTwoCreates(), nil)
	assertMutationCode(t, err, "conflict")
	if result.Attempted || f.writeCommand != "" || result.Steps[0].Status != "failed_before_write" {
		t.Fatal("the orphaned running section reached the write path")
	}
}

func TestWLANChangeSetCapabilityUsesExactWLANWriteGate(t *testing.T) {
	device, f := newMutationFixture(t)
	caps, err := device.Capabilities(t.Context())
	if err != nil || !caps.ChangeSetWrite {
		t.Fatal("qualified WLAN mutation device did not advertise change-set writes")
	}
	device.session = mutationReadOnlyRunner{runner: f}
	caps, err = device.Capabilities(t.Context())
	if err != nil || caps.ChangeSetWrite {
		t.Fatal("read-only transport advertised change-set writes")
	}
	device.session = f
	device.identity.Firmware += "-unqualified"
	caps, err = device.Capabilities(t.Context())
	if err != nil || caps.ChangeSetWrite {
		t.Fatal("unqualified firmware advertised change-set writes")
	}
	_, err = wlanChangeSetService(t, device).CommitChangeSet(t.Context(), fixtureWLANTwoCreates(), nil)
	assertMutationCode(t, err, "unsupported")
	if len(f.commands) != 0 {
		t.Fatal("unqualified firmware reached native commands")
	}
}

func TestWLANChangeSetTracksWhetherNativeWriteWasAttempted(t *testing.T) {
	tests := []struct {
		name, status, code, stepStatus string
		nativeError, attempted         bool
	}{
		{name: "device lock busy", status: "busy", code: "conflict", stepStatus: "failed_before_write"},
		{name: "native guard drift", status: "stale", code: "conflict", stepStatus: "failed_before_write"},
		{name: "could not open channel", status: "not_started", code: "unavailable", stepStatus: "failed_before_write", nativeError: true},
		{name: "native staging failed", status: "stage_failed", code: "unavailable", stepStatus: "failed_before_write"},
		{name: "lost response", code: "apply_uncertain", stepStatus: "uncertain", nativeError: true, attempted: true},
		{name: "reload failure", status: "reload_failed", code: "apply_uncertain", stepStatus: "uncertain", attempted: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			device, f := newMutationFixture(t)
			f.config = append(f.config, fixtureSecondWLANConfig(fixtureManagedConfig(mutationFixtureKey, "guest"), "iot"))
			f.writeStatus = tt.status
			if tt.nativeError {
				f.writeError = errors.New(changeSetSecondKey)
			}
			result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), fixtureWLANTwoCreates(), nil)
			assertMutationCode(t, err, tt.code)
			if strings.Contains(err.Error(), changeSetSecondKey) || result.Attempted != tt.attempted || len(result.Steps) != 2 {
				t.Fatal("incorrect write attempt information")
			}
			for _, step := range result.Steps {
				if step.Status != tt.stepStatus || (step.Persistence != nil) != tt.attempted ||
					step.Persistence != nil && step.Persistence.SaveMode != "automatic" {
					t.Fatalf("incorrect native outcome for step %d", step.Step)
				}
			}
			assertWLANChangeSetRedacted(t, result)
		})
	}
}

func TestWLANChangeSetDoesNotRewriteAnUnchangedWLAN(t *testing.T) {
	device, f := newMutationFixture(t)
	existingConfig := fixtureManagedConfig(mutationFixtureKey, "guest")
	existingRuntime := fixtureManagedRuntime("guest")
	f.config = []string{existingConfig, fixtureSecondWLANConfig(existingConfig, "iot")}
	f.runtime = []string{existingRuntime, fixtureSecondWLANRuntime(existingRuntime, "iot")}
	ops := fixtureWLANTwoCreates()
	existing := &ops[0].Mutation
	existing.Operation, existing.SSID = wireless.UpdateWLAN, existing.WLAN.SSID
	existing.WLAN.Credentials = nil

	result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), ops, nil)
	if err != nil || !result.Attempted || result.Steps[0].Status != "unchanged" || result.Steps[0].Persistence != nil ||
		result.Steps[1].Status != "verified" {
		t.Fatalf("unchanged WLAN was not preserved in a successful change set: %v", err)
	}
	if edits := f.payload(); len(edits) != 7 || slices.ContainsFunc(edits, func(edit wlanEdit) bool {
		return edit.Section == fixtureBSS
	}) {
		t.Fatal("the combined transaction rewrote the unchanged WLAN")
	}
}

func TestWLANChangeSetUncertainReloadDoesNotConfirmUnchangedRunningWLAN(t *testing.T) {
	device, f := newMutationFixture(t)
	existingConfig := fixtureManagedConfig(mutationFixtureKey, "guest")
	f.config = []string{existingConfig, fixtureSecondWLANConfig(existingConfig, "iot")}
	f.runtime[0] = fixtureManagedRuntime("guest")
	f.writeStatus = "reload_failed"
	ops := fixtureWLANTwoCreates()
	existing := &ops[0].Mutation
	existing.Operation, existing.SSID = wireless.UpdateWLAN, existing.WLAN.SSID
	existing.WLAN.Credentials = nil

	result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), ops, nil)
	assertMutationCode(t, err, "apply_uncertain")
	if !result.Attempted || result.Steps[0].Status != "uncertain" || result.Steps[0].Persistence != nil ||
		result.Steps[1].Status != "uncertain" || result.Steps[1].Persistence == nil || result.Steps[1].Persistence.SaveMode != "automatic" {
		t.Fatal("the failed reload left both WLANs' runtime uncertain, but only the changed one attempted a write")
	}
}

func TestWLANChangeSetDeletesAndUpdatesDistinctSSIDsInOneTransaction(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config = []string{
		fixtureSecondWLANConfig(fixtureManagedConfig(mutationFixtureKey, "guest"), "iot"),
		fixtureSecondWLANConfig(mutationConfig(wifiFixtureRadios, networkFixture), "guest"),
	}
	f.runtime = []string{
		fixtureSecondWLANRuntime(fixtureManagedRuntime("guest"), "iot"),
		fixtureSecondWLANRuntime(wifiFixtureRuntime, "guest"),
	}
	ops := fixtureWLANTwoCreates()
	ops[0].Mutation = wireless.Mutation{Version: 1, Operation: wireless.DeleteWLAN, SSID: ops[0].Mutation.WLAN.SSID}
	second := &ops[1].Mutation
	second.Operation, second.SSID = wireless.UpdateWLAN, second.WLAN.SSID
	second.WLAN.Credentials = nil
	*second.WLAN.VLAN = 50

	result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), ops, nil)
	if err != nil || !result.Attempted || result.Steps[0].Status != "verified" || result.Steps[1].Status != "verified" {
		t.Fatalf("could not verify both the delete and VLAN change: %v", err)
	}
	want := []wlanEdit{
		{Section: fixtureBSS, Delete: true},
		{Section: ownedWLANSection(changeSetSecondSSID, "radio1"), Option: "network", Value: "guest"},
	}
	if !slices.Equal(f.payload(), want) {
		t.Fatal("delete plus VLAN change sent an unrelated native edit")
	}
}

func TestWLANChangeSetRejectsGroupedPPSKButPreservesSingleStep(t *testing.T) {
	t.Run("grouped", func(t *testing.T) {
		device, f := newMutationFixture(t)
		device.ppskCapable = true
		ops := fixtureWLANTwoCreates()
		ops[0].Mutation = ppskRequest()
		result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), ops, nil)
		assertMutationCode(t, err, "unsupported")
		if result.Attempted || f.writeCommand != "" || result.Steps[0].Status != "failed_before_write" {
			t.Fatal("the unqualified PPSK group reached the write path")
		}
	})
	t.Run("one step", func(t *testing.T) {
		device, f := newMutationFixture(t)
		device.ppskCapable, device.credentialVLANCapable = true, true
		req := ppskRequest()
		req.WLAN.Credentials[1].VLAN = new(40)
		f.config = append(f.config, splitVLANConfig())
		f.runtime = append(f.runtime, splitVLANRuntime())
		f.runtimeKeys = []string{splitVLANStationFile}
		ops := []changeset.Operation[wireless.Mutation]{{Step: 2, Mutation: req}}
		result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), ops, nil)
		if err != nil || !result.Attempted || result.Steps[0].Status != "verified" ||
			result.Steps[0].Persistence == nil || result.Steps[0].Persistence.SaveMode != "automatic" {
			t.Fatalf("the qualified one-step PPSK change did not verify: %v", err)
		}
		assertWLANChangeSetRedacted(t, result)
	})
}

func TestWLANChangeSetRejectsMixedRadioUpdateBeforeWrite(t *testing.T) {
	device, f := newMutationFixture(t)
	device.radioWriteRadios = map[string]bool{"radio1": true}
	caps, err := device.Capabilities(t.Context())
	if err != nil || !caps.ChangeSetWrite || !caps.RadioWrite {
		t.Fatalf("fixture must advertise WLAN change sets and one-shot radio writes: %v", err)
	}
	ops := []changeset.Operation[wireless.Mutation]{
		{Step: 2, Mutation: fixtureCreate()},
		{Step: 5, Mutation: fixtureUpdateRadio(nil, nil, new(18))},
	}
	service := wlanChangeSetService(t, device)

	preview, err := service.PreviewChangeSet(t.Context(), ops)
	assertMutationCode(t, err, "unsupported")
	if len(preview.Steps) != 0 || preview.Baseline != nil || f.writeCommand != "" {
		t.Fatal("an unsupported mixed draft produced a preview or reached the write path")
	}

	result, err := service.CommitChangeSet(t.Context(), ops, nil)
	assertMutationCode(t, err, "unsupported")
	if result.Attempted || f.writeCommand != "" || len(result.Steps) != 2 {
		t.Fatal("an unsupported mixed draft attempted a write or lost its step results")
	}
	if wlan, radio := result.Steps[0], result.Steps[1]; wlan.Step != 2 || wlan.Status != "not_attempted" ||
		radio.Step != 5 || radio.Status != "failed_before_write" || wlan.Persistence != nil || radio.Persistence != nil {
		t.Fatal("the WLAN step should be left untouched and the radio step rejected before writing")
	}
}

func TestWLANChangeSetRejectsUnverifiableInPlaceSinglePSKReplacement(t *testing.T) {
	device, f := newMutationFixture(t)
	f.config[0] = fixtureManagedConfig(mutationFixtureKey, "guest")
	f.runtime[0] = fixtureManagedRuntime("guest")
	req := fixtureCreate()
	req.Operation, req.SSID = wireless.UpdateWLAN, req.WLAN.SSID
	req.WLAN.Credentials[0].Passphrase = changeSetSecondKey

	result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(),
		[]changeset.Operation[wireless.Mutation]{{Step: 2, Mutation: req}}, nil)
	assertMutationCode(t, err, "unsupported")
	if result.Attempted || f.writeCommand != "" || result.Steps[0].Status != "failed_before_write" {
		t.Fatal("an in-place key replacement cannot be verified by runtime BSS metadata")
	}
}

func TestWLANChangeSetDetectsUnrelatedSavedConfigurationDrift(t *testing.T) {
	device, f := newMutationFixture(t)
	saved := fixtureSecondWLANConfig(fixtureManagedConfig(mutationFixtureKey, "guest"), "iot")
	f.config = append(f.config, strings.Replace(saved, `"band":"2g"`, `"band":"2g","disabled":"1"`, 1))
	f.runtime = append(f.runtime, fixtureSecondWLANRuntime(fixtureManagedRuntime("guest"), "iot"))
	result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), fixtureWLANTwoCreates(), nil)
	assertMutationCode(t, err, "apply_uncertain")
	if !result.Attempted || len(result.Steps) != 2 {
		t.Fatal("lost the result of the combined write")
	}
	for _, step := range result.Steps {
		if step.Status != "uncertain" || step.Persistence == nil || step.Persistence.SaveMode != "automatic" {
			t.Fatal("unrelated saved configuration changed but was reported as verified")
		}
	}
}

func TestWLANChangeSetDoesNotVerifyUnrelatedRunningWLANDrift(t *testing.T) {
	const other = `"interfaces":[{"section":"other",
		"ifname":"phy0-ap0","ssid":"unchanged AP","mode":"ap","encryption":"none"}]`
	running := fixtureSecondWLANRuntime(fixtureManagedRuntime("guest"), "iot")
	for _, tt := range []struct {
		name, baseline, readback string
	}{
		{"disappears", strings.Replace(wifiFixtureRuntime, `"interfaces":[]`, other, 1), running},
		{"appears", wifiFixtureRuntime, strings.Replace(running, `"interfaces":[]`, other, 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			device, f := newMutationFixture(t)
			f.runtime = []string{tt.baseline, tt.readback}
			f.config = append(f.config, fixtureSecondWLANConfig(fixtureManagedConfig(mutationFixtureKey, "guest"), "iot"))
			ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
			defer cancel()
			result, err := wlanChangeSetService(t, device).CommitChangeSet(ctx, fixtureWLANTwoCreates(), nil)
			assertMutationCode(t, err, "apply_uncertain")
			if !result.Attempted || len(result.Steps) != 2 || mutationCommandCount(f, "WLAN mutation runtime") < 2 {
				t.Fatal("test did not reach running verification after the transaction")
			}
			for _, step := range result.Steps {
				if step.Status != "uncertain" || step.Persistence == nil || step.Persistence.SaveMode != "automatic" {
					t.Fatal("the running failure did not preserve saved-state verification")
				}
			}
		})
	}
}
