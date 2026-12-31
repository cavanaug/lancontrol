package trendnetrest

import "github.com/cavanaug/lancontrol/internal/switches"

type portLayout struct {
	physicalPorts, fiberPorts, trunkPorts int
}

type uiBundle struct {
	path, digest string
}

type profile struct {
	model, hardware, firmware, protocol string
	portLayout
	counterTrunkStart   int
	draft               bool
	extendedPortForm    bool // The physical form includes BPDU and EAP settings.
	vtp                 bool
	sfpInfo             bool
	logicalDescriptions bool
	demoBundle          uiBundle
	writeBundle         uiBundle
}

const writeBundle = "/static/js/main.3a004a2c.chunk.js"

var stock3102Bundle = uiBundle{writeBundle, "f68d4e5ce170688cea6bd13757fb9ce47747b342c058a7395ffa1a20761156e0"}

func (p profile) hasTrafficCounters() bool {
	return p.isPhysicalServicesStock() || p.is3524Stock() || p.is7124Stock()
}

// https://downloads.trendnet.com/teg-3524s/firmware/teg-3524s_tpe-3524s_sf_fw_v1.00.08.zip
var stock3524Bundle = uiBundle{"/static/js/main.1efc273b.chunk.js", "ae4cbcf229557d12c8a541ab960bcd2dc95f14d19ecc4ec49a472197c5c18b2f"}

var profiles = []profile{
	{
		model: "TEG-3102WS", hardware: "v1.0R", firmware: "v1.00.16", protocol: "v3.01.347",
		portLayout: portLayout{10, 2, 8}, counterTrunkStart: 53,
		sfpInfo: true, logicalDescriptions: true, writeBundle: stock3102Bundle,
	},
	// Browser fixtures omit protocolVersion. The 3524 firmware package
	// identifies the protocol build required for native writes.
	// https://www.trendnet.com/emulators/TEG-3524S_v1.0R/index.html
	{
		model: "TEG-3524S", hardware: "v1.0R", firmware: "v1.00.08", protocol: "v3.01.326",
		portLayout: portLayout{52, 4, 8}, counterTrunkStart: 53, draft: true,
		demoBundle: uiBundle{"/static/js/main.924befa3.chunk.js", "79767c60cc12406af34ef37d8d31ef51a45614b0d10ce64aca023913b7cceec6"},
		sfpInfo:    true, writeBundle: stock3524Bundle,
	},
	// https://www.trendnet.com/emulators/TPE-3524S_v1.0R/index.html
	{
		model: "TPE-3524S", hardware: "v1.0R", firmware: "v1.00.08", protocol: "v3.01.326",
		portLayout: portLayout{52, 4, 8}, counterTrunkStart: 53, draft: true,
		demoBundle: uiBundle{"/static/js/main.476c7310.chunk.js", "ecd137f012af2bde5b33021454737d5ba4ce518558d4f1ac027fd89a38c7a7ea"},
		sfpInfo:    true, writeBundle: stock3524Bundle,
	},
	// https://www.trendnet.com/emulators/TPE-3524SF_v1.0R/index.html
	{
		model: "TPE-3524SF", hardware: "v1.0R", firmware: "v1.00.08", protocol: "v3.01.326",
		portLayout: portLayout{52, 4, 8}, counterTrunkStart: 53, draft: true,
		demoBundle: uiBundle{"/static/js/main.4d20eb65.chunk.js", "d3876ff4770874233848533d771e8020ad00ed92dbd1ec65428d761b8710ea4b"},
		sfpInfo:    true, writeBundle: stock3524Bundle,
	},
	// https://www.trendnet.com/emulators/TPE-3102WS_v1.0R/index.html
	// Keep the older demo fingerprint so its authenticated version can be
	// reported. Firmware admission prevents it from binding services.
	{
		model: "TPE-3102WS", hardware: "v1.0R", firmware: "v1.00.09", protocol: "v3.01.347",
		portLayout: portLayout{10, 2, 8}, counterTrunkStart: 53, draft: true,
		demoBundle: uiBundle{"/static/js/main.154e6fa2.chunk.js", "ddcdb4d4db07f6af0d3d28a5796e7ee56683cc2d37a8d77bc15d1b97f61e8ffb"},
	},
	// https://downloads.trendnet.com/TPE-3102WS/firmware/TPE-3102WS_fw_v1.00.16.zip
	{
		model: "TPE-3102WS", hardware: "v1.0R", firmware: "v1.00.16", protocol: "v3.01.347",
		portLayout: portLayout{10, 2, 8}, counterTrunkStart: 53, draft: true,
		sfpInfo: true, writeBundle: stock3102Bundle,
	},
	// https://www.trendnet.com/emulators/teg-7124ws_v2.0R/index.html
	{
		model: "TEG-7124WS", hardware: "v2.00.04", firmware: "v2.00.05",
		portLayout: portLayout{12, 4, 8}, counterTrunkStart: 53, draft: true,
		extendedPortForm: true, vtp: true,
		demoBundle: uiBundle{"/static/js/main.1ceb95d8.chunk.js", "1d9d253fae97bb9b91d8e9d8c1cf2a9044327bbde87148c0e3bff294688850f4"},
	},
	// https://downloads.trendnet.com/TEG-7124WS_v2/firmware/TEG-7124WS_v2.00.12.zip
	// The public v2.0R label supplies the hardware revision; a live session
	// must still establish the exact REST identity and layout.
	{
		model: "TEG-7124WS", hardware: "v2.0R", firmware: "v2.00.12", protocol: "v3.01.372",
		portLayout: portLayout{12, 4, 8}, counterTrunkStart: 53, draft: true,
		extendedPortForm: true, vtp: true, sfpInfo: true,
		writeBundle: uiBundle{"/static/js/main.70882c07.chunk.js", "39f56fa12e2dbf3d988c2e12238e48c8f2c34735af20ff46d7538b71e583e51a"},
	},
	// https://www.trendnet.com/emulators/TPE-7124SBF_V1/index.html
	{
		model: "TPE-7124SBF", hardware: "v2.0.0", firmware: "v1.00.07",
		portLayout: portLayout{12, 4, 8}, counterTrunkStart: 53, draft: true,
		extendedPortForm: true, vtp: true,
		demoBundle: uiBundle{"/static/js/main.34a893c4.chunk.js", "e8055de38c8f6b8a166b4f59667c071688371bce44a23f4bb3921bad41dd95b6"},
	},
}

func (p profile) identity() switches.Identity {
	return switches.Identity{Brand: "TRENDnet", Model: p.model, Hardware: p.hardware, Firmware: p.firmware}
}

// The exact stock bundles share these read tables, with distinct port layouts.
func (d *device) hasStockLayer2Reads() bool {
	p := d.profile
	return d.writeUI && (p.isPhysicalServicesStock() || p.is3524Stock() || p.is7124Stock())
}

func (p profile) is3524Stock() bool {
	return (p.model == "TEG-3524S" || p.model == "TPE-3524S" || p.model == "TPE-3524SF") &&
		p.hardware == "v1.0R" && p.firmware == "v1.00.08" && p.protocol == "v3.01.326" &&
		p.portLayout == (portLayout{52, 4, 8})
}
