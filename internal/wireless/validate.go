package wireless

import (
	"net"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

func invalid(message string) error {
	return &Failure{Code: "invalid_request", Message: message}
}

func ValidSSID(ssid string) bool {
	return len(ssid) >= 1 && len(ssid) <= 32 && utf8.ValidString(ssid)
}

func (w WLAN) EffectiveVLAN(credential Credential) *int {
	if credential.VLAN != nil {
		return credential.VLAN
	}
	return w.VLAN
}

func validVLAN(vlan *int) bool { return vlan != nil && *vlan >= 1 && *vlan <= 4094 }

var clientInterfacePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$`)

func (m Mutation) Validate() error {
	if m.Version != 1 {
		return invalid("api_version must be 1")
	}
	if m.Regulatory != nil && m.Operation != UpdateRegulatory {
		return invalid("country is only valid on a regulatory update")
	}
	if m.Client != nil && m.Operation != DisconnectClient {
		return invalid("client is only valid on a client disconnect")
	}
	switch m.Operation {
	case DisconnectClient:
		if m.Client == nil || m.SSID != "" || m.WLAN != nil || m.Radio != nil ||
			!clientInterfacePattern.MatchString(m.Client.Interface) {
			return invalid("client.disconnect requires a station MAC and exact AP interface")
		}
		mac, err := net.ParseMAC(m.Client.MAC)
		if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" ||
			!strings.EqualFold(mac.String(), m.Client.MAC) {
			return invalid("client.disconnect requires a unicast MAC in colon-separated form")
		}
		return nil
	case UpdateRegulatory:
		if m.Regulatory == nil || !ValidCountry(m.Regulatory.Country) || m.Radio != nil || m.WLAN != nil || m.SSID != "" {
			return invalid("regulatory.update requires a two-letter uppercase country code")
		}
		return nil
	case UpdateRadio:
		if m.WLAN != nil || m.SSID != "" || m.Radio == nil || m.Radio.ID == "" {
			return invalid("radio.update requires a radio id and settings")
		}
		radio := m.Radio
		if radio.Channel == nil && radio.WidthMHz == nil && radio.TxPowerDBm == nil ||
			radio.Channel != nil && (*radio.Channel < 0 || *radio.Channel > 233) ||
			radio.WidthMHz != nil && !slices.Contains([]int{20, 40, 80, 160, 320}, *radio.WidthMHz) ||
			radio.TxPowerDBm != nil && *radio.TxPowerDBm < 0 {
			return invalid("invalid or missing radio settings")
		}
		return nil
	case DeleteWLAN:
		if !ValidSSID(m.SSID) || m.Radio != nil || m.WLAN != nil {
			return invalid("wlan.delete requires an exact SSID selector")
		}
		return nil
	case CreateWLAN, UpdateWLAN, RotateWLAN:
		if m.Radio != nil || m.WLAN == nil || !ValidSSID(m.WLAN.SSID) {
			return invalid("WLAN mutation requires a valid desired SSID")
		}
		if m.Operation == CreateWLAN && m.SSID != "" || m.Operation != CreateWLAN && m.SSID != m.WLAN.SSID {
			return invalid("update or rotation requires a matching existing SSID; rename is not supported")
		}
		return m.WLAN.validate(m.Operation != UpdateWLAN)
	default:
		return invalid("unknown wireless mutation operation")
	}
}

func (w WLAN) validate(credentialsRequired bool) error {
	if w.Security != WPA2 && w.Security != WPA3 && w.Security != Transition {
		return invalid("unsupported personal authentication mode")
	}
	if len(w.Bands) == 0 {
		return invalid("at least one band is required")
	}
	seen := make(map[Band]bool, len(w.Bands))
	for _, band := range w.Bands {
		if seen[band] || (band != Band2GHz && band != Band5GHz && band != Band6GHz) {
			return invalid("unknown or duplicate band")
		}
		seen[band] = true
		if band == Band6GHz && w.Security != WPA3 {
			return invalid("6 GHz requires WPA3-Personal")
		}
	}
	if w.VLAN != nil && !validVLAN(w.VLAN) {
		return invalid("VLAN ID must be between 1 and 4094")
	}
	if len(w.Credentials) == 0 && (credentialsRequired || w.Credentials != nil) {
		return invalid("at least one credential is required")
	}
	if len(w.Credentials) > 1 && w.Security != WPA2 {
		return invalid("multiple credentials require WPA2-Personal")
	}
	passphrases := make(map[string]bool, len(w.Credentials))
	for _, credential := range w.Credentials {
		if len(credential.Passphrase) < 8 || len(credential.Passphrase) > 63 ||
			slices.ContainsFunc([]byte(credential.Passphrase), func(b byte) bool { return b < ' ' || b > '~' }) {
			return invalid("passphrases must contain 8 to 63 printable ASCII bytes")
		}
		if passphrases[credential.Passphrase] || !validVLAN(w.EffectiveVLAN(credential)) {
			return invalid("credentials must be unique and each must resolve to a valid VLAN")
		}
		passphrases[credential.Passphrase] = true
	}
	return nil
}

func (m Mutation) CheckCapabilities(c Capabilities) error {
	if m.Operation == DisconnectClient {
		if !c.ClientDisconnect {
			return Unsupported("client disconnect is not qualified for this profile")
		}
		return nil
	}
	if m.Operation == UpdateRegulatory {
		if !c.RegulatoryWrite {
			return Unsupported("regulatory country changes are not qualified for this profile")
		}
		return nil
	}
	if m.Radio != nil {
		if !c.RadioWrite {
			return Unsupported("radio changes are not qualified for this profile")
		}
		if radio, ok := c.RadioCapabilities[m.Radio.ID]; ok && !radio.RadioWrite {
			return Unsupported("radio changes are not qualified for this radio")
		}
		return nil
	}
	if !c.WLANWrite || m.Operation == RotateWLAN && !c.Rotate {
		return Unsupported("WLAN change is not qualified for this profile")
	}
	if m.WLAN == nil {
		return nil
	}
	w := m.WLAN
	for _, band := range w.Bands {
		if !slices.Contains(c.Bands, band) {
			return Unsupported("requested band is not available")
		}
	}
	if len(w.Credentials) > 1 {
		if !c.PPSK {
			return Unsupported("Lancontrol does not expose multiple credentials on this profile")
		}
		first := *w.EffectiveVLAN(w.Credentials[0])
		for _, credential := range w.Credentials[1:] {
			if *w.EffectiveVLAN(credential) != first && !c.CredentialVLAN {
				return Unsupported("Lancontrol does not expose per-credential VLANs on this profile")
			}
		}
	}
	return nil
}

func ValidCountry(country string) bool {
	return len(country) == 2 && country[0] >= 'A' && country[0] <= 'Z' && country[1] >= 'A' && country[1] <= 'Z'
}
