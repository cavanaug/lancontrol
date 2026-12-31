package snmpadapter

import (
	"errors"

	"github.com/cavanaug/lancontrol/internal/switchclient"
)

// ErrNativeSNMPTarget identifies an admission failure after authenticated
// discovery. The listener remains available for other local protocol requests.
var ErrNativeSNMPTarget = errors.New("native IF-MIB polling is available; poll the switch directly or set allow_native_snmp_targets")

func hasQualifiedNativeSNMP(device switchclient.Device) bool {
	// These exact identities passed the physical interface walk and termination
	// checks in docs/snmpd.md. Native captures also contain 64-bit octets and
	// directional errors and discards. The 3102WS direct GETs did not certify walks.
	switch device {
	case switchclient.Device{Brand: "NETGEAR", Model: "GS308T", Firmware: "1.0.5.12", Boot: "1.0.0.1"},
		switchclient.Device{Brand: "NETGEAR", Model: "GS324T", Firmware: "1.0.0.43", Boot: "B1.0.0.5"},
		switchclient.Device{Brand: "TRENDnet", Model: "TEG-3284WS", Firmware: "1.00.003", Boot: "2.00.001"}:
		return true
	default:
		return false
	}
}
