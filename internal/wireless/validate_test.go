package wireless

import "testing"

func TestWLANValidation(t *testing.T) {
	vlan, override, zero, reserved := 20, 30, 0, 4095
	one := Credential{Passphrase: "fixture-first"}
	two := Credential{Passphrase: "fixture-second"}
	otherVLAN := Credential{Passphrase: "fixture-second", VLAN: &override}
	for _, tc := range []struct {
		name    string
		mode    Security
		band    Band
		vlan    *int
		creds   []Credential
		wantErr bool
	}{
		{"single credential", WPA2, Band2GHz, &vlan, []Credential{one}, false},
		{"inherit", WPA2, Band5GHz, &vlan, []Credential{one, two}, false},
		{"override", WPA2, Band5GHz, &vlan, []Credential{one, otherVLAN}, false},
		{"credential vlan only", WPA2, Band5GHz, nil, []Credential{otherVLAN}, false},
		{"missing vlan", WPA2, Band5GHz, nil, []Credential{one}, true},
		{"zero vlan", WPA2, Band5GHz, &zero, []Credential{one}, true},
		{"reserved vlan", WPA2, Band5GHz, &reserved, []Credential{one}, true},
		{"duplicate", WPA2, Band5GHz, &vlan, []Credential{one, one}, true},
		{"WPA3 on 6GHz", WPA3, Band6GHz, &vlan, []Credential{one}, false},
		{"WPA2 on 6GHz", WPA2, Band6GHz, &vlan, []Credential{one}, true},
		{"transition on 6GHz", Transition, Band6GHz, &vlan, []Credential{one}, true},
		{"WPA3 PPSK", WPA3, Band5GHz, &vlan, []Credential{one, two}, true},
		{"transition PPSK", Transition, Band5GHz, &vlan, []Credential{one, two}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Mutation{Version: 1, Operation: CreateWLAN, WLAN: &WLAN{
				SSID: "Lab", Security: tc.mode, Bands: []Band{tc.band}, VLAN: tc.vlan, Credentials: tc.creds,
			}}
			if err := m.Validate(); (err != nil) != tc.wantErr {
				t.Errorf("Validate() = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

func TestPerCredentialVLANRequiresSeparateCapability(t *testing.T) {
	vlan, override := 20, 30
	m := Mutation{Version: 1, Operation: CreateWLAN, WLAN: &WLAN{
		SSID: "Lab", Security: WPA2, Bands: []Band{Band5GHz}, VLAN: &vlan,
		Credentials: []Credential{{Passphrase: "fixture-first"}, {Passphrase: "fixture-second", VLAN: &override}},
	}}
	caps := Capabilities{WLANWrite: true, PPSK: true, Bands: []Band{Band5GHz}}
	if err := m.CheckCapabilities(caps); err == nil {
		t.Fatal("PPSK alone should not permit per-credential VLANs")
	}
	caps.CredentialVLAN = true
	if err := m.CheckCapabilities(caps); err != nil {
		t.Fatal(err)
	}
}
