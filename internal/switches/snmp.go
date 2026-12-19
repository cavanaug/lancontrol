package switches

import (
	"context"
	"fmt"
	"regexp"
)

// SNMPConfig contains native agent metadata, never a community string or key.
type SNMPConfig struct {
	Enabled             bool         `json:"enabled"`
	EngineID            string       `json:"engine_id"`
	Users               []SNMPUser   `json:"users"`
	Groups              []SNMPGroup  `json:"groups"`
	Access              []SNMPAccess `json:"access"`
	Views               []SNMPView   `json:"views"`
	CommunityCount      int          `json:"community_count"`
	NotificationTargets int          `json:"notification_targets"`
	// OtherTablesRevision detects changes in native tables whose contents are
	// not exposed (community and notification-target rows).
	OtherTablesRevision [32]byte `json:"-"`
}

type SNMPUser struct {
	Name           string `json:"name"`
	EngineID       string `json:"engine_id"`
	Privilege      string `json:"privilege"`
	Authentication string `json:"authentication"`
	Privacy        string `json:"privacy"`
}

type SNMPGroup struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	User    string `json:"user"`
}

type SNMPAccess struct {
	Group      string `json:"group"`
	Version    string `json:"version"`
	Privilege  string `json:"privilege"`
	ReadView   string `json:"read_view"`
	WriteView  string `json:"write_view"`
	NotifyView string `json:"notify_view"`
}

type SNMPView struct {
	Name    string `json:"name"`
	Subtree string `json:"subtree"`
	Mask    string `json:"mask"`
	Type    string `json:"type"`
}

// SNMPProvisionIntent is the create-only, read-only SHA/AES authPriv setup
// supported by the first qualified native SNMP writer.
type SNMPProvisionIntent struct {
	Group      string      `json:"group"`
	ReadView   string      `json:"read_view"`
	User       string      `json:"user"`
	AuthEnv    string      `json:"auth_env"`
	PrivacyEnv string      `json:"privacy_env"`
	Expected   *SNMPConfig `json:"-"`
}

var snmpIdentifier = regexp.MustCompile(`^[A-Za-z0-9]+$`)
var snmpEnvironmentName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (i SNMPProvisionIntent) ValidateGroup() error {
	if len(i.Group) < 1 || len(i.Group) > 30 || !snmpIdentifier.MatchString(i.Group) ||
		len(i.ReadView) < 1 || len(i.ReadView) > 20 || !snmpIdentifier.MatchString(i.ReadView) {
		return fmt.Errorf("%w: stage an alphanumeric SNMP group and existing read view", ErrInvalidRequest)
	}
	return nil
}

func (i SNMPProvisionIntent) Validate() error {
	if err := i.ValidateGroup(); err != nil {
		return err
	}
	if len(i.User) < 4 || len(i.User) > 30 || !snmpIdentifier.MatchString(i.User) {
		return fmt.Errorf("%w: stage an SNMP user with a 4–30 character alphanumeric name", ErrInvalidRequest)
	}
	if !snmpEnvironmentName.MatchString(i.AuthEnv) || !snmpEnvironmentName.MatchString(i.PrivacyEnv) || i.AuthEnv == i.PrivacyEnv {
		return fmt.Errorf("%w: SNMP authentication and privacy require separate environment references", ErrInvalidRequest)
	}
	return nil
}

type SNMPReader interface {
	SNMPConfig(context.Context) (SNMPConfig, error)
}

type SNMPWriter interface {
	ProvisionSNMP(context.Context, SNMPProvisionIntent, bool) (Result, error)
}
