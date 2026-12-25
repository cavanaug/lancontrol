package switches

import "net"

// ParseSTPBridgeID decodes an observed eight-octet bridge ID without inferring
// a priority from a bare MAC. A missing or all-zero ID is not an observation.
func ParseSTPBridgeID(text string) ([8]byte, bool) {
	// Some STP sources put a single dot between the two-byte field and the MAC.
	if len(text) == 17 && text[4] == '.' {
		text = text[:4] + text[5:]
	}
	octets, err := net.ParseMAC(text)
	if err != nil || len(octets) != 8 {
		return [8]byte{}, false
	}
	id := [8]byte(octets)
	return id, id != [8]byte{}
}
