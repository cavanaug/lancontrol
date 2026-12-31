package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

var snmpAuthPassphrase = regexp.MustCompile(`^[A-Za-z0-9]{8,32}$`)
var snmpPrivacyPassphrase = regexp.MustCompile(`^[A-Za-z0-9]{8,40}$`)

func (d *device) canProvisionSNMP(ctx context.Context) bool {
	return d.hasStockSystemReads() && d.mac != "" && d.origin.Scheme == "https" && !webmgmt.VerifiedOnly(ctx)
}

func (d *device) ProvisionSNMP(ctx context.Context, intent switches.SNMPProvisionIntent, apply bool) (switches.Result, error) {
	if !d.canProvisionSNMP(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	auth, privacy := os.Getenv(intent.AuthEnv), os.Getenv(intent.PrivacyEnv)
	if !snmpAuthPassphrase.MatchString(auth) || !snmpPrivacyPassphrase.MatchString(privacy) || auth == privacy {
		return switches.Result{}, fmt.Errorf("%w: SNMP requires distinct alphanumeric authentication (8–32) and privacy (8–40) passphrases", switches.ErrInvalidRequest)
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	if err := d.checkWriteIdentityWithSerial(ctx, d.serial); err != nil {
		return switches.Result{}, err
	}
	before, err := d.SNMPConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && !equalSNMPConfig(before, *intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: native SNMP configuration changed since staging", switches.ErrConflict)
	}
	if err := checkSNMPProvision(before, intent); err != nil {
		return switches.Result{}, err
	}

	user := nativeSNMPUser{
		Name: intent.User, EngineID: before.EngineID, Privilege: "Priv", Authentication: "SHA", Privacy: "AES_CFB128",
	}
	group := nativeSNMPGroup{Name: intent.Group, Version: "v3", User: intent.User}
	access := nativeSNMPAccess{
		Group: intent.Group, Version: "v3", Privilege: "Priv",
		ReadView: &intent.ReadView, WriteView: new(""), NotifyView: new(""),
	}
	current := before
	step := func(method, suffix string, payload any) error {
		if !apply {
			return nil
		}
		if err := d.writeConfig(ctx, method, snmpPath+suffix, payload); err != nil {
			return err
		}
		if err := d.checkWriteIdentityWithSerial(ctx, d.serial); err != nil {
			return switches.ErrApplyUncertain
		}
		actual, err := d.SNMPConfig(ctx)
		if err != nil || !equalSNMPConfig(current, actual) {
			return switches.ErrApplyUncertain
		}
		return nil
	}
	current.Users = append(slices.Clone(before.Users), switches.SNMPUser(user))
	if err := step(http.MethodPost, "/users", []struct {
		nativeSNMPUser
		AuthPassword string `json:"authPassword"`
		EncryptKey   string `json:"encryptKey"`
	}{{user, auth, privacy}}); err != nil {
		// Never return a native error here: it can echo the submitted keys.
		if errors.Is(err, switches.ErrApplyUncertain) {
			return switches.Result{}, fmt.Errorf("%w: TRENDnet SNMP user creation could not be verified", switches.ErrApplyUncertain)
		}
		return switches.Result{}, fmt.Errorf("TRENDnet SNMP user creation did not start")
	}
	current.Groups = append(slices.Clone(before.Groups), switches.SNMPGroup(group))
	if err := step(http.MethodPost, "/groups", []nativeSNMPGroup{group}); err != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet SNMP group creation could not be verified", switches.ErrApplyUncertain)
	}
	current.Access = append(slices.Clone(before.Access), switches.SNMPAccess{
		Group: intent.Group, Version: "v3", Privilege: "Priv", ReadView: intent.ReadView,
	})
	if err := step(http.MethodPost, "/accesses", []nativeSNMPAccess{access}); err != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet SNMP read-only access could not be verified", switches.ErrApplyUncertain)
	}
	if !current.Enabled {
		current.Enabled = true
		if err := step(http.MethodPatch, "", nativeSNMPGlobal{Enable: &current.Enabled, EngineID: current.EngineID}); err != nil {
			return switches.Result{}, fmt.Errorf("%w: TRENDnet SNMP agent enablement could not be verified", switches.ErrApplyUncertain)
		}
	}
	return switches.Result{Changed: true, Before: before, After: current}, nil
}

func checkSNMPProvision(cfg switches.SNMPConfig, intent switches.SNMPProvisionIntent) error {
	if !cfg.Enabled && (cfg.CommunityCount != 0 || cfg.NotificationTargets != 0 ||
		len(cfg.Users) != 0 || len(cfg.Groups) != 0 || len(cfg.Access) != 0) {
		return fmt.Errorf("%w: enabling SNMP could activate existing access or notification targets", switches.ErrConflict)
	}
	if !slices.ContainsFunc(cfg.Views, func(v switches.SNMPView) bool {
		return v.Name == intent.ReadView && v.Type == "Included"
	}) {
		return fmt.Errorf("%w: the requested native SNMP read view has no included subtree", switches.ErrConflict)
	}
	if slices.ContainsFunc(cfg.Users, func(u switches.SNMPUser) bool { return strings.EqualFold(u.Name, intent.User) }) ||
		slices.ContainsFunc(cfg.Groups, func(g switches.SNMPGroup) bool {
			return strings.EqualFold(g.Name, intent.Group) || strings.EqualFold(g.User, intent.User)
		}) ||
		slices.ContainsFunc(cfg.Access, func(a switches.SNMPAccess) bool { return strings.EqualFold(a.Group, intent.Group) }) {
		return fmt.Errorf("%w: native SNMP user or group already exists", switches.ErrConflict)
	}
	return nil
}
