package wificli

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

type wlanFingerprint [sha256.Size]byte

func wlanIDMAC(key []byte, domain string, data []byte) (result wlanFingerprint) {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(domain + "\x00"))
	_, _ = mac.Write(data)
	mac.Sum(result[:0])
	return result
}

func (c *configCipher) wlanIDs(wlans []wireless.RunningWLANConfig) ([]int, error) {
	if len(wlans) == 0 {
		return []int{}, nil
	}
	if c == nil || len(c.key) == 0 {
		return nil, invalid("a backup key is required to allocate protected WLAN IDs")
	}
	// Derive separate keys from the backup key, keeping the WLAN identity
	// domains independent of each other and of credential encryption.
	credentialKey := wlanIDMAC(c.key, "lancontrol:wlan-id:v1:credential-key", nil)
	wlanKey := wlanIDMAC(c.key, "lancontrol:wlan-id:v1:fingerprint-key", nil)
	defer clear(credentialKey[:])
	defer clear(wlanKey[:])
	fingerprints := make([]wlanFingerprint, len(wlans))
	for i, wlan := range wlans {
		fp, err := fingerprintWLAN(wlan, credentialKey[:], wlanKey[:])
		if err != nil {
			return nil, err
		}
		fingerprints[i] = fp
	}
	if c.registryPath == "" {
		return c.wlanRegistry.assign(fingerprints)
	}
	return assignWLANRegistry(c.registryPath, fingerprints)
}

func fingerprintWLAN(wlan wireless.RunningWLANConfig, credentialKey, wlanKey []byte) (wlanFingerprint, error) {
	unavailable := wireless.Unsupported("a WLAN has unavailable or unsupported running credentials or VLAN policy; use show running-config sanitized")
	if !wlan.CredentialPolicyKnown || wlan.CredentialCount == nil || *wlan.CredentialCount != len(wlan.Credentials) ||
		!wireless.ValidSSID(wlan.SSID) || !utf8.ValidString(wlan.NativeSecurity) || !utf8.ValidString(string(wlan.Security)) ||
		(!wlan.PPSK && len(wlan.Credentials) > 1) || (wlan.PPSK && len(wlan.Credentials) < 2) {
		return wlanFingerprint{}, unavailable
	}
	type credential struct {
		Key  wlanFingerprint
		VLAN int // Zero is unknown or not applicable, never inferred to be VLAN 1.
	}
	canonical := struct {
		SSID           string
		Security       string
		NativeSecurity bool
		PPSK           bool
		VLAN           int
		DefaultVLAN    bool `json:",omitempty"`
		Networks       []string
		Credentials    []credential
	}{SSID: wlan.SSID, Security: string(wlan.Security), PPSK: wlan.PPSK, DefaultVLAN: wlan.DefaultVLAN}
	if wlan.NativeSecurity != "" {
		canonical.Security, canonical.NativeSecurity = wlan.NativeSecurity, true
	}
	if wlan.VLAN != nil {
		canonical.VLAN = *wlan.VLAN
		if canonical.VLAN < 1 || canonical.VLAN > 4094 {
			return wlanFingerprint{}, unavailable
		}
	} else if len(wlan.Networks) > 0 {
		// Numeric VLAN evidence supersedes AP-local network labels. When
		// it is absent, preserve opaque bindings rather than assume two
		// differently named unknown networks have the same VLAN.
		for _, network := range wlan.Networks {
			if !utf8.ValidString(network) {
				return wlanFingerprint{}, unavailable
			}
		}
		canonical.Networks = slices.Compact(slices.Sorted(slices.Values(wlan.Networks)))
	}
	for _, input := range wlan.Credentials {
		if !validConfigPassphrase(input.Passphrase) {
			return wlanFingerprint{}, unavailable
		}
		vid := canonical.VLAN
		if input.VLAN != nil {
			vid = *input.VLAN
			if vid < 1 || vid > 4094 {
				return wlanFingerprint{}, unavailable
			}
		}
		canonical.Credentials = append(canonical.Credentials, credential{
			Key: wlanIDMAC(credentialKey, "lancontrol:wlan-id:v1:passphrase", []byte(input.Passphrase)), VLAN: vid,
		})
	}
	slices.SortFunc(canonical.Credentials, func(a, b credential) int {
		if n := bytes.Compare(a.Key[:], b.Key[:]); n != 0 {
			return n
		}
		return cmp.Compare(a.VLAN, b.VLAN)
	})
	for i := 1; i < len(canonical.Credentials); i++ {
		if canonical.Credentials[i-1].Key == canonical.Credentials[i].Key {
			return wlanFingerprint{}, unavailable
		}
	}
	// Only fixed JSON-supported field types are present; no raw secret or
	// unkeyed passphrase digest is ever serialized.
	data, _ := json.Marshal(canonical)
	return wlanIDMAC(wlanKey, "lancontrol:wlan-id:v1:fingerprint", data), nil
}
