package openwrt

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

func TestWLANChangeSetPreviewDiffsAndRedaction(t *testing.T) {
	t.Run("grouped create, update, delete, and no-op diffs", func(t *testing.T) {
		device, f := newMutationFixture(t)
		existingConfig := fixtureSecondWLANConfig(fixtureManagedConfig(mutationFixtureKey, "guest"), "iot")
		existingRuntime := fixtureSecondWLANRuntime(fixtureManagedRuntime("guest"), "iot")
		f.config = []string{existingConfig}
		f.runtime = []string{existingRuntime}

		third := fixtureCreate()
		third.WLAN.SSID = "fixture third"
		third.WLAN.Credentials[0].Passphrase = "fixture-third-secret"
		*third.WLAN.VLAN = 50

		noop := fixtureCreate()
		noop.Operation, noop.SSID = wireless.UpdateWLAN, noop.WLAN.SSID
		noop.WLAN.Credentials = nil

		vlanMove := fixtureCreate()
		vlanMove.Operation, vlanMove.SSID = wireless.UpdateWLAN, changeSetSecondSSID
		vlanMove.WLAN.SSID = changeSetSecondSSID
		vlanMove.WLAN.Credentials = nil
		*vlanMove.WLAN.VLAN = 50

		ops := []changeset.Operation[wireless.Mutation]{
			{Step: 1, Mutation: noop},
			{Step: 2, Mutation: vlanMove},
			{Step: 3, Mutation: third},
		}
		preview, err := wlanChangeSetService(t, device).PreviewChangeSet(t.Context(), ops)
		if err != nil || len(preview.Steps) != 3 || f.writeCommand != "" {
			t.Fatalf("preview = %+v, %v", preview, err)
		}

		// Step 1: no-op update -> unchanged, Before == After, no warnings.
		wantNoOp := wlanChangeSetState{
			SSID: "fixture's guest", Security: wireless.WPA2,
			Bands: []wireless.Band{wireless.Band5GHz}, VLAN: 50, CredentialCount: 1,
		}
		if preview.Steps[0].Status != "unchanged" || !reflect.DeepEqual(preview.Steps[0].Before, wantNoOp) ||
			!reflect.DeepEqual(preview.Steps[0].After, wantNoOp) || len(preview.Steps[0].Warnings) != 0 {
			t.Fatalf("step 1 diff = %+v; want unchanged %+v", preview.Steps[0], wantNoOp)
		}

		// Step 2: VLAN 40 -> 50 -> planned, no credential warning.
		wantMoveBefore := wlanChangeSetState{
			SSID: changeSetSecondSSID, Security: wireless.WPA2,
			Bands: []wireless.Band{wireless.Band5GHz}, VLAN: 40, CredentialCount: 1,
		}
		wantMoveAfter := wantMoveBefore
		wantMoveAfter.VLAN = 50
		if preview.Steps[1].Status != "planned" || !reflect.DeepEqual(preview.Steps[1].Before, wantMoveBefore) ||
			!reflect.DeepEqual(preview.Steps[1].After, wantMoveAfter) || len(preview.Steps[1].Warnings) != 1 {
			t.Fatalf("step 2 diff = %+v", preview.Steps[1])
		}

		// Step 3: create -> Before == nil, After has VLAN 50, includes credential warning.
		wantCreateAfter := wlanChangeSetState{
			SSID: "fixture third", Security: wireless.WPA2,
			Bands: []wireless.Band{wireless.Band5GHz}, VLAN: 50, CredentialCount: 1,
		}
		if preview.Steps[2].Status != "planned" || preview.Steps[2].Before != nil ||
			!reflect.DeepEqual(preview.Steps[2].After, wantCreateAfter) || len(preview.Steps[2].Warnings) != 2 ||
			!strings.Contains(preview.Steps[2].Warnings[1], "credential") {
			t.Fatalf("step 3 diff = %+v", preview.Steps[2])
		}
		assertWLANChangeSetRedacted(t, preview)
	})

	t.Run("single-step PPSK split-VLAN preview diff", func(t *testing.T) {
		device, f := newMutationFixture(t)
		req := ppskRequest()
		req.WLAN.Credentials[1].VLAN = new(40)
		ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: req}}
		preview, err := wlanChangeSetService(t, device).PreviewChangeSet(t.Context(), ops)
		if err != nil || len(preview.Steps) != 1 || f.writeCommand != "" {
			t.Fatalf("PPSK preview = %+v, %v", preview, err)
		}
		wantAfter := wlanChangeSetState{
			SSID: "fixture's guest", Security: wireless.WPA2,
			Bands: []wireless.Band{wireless.Band5GHz}, CredentialCount: 2, CredentialVLANs: []int{40, 50},
		}
		if preview.Steps[0].Status != "planned" || preview.Steps[0].Before != nil ||
			!reflect.DeepEqual(preview.Steps[0].After, wantAfter) || len(preview.Steps[0].Warnings) != 2 {
			t.Fatalf("PPSK step diff = %+v; want %+v", preview.Steps[0], wantAfter)
		}
		assertWLANChangeSetRedacted(t, preview)
	})

	t.Run("single-step dual-band native WLAN security preview diff", func(t *testing.T) {
		device, f := newMutationFixture(t)
		dualConfig := mutationConfig(wifiFixtureRadios+`,
			"wifinet4":{".type":"wifi-iface",".anonymous":false,"device":"radio0","mode":"ap","ssid":"Fixture Admin","network":["admin"],"encryption":"sae-mixed","key":"synthetic-admin-key","ocv":"0"},
			"wifinet5":{".type":"wifi-iface",".anonymous":false,"device":"radio1","mode":"ap","ssid":"Fixture Admin","network":["admin"],"encryption":"sae-mixed","key":"synthetic-admin-key","ocv":"0"}`,
			nativeFixtureNet)
		dualRuntime := `{"radio0":{"up":true,"pending":false,"interfaces":[{"section":"wifinet4","ifname":"phy0-ap3","ssid":"Fixture Admin","mode":"ap","encryption":"sae-mixed","network":["admin"]}]},
			"radio1":{"up":true,"pending":false,"interfaces":[{"section":"wifinet5","ifname":"phy1-ap3","ssid":"Fixture Admin","mode":"ap","encryption":"sae-mixed","network":["admin"]}]}}`
		f.config[0], f.runtime[0] = dualConfig, dualRuntime

		req := nativeFixtureUpdate(wireless.WPA3)
		req.WLAN.Bands = []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}
		ops := []changeset.Operation[wireless.Mutation]{{Step: 1, Mutation: req}}
		preview, err := wlanChangeSetService(t, device).PreviewChangeSet(t.Context(), ops)
		if err != nil || len(preview.Steps) != 1 || f.writeCommand != "" {
			t.Fatalf("dual-band native preview = %+v, %v", preview, err)
		}
		wantBefore := wlanChangeSetState{
			SSID: nativeFixtureSSID, Security: wireless.Transition,
			Bands: []wireless.Band{wireless.Band2GHz, wireless.Band5GHz}, VLAN: 8, CredentialCount: 1,
		}
		wantAfter := wantBefore
		wantAfter.Security = wireless.WPA3
		if preview.Steps[0].Status != "planned" || !reflect.DeepEqual(preview.Steps[0].Before, wantBefore) ||
			!reflect.DeepEqual(preview.Steps[0].After, wantAfter) || len(preview.Steps[0].Warnings) != 1 {
			t.Fatalf("dual-band native diff = %+v", preview.Steps[0])
		}
	})
}

func TestWLANChangeSetRejectsUnsupportedOperationsAndForceBeforeReads(t *testing.T) {
	badVLAN := 0
	cases := []struct {
		name string
		op   changeset.Operation[wireless.Mutation]
		code string
	}{
		{
			name: "force rejected",
			op:   changeset.Operation[wireless.Mutation]{Step: 5, Force: true, Mutation: fixtureCreate()},
			code: "unsupported",
		},
		{
			name: "regulatory update rejected",
			op: changeset.Operation[wireless.Mutation]{
				Step: 5,
				Mutation: wireless.Mutation{
					Version: 1, Operation: wireless.UpdateRegulatory,
					Regulatory: &wireless.RegulatoryUpdate{Country: "US"},
				},
			},
			code: "unsupported",
		},
		{
			name: "client disconnect rejected",
			op: changeset.Operation[wireless.Mutation]{
				Step: 5,
				Mutation: wireless.Mutation{
					Version: 1, Operation: wireless.DisconnectClient,
					Client: &wireless.ClientDisconnect{Interface: "phy1-ap0", MAC: "02:00:00:00:00:01"},
				},
			},
			code: "unsupported",
		},
		{
			name: "credential rotate rejected",
			op: changeset.Operation[wireless.Mutation]{
				Step: 5,
				Mutation: func() wireless.Mutation {
					m := fixtureCreate()
					m.Operation, m.SSID = wireless.RotateWLAN, m.WLAN.SSID
					return m
				}(),
			},
			code: "unsupported",
		},
		{
			name: "invalid VLAN rejected before reads",
			op: changeset.Operation[wireless.Mutation]{
				Step: 5,
				Mutation: wireless.Mutation{
					Version: 1, Operation: wireless.CreateWLAN,
					WLAN: &wireless.WLAN{
						SSID: changeSetSecondSSID, Security: wireless.WPA2,
						Bands: []wireless.Band{wireless.Band5GHz}, VLAN: &badVLAN,
						Credentials: []wireless.Credential{{Passphrase: changeSetSecondKey}},
					},
				},
			},
			code: "invalid_request",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			device, f := newMutationFixture(t)
			device.radioWriteRadios = map[string]bool{"radio0": true, "radio1": true}
			ops := []changeset.Operation[wireless.Mutation]{
				{Step: 2, Mutation: fixtureCreate()},
				tc.op,
			}
			service := wlanChangeSetService(t, device)
			if _, err := service.PreviewChangeSet(t.Context(), ops); err == nil {
				t.Fatalf("preview accepted %s", tc.name)
			} else {
				assertMutationCode(t, err, tc.code)
			}
			result, err := service.CommitChangeSet(t.Context(), ops, nil)
			assertMutationCode(t, err, tc.code)
			if result.Attempted || f.writeCommand != "" || len(f.commands) != 0 ||
				result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
				t.Fatalf("%s: result=%+v commands=%v", tc.name, result, f.commands)
			}
		})
	}
}

func TestWLANChangeSetRejectsGroupedNativeWPA3AndExistingStockBSS(t *testing.T) {
	t.Run("grouped native WLAN edit", func(t *testing.T) {
		device, f := newMutationFixture(t)
		f.config[0], f.runtime[0] = nativeFixtureConfig("sae-mixed"), nativeFixtureRuntime("sae-mixed")
		ops := []changeset.Operation[wireless.Mutation]{
			{Step: 1, Mutation: fixtureCreate()},
			{Step: 2, Mutation: nativeFixtureUpdate(wireless.WPA3)},
		}
		result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), ops, nil)
		assertMutationCode(t, err, "unsupported")
		if result.Attempted || f.writeCommand != "" ||
			result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
			t.Fatalf("grouped native edit = %+v", result)
		}
	})

	t.Run("grouped managed WPA2 to WPA3 security update", func(t *testing.T) {
		device, f := newMutationFixture(t)
		f.config[0], f.runtime[0] = fixtureManagedConfig(mutationFixtureKey, "guest"), fixtureManagedRuntime("guest")
		wpa3 := fixtureCreate()
		wpa3.Operation, wpa3.SSID = wireless.UpdateWLAN, wpa3.WLAN.SSID
		wpa3.WLAN.Security, wpa3.WLAN.Credentials = wireless.WPA3, nil
		second := fixtureCreate()
		second.WLAN.SSID = changeSetSecondSSID
		second.WLAN.Credentials[0].Passphrase = changeSetSecondKey
		*second.WLAN.VLAN = 40
		ops := []changeset.Operation[wireless.Mutation]{
			{Step: 1, Mutation: second},
			{Step: 2, Mutation: wpa3},
		}
		result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), ops, nil)
		assertMutationCode(t, err, "unsupported")
		if result.Attempted || f.writeCommand != "" ||
			result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
			t.Fatalf("grouped WPA3 edit = %+v", result)
		}
	})

	t.Run("grouped existing stock default_radio1 BSS", func(t *testing.T) {
		device, f, existingReq := existingPPSKFixture(t)
		// Single-credential no-op update on default_radio1 grouped with a second create
		// must still be rejected as a multi-step native/existing BSS edit.
		existingReq.WLAN.Credentials = nil
		existingReq.WLAN.VLAN = new(1)
		second := fixtureCreate()
		second.WLAN.SSID = changeSetSecondSSID
		second.WLAN.Credentials[0].Passphrase = changeSetSecondKey
		*second.WLAN.VLAN = 40
		ops := []changeset.Operation[wireless.Mutation]{
			{Step: 1, Mutation: second},
			{Step: 2, Mutation: existingReq},
		}
		result, err := wlanChangeSetService(t, device).CommitChangeSet(t.Context(), ops, nil)
		assertMutationCode(t, err, "unsupported")
		if result.Attempted || f.writeCommand != "" ||
			result.Steps[0].Status != "not_attempted" || result.Steps[1].Status != "failed_before_write" {
			t.Fatalf("grouped existing stock BSS = %+v", result)
		}
	})
}

func TestWLANChangeSetEmptyNoOpAndTamperedPreview(t *testing.T) {
	t.Run("empty change set", func(t *testing.T) {
		device, f := newMutationFixture(t)
		service := wlanChangeSetService(t, device)
		preview, err := service.PreviewChangeSet(t.Context(), nil)
		if err != nil || len(preview.Steps) != 0 || len(f.commands) != 0 {
			t.Fatalf("empty preview = %+v, %v, commands=%v", preview, err, f.commands)
		}
		result, err := service.CommitChangeSet(t.Context(), nil, &preview)
		if err != nil || result.Attempted || len(result.Steps) != 0 || f.writeCommand != "" {
			t.Fatalf("empty commit = %+v, %v", result, err)
		}
	})

	t.Run("all no-op grouped change set performs zero writes", func(t *testing.T) {
		device, f := newMutationFixture(t)
		f.config[0] = fixtureSecondWLANConfig(fixtureManagedConfig(mutationFixtureKey, "guest"), "iot")
		f.runtime[0] = fixtureSecondWLANRuntime(fixtureManagedRuntime("guest"), "iot")
		ops := fixtureWLANTwoCreates()
		for i := range ops {
			ops[i].Mutation.Operation = wireless.UpdateWLAN
			ops[i].Mutation.SSID = ops[i].Mutation.WLAN.SSID
			ops[i].Mutation.WLAN.Credentials = nil
		}
		service := wlanChangeSetService(t, device)
		preview, err := service.PreviewChangeSet(t.Context(), ops)
		if err != nil || len(preview.Steps) != 2 || preview.Steps[0].Status != "unchanged" || preview.Steps[1].Status != "unchanged" {
			t.Fatalf("no-op preview = %+v, %v", preview, err)
		}
		result, err := service.CommitChangeSet(t.Context(), ops, &preview)
		if err != nil || result.Attempted || f.writeCommand != "" ||
			result.Steps[0].Status != "unchanged" || result.Steps[1].Status != "unchanged" {
			t.Fatalf("no-op commit = %+v, %v", result, err)
		}
	})

	t.Run("reordered steps reject preview", func(t *testing.T) {
		device, f := newMutationFixture(t)
		service := wlanChangeSetService(t, device)
		ops := fixtureWLANTwoCreates()
		preview, err := service.PreviewChangeSet(t.Context(), ops)
		if err != nil {
			t.Fatal(err)
		}
		reordered := []changeset.Operation[wireless.Mutation]{ops[1], ops[0]}
		result, err := service.CommitChangeSet(t.Context(), reordered, &preview)
		assertMutationCode(t, err, "conflict")
		if result.Attempted || f.writeCommand != "" {
			t.Fatalf("reordered commit reached write: %+v", result)
		}
	})
}
