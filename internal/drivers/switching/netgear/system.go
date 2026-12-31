package netgear

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/url"
	"reflect"
	"regexp"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type nativeSystemIdentity struct {
	Model    string `json:"txtVerModelName"`
	Firmware string `json:"txtSwVer"`
	Boot     string `json:"txtBootVer"`
}

type nativeSystemInfo struct {
	nativeSystemIdentity
	Serial   string          `json:"sysSN"`
	MAC      string          `json:"macAddr"`
	Product  string          `json:"sysProduct"`
	ObjectID string          `json:"sysObjectOid"`
	Cloud    json.RawMessage `json:"cloudApp"`
	Name     *string         `json:"sysName"`
	Location *string         `json:"sysLocation"`
	Contact  *string         `json:"sysContact"`
	Days     *uint32         `json:"sysUpTimeDays"`
	Hours    *uint32         `json:"sysUpTimeHours"`
	Minutes  *uint32         `json:"sysUpTimeMins"`
	Seconds  *uint32         `json:"sysUpTimeSecs"`
}

func (d *device) readSystemInfo(ctx context.Context) (nativeSystemInfo, error) {
	var info nativeSystemInfo
	err := d.get(ctx, "sys_info", &info)
	return info, err
}

func (n nativeSystemIdentity) identity() switches.Identity {
	return switches.Identity{Brand: "NETGEAR", Model: n.Model, Firmware: n.Firmware, Boot: n.Boot}
}

func (d *device) readIdentityRecord(ctx context.Context) (switches.Identity, json.RawMessage, error) {
	var record json.RawMessage
	if err := d.get(ctx, "sys_info", &record); err != nil {
		return switches.Identity{}, nil, err
	}
	var identity nativeSystemIdentity
	if err := json.Unmarshal(record, &identity); err != nil {
		return switches.Identity{}, nil, err
	}
	return identity.identity(), record, nil
}

func (n nativeSystemInfo) settings() switches.SystemSettings {
	return switches.SystemSettings{Name: n.Name, Location: n.Location, Contact: n.Contact}
}

func (n nativeSystemInfo) baseMAC() string {
	if mac, err := net.ParseMAC(n.MAC); err == nil && len(mac) == 6 && mac[0]&1 == 0 && mac.String() != "00:00:00:00:00:00" {
		return mac.String()
	}
	return ""
}

func (n nativeSystemInfo) uptimeSeconds() *uint64 {
	if n.Days == nil || n.Hours == nil || n.Minutes == nil || n.Seconds == nil ||
		*n.Hours >= 24 || *n.Minutes >= 60 || *n.Seconds >= 60 {
		return nil
	}
	return new(uint64(*n.Days)*86400 + uint64(*n.Hours)*3600 + uint64(*n.Minutes)*60 + uint64(*n.Seconds))
}

func (d *device) matchesSystemIdentity(info nativeSystemInfo) bool {
	return d.profile.matches(info.identity()) &&
		(d.serial == "" || info.Serial == "" || info.Serial == d.serial)
}

func (d *device) SystemInfo(ctx context.Context) (switches.SystemInfo, error) {
	native, err := d.readSystemInfo(ctx)
	if err != nil {
		return switches.SystemInfo{}, err
	}
	if !d.matchesSystemIdentity(native) {
		return switches.SystemInfo{}, fmt.Errorf("%w: NETGEAR identity changed", switches.ErrConflict)
	}
	info := switches.SystemInfo{SerialNumber: native.Serial, ObjectID: native.ObjectID}
	if info.SerialNumber == "" {
		info.SerialNumber = d.serial
	}
	if !strings.HasPrefix(strings.TrimSpace(native.Product), "lang(") {
		info.ProductName = native.Product
	}
	info.BaseMAC = native.baseMAC()
	if settings := native.settings(); settings.Fields() != 0 {
		info.Settings = &settings
	}
	info.UptimeSeconds = native.uptimeSeconds()
	var memory struct {
		Total     *uint64 `json:"totalSysMem"`
		Available *uint64 `json:"availMem"`
	}
	if err := d.get(ctx, "sys_cpu_status", &memory); err != nil {
		return switches.SystemInfo{}, err
	}
	if memory.Total != nil && *memory.Total > 0 && *memory.Total <= math.MaxUint64/1024 {
		info.TotalMemoryBytes = new(*memory.Total * 1024)
		if memory.Available != nil && *memory.Available <= *memory.Total {
			info.AvailableMemoryBytes = new(*memory.Available * 1024)
		}
	}
	return info, nil
}

const systemSettingsFields = switches.SystemName | switches.SystemLocation | switches.SystemContact

func (n nativeSystemInfo) localSettings() bool {
	switch string(n.Cloud) {
	case "", "null", "false", "0":
		return true
	default:
		return false
	}
}

func (n nativeSystemInfo) configurable(serial string) bool {
	return serial != "" && serial == n.Serial && n.localSettings() &&
		n.settings().Fields() == systemSettingsFields && validSystemSettings(n.settings())
}

var systemNamePattern = regexp.MustCompile(`^[A-Za-z0-9_ -]*$`)

func validSystemSettings(s switches.SystemSettings) bool {
	if s.Name == nil || !systemNamePattern.MatchString(*s.Name) {
		return false
	}
	for _, value := range []*string{s.Name, s.Location, s.Contact} {
		if value == nil || len(*value) > 255 ||
			strings.IndexFunc(*value, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
			return false
		}
	}
	return true
}

func (d *device) WritableSystemSettings() switches.SystemSetting { return systemSettingsFields }

func (d *device) MutateSystemSettings(ctx context.Context, intent switches.SystemSettingsIntent, apply bool) (switches.Result, error) {
	if d.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	return d.withConfigurationSession(ctx, apply, func(token string) (switches.Result, error) {
		native, err := d.readSystemInfo(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if !native.localSettings() {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR system settings are cloud-managed", switches.ErrUnsupported)
		}
		before := native.settings()
		if !d.matchesSystemIdentity(native) || !native.configurable(d.serial) {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR identity or system settings could not be verified", switches.ErrConflict)
		}
		if intent.Expected != nil && !reflect.DeepEqual(before, *intent.Expected) {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR system settings changed; abort and restage", switches.ErrConflict)
		}
		after := intent.Overlay(before)
		if !validSystemSettings(after) {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR system settings require printable ASCII and a maximum of 255 characters; the name allows letters, digits, spaces, underscores and hyphens", switches.ErrInvalidRequest)
		}
		result := switches.Result{Before: before, After: after, Changed: !reflect.DeepEqual(before, after)}
		if !result.Changed {
			return result, nil
		}
		if !validFormToken(token) {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR did not issue a system settings form token", switches.ErrConflict)
		}
		if !apply {
			return result, nil
		}
		if err := ctx.Err(); err != nil {
			return switches.Result{}, err
		}
		// The native handler calls all three setters, even for omitted fields.
		form := url.Values{"sysName": {*after.Name}, "sysLocation": {*after.Location}, "sysContact": {*after.Contact}}
		var ack struct{ Status string }
		writeErr := d.postForm(ctx, "sys_info", form.Encode(), token, &ack)
		actual, readErr := d.readSystemInfo(ctx)
		if writeErr != nil || ack.Status != "ok" || readErr != nil || !d.matchesSystemIdentity(actual) ||
			actual.Serial != native.Serial || actual.MAC != native.MAC || !actual.localSettings() || !reflect.DeepEqual(actual.settings(), after) {
			return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR system settings", switches.ErrApplyUncertain)
		}
		return result, nil
	})
}
