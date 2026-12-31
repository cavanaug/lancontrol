package switchcli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *configurationView) addTrunkVLANs(rows []switches.TrunkVLAN) {
	for _, row := range rows {
		if !eosNameToken(row.Port) || !slices.Contains(row.Allowed, row.Native) {
			continue
		}
		ids := make([]string, len(row.Allowed))
		for i, id := range row.Allowed {
			ids[i] = strconv.Itoa(id)
		}
		c.addInterfaceCommands(row.Port, "switchport mode trunk",
			fmt.Sprintf("switchport trunk native vlan %d", row.Native),
			"switchport trunk allowed vlan "+strings.Join(ids, ","))
	}
}

// A file must state the complete trunk. Applying one line in isolation could
// change the meaning of omitted native/membership settings on a non-EOS switch.
type configCopyTrunk struct {
	line int
	mode bool
	vlan switches.TrunkVLAN
}

func (t *configCopyTrunk) parse(words []string, line int) (bool, error) {
	switch {
	case len(words) == 3 && equalWords(words, "switchport", "mode", "trunk"):
		if t.mode {
			return true, fmt.Errorf("%w: duplicate trunk mode", switches.ErrInvalidRequest)
		}
		t.mode = true
	case len(words) == 5 && equalWords(words[:4], "switchport", "trunk", "native", "vlan"):
		id, err := strconv.Atoi(words[4])
		if err != nil || id < 1 || id > 4094 || t.vlan.Native != 0 {
			return true, fmt.Errorf("%w: invalid or duplicate trunk native VLAN", switches.ErrInvalidRequest)
		}
		t.vlan.Native = id
	case len(words) == 5 && equalWords(words[:4], "switchport", "trunk", "allowed", "vlan"):
		if t.vlan.Allowed != nil {
			return true, fmt.Errorf("%w: duplicate trunk allowed VLAN list", switches.ErrInvalidRequest)
		}
		vlans, err := parseVLANIDList(words[4])
		if err != nil {
			return true, err
		}
		t.vlan.Allowed = vlans
	default:
		return false, nil
	}
	if t.line == 0 {
		t.line = line
	}
	return true, nil
}

func (t configCopyTrunk) complete() bool {
	return t.mode && t.vlan.Native != 0 && slices.Contains(t.vlan.Allowed, t.vlan.Native)
}

func equalWords(words []string, expected ...string) bool {
	return slices.EqualFunc(words, expected, strings.EqualFold)
}
