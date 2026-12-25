package trendnetrpc

import "strings"

type profile struct {
	model, firmware, hardware, objectID  string
	ports, copper, lags, vlanBitmapBytes int
	protectedPorts                       []int
	combo, draft, draftWrites            bool
	diagnostics, backup                  bool
	managementIPv4                       bool
	guardMemberLAGDescriptions           bool
}

var stock = profile{
	model: Model, firmware: Firmware, ports: PortCount, copper: 24, lags: stockLAGCount, vlanBitmapBytes: 8,
	protectedPorts: []int{1, 24, 25, 26, 28},
	diagnostics:    true, backup: true, managementIPv4: true,
}

var drafts = []profile{
	{
		// The v1.0R models share TRENDnet's 1.00.003 firmware image. The
		// 3182WS emulator reports this object ID and shows
		// copper ports 1–16, SFP+ 17–18, and LAG ifIndexes 19–26.
		model: "TEG-3182WS", firmware: "1.00.003", hardware: "v1.0R",
		objectID: "1.3.6.1.4.1.28866.2.56",
		ports:    18, copper: 16, lags: 8, vlanBitmapBytes: 8,
		protectedPorts: []int{1, 17, 18}, draft: true, draftWrites: true,
		diagnostics: true, backup: true, managementIPv4: true, guardMemberLAGDescriptions: true,
	},
	{
		// TRENDnet's v2.5R emulator and firmware archives agree on this
		// release. LAG bitmaps are eight bytes; VLAN bitmaps are four.
		// The family shares the native templates, but the write UI and
		// startup image format have not been qualified for this build.
		model: "TEG-082WS", firmware: "3.01.015",
		objectID: "1.3.6.1.4.1.28866.2.13",
		ports:    10, copper: 8, lags: 4, vlanBitmapBytes: 4, draft: true,
		diagnostics: true,
	},
	{
		// The v1.5R emulators expose two media rows for each of the last
		// four front-panel ports. The VLAN/PVID and LAG tables use one index.
		model: "TEG-284WS", firmware: "3.01.015",
		objectID: "1.3.6.1.4.1.28866.2.13",
		ports:    28, copper: 24, lags: 8, vlanBitmapBytes: 8, combo: true, draft: true,
		diagnostics: true,
	},
	{
		model: "TEG-524WS", firmware: "3.01.015",
		objectID: "1.3.6.1.4.1.28866.2.13",
		ports:    52, copper: 48, lags: 8, vlanBitmapBytes: 8, combo: true, draft: true,
		diagnostics: true,
	},
}

func matchProfile(description, firmware, objectID string, verifiedOnly bool) (*profile, error) {
	if firmware == stock.firmware && strings.Contains(description, stock.model) {
		return &stock, nil
	}
	if !verifiedOnly {
		for i := range drafts {
			p := &drafts[i]
			if description == p.model && firmware == p.firmware && objectID == p.objectID {
				return p, nil
			}
		}
	}
	return nil, ErrUnsupportedProfile
}

func (p *profile) validPort(id int) bool { return id >= 1 && id <= p.ports }
