package arubainstant

import (
	"slices"
	"testing"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func TestInstantNativeConfigPreservesStanzaScope(t *testing.T) {
	doc, ok := parseInstantConfig("version " + instantConfigVersion + "\r\n\r\nwlan ssid-profile lab\r\n essid Lab  Wi-Fi\r\n vlan 50\r\n\r\nwired-port-profile edge\r\n native-vlan 42\r\n\r\nvlan-name Guest\r\nvlan Guest 50\r\n")
	if !ok || len(doc) != 5 || len(doc[1].children) != 2 || doc[1].children[0].args != "Lab  Wi-Fi" || doc[1].children[1].args != "50" || len(doc[2].children) != 1 || doc[3].command != "vlan-name" || doc[4].args != "Guest 50" {
		t.Fatalf("wrong native stanza boundaries: %+v", doc)
	}
	for _, invalid := range []string{" vlan 50", "version fixture\n\n vlan 50", "version fixture\n% Parse error"} {
		if _, ok := parseInstantConfig(invalid); ok {
			t.Fatalf("accepted malformed document %q", invalid)
		}
	}
}

func TestInstantVLANDefinitionsRejectIncompleteOrAmbiguousMapping(t *testing.T) {
	header := "version " + instantConfigVersion
	for _, invalid := range []string{
		"vlan-name Cameras", "vlan Cameras 42", "vlan-name Cameras\nvlan Other 42",
		"vlan-name Cameras\nvlan-name Other\nvlan Cameras 42\nvlan Other 42",
		"vlan-name Cameras\nvlan-name cameras\nvlan Cameras 42\nvlan cameras 43",
		"vlan-name Cameras\nvlan Cameras 42,43", "vlan-name Cameras\n vlan Cameras 42",
	} {
		if got, ok := parseInstantVLANDefinitions(header + "\n" + invalid); ok || got != nil {
			t.Fatalf("accepted malformed VLAN definitions %q", invalid)
		}
	}
	want := []switches.VLANDefinition{{ID: 42, Name: "Cameras"}, {ID: 80, Name: "Parking"}}
	if got, ok := parseInstantVLANDefinitions(instantNamedVLANConfigFixture); !ok || !slices.Equal(got, want) {
		t.Fatalf("VLAN definitions: %+v", got)
	}
	if got, ok := parseInstantVLANDefinitions(header); !ok || got == nil || len(got) != 0 {
		t.Fatal("a complete empty projection is not an error")
	}
}
