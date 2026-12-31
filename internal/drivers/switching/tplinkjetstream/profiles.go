package tplinkjetstream

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type profile struct {
	model, hardware, firmware string
	copper, sfp               int
}

// Display names can be configured. The system summary UI takes its model
// identity from hw_version; qualify it together with the reported firmware.
var profiles = [...]profile{
	{"SG2210P", "5.30", "5.30.0 Build 20251203 Rel.69581", 8, 2},
	{"SG2008", "4.30", "4.30.0 Build 20251111 Rel.67974", 8, 0},
	{"S4500-8G", "1.0", "1.0.0 Build 20230619 Rel.62796", 8, 0},
	{"TL-SG3428MP", "6.0", "6.0.4 Build 20231204 Rel.54055", 24, 4},
	{"SG3428XMPP", "1.0", "1.0.0 Build 20240409 Rel.58776", 24, 4},
	{"SG3428XPP-M2", "1.20", "1.20.0 Build 20231013 Rel.67516", 24, 4},
	{"SG3428MP", "6.20", "6.20.0 Build 20231019 Rel.60485", 24, 4},
	{"TL-SG3428X-M2", "1.0", "1.0.1 Build 20230410 Rel.67448", 24, 4},
}

func qualify(hardware, firmware string) (profile, error) {
	var match profile
	for _, p := range profiles {
		if hardware == p.model+" "+p.hardware && firmware == p.firmware {
			if match.model != "" {
				return profile{}, fmt.Errorf("%w: ambiguous TP-Link demo profile", switches.ErrUnsupported)
			}
			match = p
		}
	}
	if match.model == "" {
		return profile{}, fmt.Errorf("%w: unqualified TP-Link demo identity", switches.ErrUnsupported)
	}
	return match, nil
}

func (p profile) identity(boot string) switches.Identity {
	return switches.Identity{Brand: "TP-Link", Model: p.model, Hardware: p.hardware, Firmware: p.firmware, Boot: boot}
}

func (p profile) ports() int {
	return p.copper + p.sfp
}

func portLabel(number int) string {
	return "1/0/" + strconv.Itoa(number)
}

func (p profile) portNumber(label string) (int, bool) {
	text, ok := strings.CutPrefix(label, "1/0/")
	number, err := strconv.Atoi(text)
	return number, ok && err == nil && number > 0 && number <= p.ports() && label == portLabel(number)
}
