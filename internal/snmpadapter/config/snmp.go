package config

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

type SNMP struct {
	Community string // Empty when v2c is disabled.
	Users     []User
}

type User struct {
	Name              string
	AuthPassphrase    string
	PrivacyPassphrase string
}

type snmpConfig struct {
	V2c v2cConfig `json:"v2c"`
	V3  v3Config  `json:"v3"`
}

type v2cConfig struct {
	Enabled      bool   `json:"enabled"`
	CommunityEnv string `json:"community_env"`
}

type v3Config struct {
	Enabled *bool        `json:"enabled"`
	Users   []userConfig `json:"users"`
}

type userConfig struct {
	Username             string  `json:"username"`
	Access               *string `json:"access"`
	AuthProtocol         *string `json:"auth_protocol"`
	AuthPassphraseEnv    string  `json:"auth_passphrase_env"`
	PrivacyProtocol      *string `json:"privacy_protocol"`
	PrivacyPassphraseEnv string  `json:"privacy_passphrase_env"`
}

func (s snmpConfig) resolve() (SNMP, error) {
	var snmp SNMP
	if s.V2c.Enabled {
		community, err := resolveSecret(s.V2c.CommunityEnv, 1)
		if err != nil {
			return SNMP{}, fmt.Errorf("v2c.community_env: %w", err)
		}
		snmp.Community = community
	}
	if s.V3.Enabled != nil {
		if !*s.V3.Enabled && len(s.V3.Users) > 0 {
			return SNMP{}, errors.New("v3.users must be absent or empty when v3 is disabled")
		}
		if *s.V3.Enabled && len(s.V3.Users) == 0 {
			return SNMP{}, errors.New("v3.users must contain at least one user when v3 is enabled")
		}
	}
	if !s.V2c.Enabled && len(s.V3.Users) == 0 {
		return SNMP{}, errors.New("v3.users are required unless v2c is explicitly enabled")
	}
	names := make(map[string]struct{}, len(s.V3.Users))
	for i, raw := range s.V3.Users {
		if strings.TrimSpace(raw.Username) == "" || len(raw.Username) > 32 ||
			strings.ContainsFunc(raw.Username, unicode.IsControl) {
			return SNMP{}, fmt.Errorf("v3.users[%d].username must be nonblank, at most 32 bytes, and contain no control characters", i)
		}
		if _, exists := names[raw.Username]; exists {
			return SNMP{}, fmt.Errorf("v3.users[%d].username is duplicated within the target", i)
		}
		names[raw.Username] = struct{}{}
		user, err := raw.resolve()
		if err != nil {
			return SNMP{}, fmt.Errorf("v3.users[%d].%w", i, err)
		}
		snmp.Users = append(snmp.Users, user)
	}
	return snmp, nil
}

func (u userConfig) resolve() (User, error) {
	if u.Access != nil && *u.Access != "read" {
		return User{}, errors.New("access must be read")
	}
	if u.AuthProtocol != nil && !strings.EqualFold(*u.AuthProtocol, "SHA256") && !strings.EqualFold(*u.AuthProtocol, "SHA-256") {
		return User{}, errors.New("auth_protocol must be SHA-256")
	}
	if u.PrivacyProtocol != nil && !strings.EqualFold(*u.PrivacyProtocol, "AES128") && !strings.EqualFold(*u.PrivacyProtocol, "AES-128") {
		return User{}, errors.New("privacy_protocol must be AES-128")
	}
	const minPassphraseBytes = 8
	auth, err := resolveSecret(u.AuthPassphraseEnv, minPassphraseBytes)
	if err != nil {
		return User{}, fmt.Errorf("auth_passphrase_env: %w", err)
	}
	privacy, err := resolveSecret(u.PrivacyPassphraseEnv, minPassphraseBytes)
	if err != nil {
		return User{}, fmt.Errorf("privacy_passphrase_env: %w", err)
	}
	return User{Name: u.Username, AuthPassphrase: auth, PrivacyPassphrase: privacy}, nil
}
