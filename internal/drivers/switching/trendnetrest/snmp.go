package trendnetrest

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const snmpPath = "/api/system/settings/snmp"

var snmpRevisionKey = []byte(rand.Text())

type nativeSNMPGlobal struct {
	Enable   *bool  `json:"enable"`
	EngineID string `json:"engineID"`
}

type nativeSNMPUser struct {
	Name           string `json:"userName"`
	EngineID       string `json:"engineID"`
	Privilege      string `json:"privilegeMode"`
	Authentication string `json:"authProtocol"`
	Privacy        string `json:"encryptProtocol"`
}

type nativeSNMPGroup struct {
	Name    string `json:"groupName"`
	Version string `json:"securityMode"`
	User    string `json:"securityName"`
}

type nativeSNMPAccess struct {
	Group      string  `json:"groupName"`
	Version    string  `json:"securityMode"`
	Privilege  string  `json:"privilegeMode"`
	ReadView   *string `json:"readView"`
	WriteView  *string `json:"writeView"`
	NotifyView *string `json:"notifyView"`
}

type nativeSNMPView struct {
	Name    string      `json:"viewName"`
	Subtree string      `json:"subTreeOid"`
	Mask    json.Number `json:"subTreeMask"`
	Type    string      `json:"viewType"`
}

// The REST layer can include device-provided message text in errors. SNMP
// replies (including errors) may echo secrets, so report only the table name.
func readSNMPTable[T any](ctx context.Context, d *device, suffix, key string) (T, error) {
	var reply map[string]json.RawMessage
	var zero T
	var value *T
	if err := d.get(ctx, snmpPath+suffix, &reply); err != nil {
		if errors.Is(err, switches.ErrSessionExpired) {
			return zero, switches.ErrSessionExpired
		}
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, fmt.Errorf("TRENDnet could not read SNMP configuration table %s", key)
	}
	if raw, ok := reply[key]; !ok || json.Unmarshal(raw, &value) != nil || value == nil {
		return zero, fmt.Errorf("TRENDnet did not report a valid SNMP configuration table %s", key)
	}
	return *value, nil
}

func (d *device) SNMPConfig(ctx context.Context) (switches.SNMPConfig, error) {
	if !d.hasStockSystemReads() {
		return switches.SNMPConfig{}, switches.ErrUnsupported
	}
	var cfg switches.SNMPConfig
	var err error
	if cfg.Users, err = readSNMPRows(ctx, d, "/users", "snmpUserConfs", func(row nativeSNMPUser) (switches.SNMPUser, bool) {
		user := switches.SNMPUser{
			Name: row.Name, EngineID: row.EngineID, Privilege: row.Privilege,
			Authentication: row.Authentication, Privacy: row.Privacy,
		}
		return user, row.Name != "" && row.EngineID != "" && row.Privilege != "" && row.Authentication != "" && row.Privacy != ""
	}); err != nil {
		return switches.SNMPConfig{}, err
	}
	if cfg.Groups, err = readSNMPRows(ctx, d, "/groups", "snmpGroupConfs", func(row nativeSNMPGroup) (switches.SNMPGroup, bool) {
		return switches.SNMPGroup(row), row.Name != "" && row.Version != "" && row.User != ""
	}); err != nil {
		return switches.SNMPConfig{}, err
	}
	if cfg.Access, err = readSNMPRows(ctx, d, "/accesses", "snmpAccessConfs", func(row nativeSNMPAccess) (switches.SNMPAccess, bool) {
		if row.Group == "" || row.Version == "" || row.Privilege == "" || row.ReadView == nil || row.WriteView == nil || row.NotifyView == nil {
			return switches.SNMPAccess{}, false
		}
		return switches.SNMPAccess{
			Group: row.Group, Version: row.Version, Privilege: row.Privilege,
			ReadView: *row.ReadView, WriteView: *row.WriteView, NotifyView: *row.NotifyView,
		}, true
	}); err != nil {
		return switches.SNMPConfig{}, err
	}
	if cfg.Views, err = readSNMPRows(ctx, d, "/views", "snmpViewConfs", func(row nativeSNMPView) (switches.SNMPView, bool) {
		mask, err := row.Mask.Int64()
		return switches.SNMPView{Name: row.Name, Subtree: row.Subtree, Mask: strconv.FormatInt(mask, 10), Type: row.Type},
			err == nil && mask >= 0 && row.Name != "" && row.Subtree != "" && (row.Type == "Included" || row.Type == "Excluded")
	}); err != nil {
		return switches.SNMPConfig{}, err
	}
	communities, err := readSNMPTable[[]map[string]json.RawMessage](ctx, d, "/communities", "snmpComConfs")
	if err != nil {
		return switches.SNMPConfig{}, err
	}
	targets, err := readSNMPTable[[]map[string]json.RawMessage](ctx, d, "/targetaddrs", "snmpTargetAddrConfs")
	if err != nil {
		return switches.SNMPConfig{}, err
	}
	cfg.CommunityCount = len(communities)
	cfg.NotificationTargets = len(targets)
	if cfg.OtherTablesRevision, err = snmpTableRevision(communities, targets); err != nil {
		return switches.SNMPConfig{}, err
	}
	// Check the engine ID after reading the access tables so this is the
	// last native observation before a possible global enable PATCH.
	global, err := readSNMPTable[nativeSNMPGlobal](ctx, d, "", "snmpGlobalConfs")
	if err != nil {
		return switches.SNMPConfig{}, err
	}
	engineID, err := hex.DecodeString(global.EngineID)
	if global.Enable == nil || err != nil || len(engineID) < 5 || len(engineID) > 32 {
		return switches.SNMPConfig{}, fmt.Errorf("TRENDnet did not report a valid SNMP agent state and engine ID")
	}
	cfg.Enabled, cfg.EngineID = *global.Enable, global.EngineID
	return cfg, nil
}

// Canonicalize row order and use a process-local key so the revision can
// detect changes without retaining community strings or a reusable digest.
func snmpTableRevision(tables ...[]map[string]json.RawMessage) ([32]byte, error) {
	digest := hmac.New(sha256.New, snmpRevisionKey)
	encoder := json.NewEncoder(digest)
	for _, table := range tables {
		rows := make([]string, 0, len(table))
		for _, row := range table {
			data, err := json.Marshal(row)
			if row == nil || err != nil {
				return [32]byte{}, fmt.Errorf("TRENDnet reported malformed SNMP community or notification target data")
			}
			rows = append(rows, string(data))
		}
		slices.Sort(rows)
		if err := encoder.Encode(rows); err != nil {
			return [32]byte{}, fmt.Errorf("could not compare native SNMP community or notification target data")
		}
	}
	return [32]byte(digest.Sum(nil)), nil
}

func readSNMPRows[N any, T comparable](
	ctx context.Context, d *device, suffix, key string, convert func(N) (T, bool),
) ([]T, error) {
	rows, err := readSNMPTable[[]N](ctx, d, suffix, key)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(rows))
	seen := make(map[T]struct{}, len(rows))
	for _, row := range rows {
		value, valid := convert(row)
		if _, duplicate := seen[value]; !valid || duplicate {
			return nil, fmt.Errorf("TRENDnet reported an invalid or duplicate row in SNMP configuration table %s", key)
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out, nil
}

func equalSNMPRows[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for _, row := range a {
		if !slices.Contains(b, row) {
			return false
		}
	}
	return true
}

func equalSNMPConfig(a, b switches.SNMPConfig) bool {
	return a.Enabled == b.Enabled && a.EngineID == b.EngineID &&
		a.CommunityCount == b.CommunityCount && a.NotificationTargets == b.NotificationTargets &&
		a.OtherTablesRevision == b.OtherTablesRevision &&
		equalSNMPRows(a.Users, b.Users) && equalSNMPRows(a.Groups, b.Groups) &&
		equalSNMPRows(a.Access, b.Access) && equalSNMPRows(a.Views, b.Views)
}
