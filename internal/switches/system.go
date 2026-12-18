package switches

import (
	"context"
	"strings"
	"unicode"
)

type SystemInfo struct {
	ProductName           string          `json:"product_name,omitempty"`
	Description           string          `json:"description,omitempty"`
	ObjectID              string          `json:"system_object_id,omitempty"`
	BaseMAC               string          `json:"base_mac,omitempty"`
	SerialNumber          string          `json:"serial_number,omitempty"`
	ProtocolVersion       string          `json:"protocol_version,omitempty"`
	UptimeSeconds         *uint64         `json:"uptime_seconds,omitempty"`
	TotalMemoryBytes      *uint64         `json:"total_memory_bytes,omitempty"`
	FreeMemoryBytes       *uint64         `json:"free_memory_bytes,omitempty"`
	AvailableMemoryBytes  *uint64         `json:"available_memory_bytes,omitempty"`
	CPUUtilizationPercent *float64        `json:"cpu_utilization_percent,omitempty"`
	Settings              *SystemSettings `json:"settings,omitempty"`
}

type SystemInfoReader interface {
	SystemInfo(context.Context) (SystemInfo, error)
}

// A nil field was not reported or was not requested; an empty string is
// explicit. Native profiles decide whether and how a setting can be cleared.
type SystemSettings struct {
	Name     *string `json:"name,omitempty"`
	Location *string `json:"location,omitempty"`
	Contact  *string `json:"contact,omitempty"`
}

type SystemSetting uint8

const (
	SystemName SystemSetting = 1 << iota
	SystemLocation
	SystemContact
)

func (s SystemSettings) Fields() SystemSetting {
	var fields SystemSetting
	if s.Name != nil {
		fields |= SystemName
	}
	if s.Location != nil {
		fields |= SystemLocation
	}
	if s.Contact != nil {
		fields |= SystemContact
	}
	return fields
}

func (s SystemSettings) Overlay(base SystemSettings) SystemSettings {
	if s.Name != nil {
		base.Name = s.Name
	}
	if s.Location != nil {
		base.Location = s.Location
	}
	if s.Contact != nil {
		base.Contact = s.Contact
	}
	return base
}

type SystemSettingsIntent struct {
	SystemSettings
	Expected *SystemSettings `json:"-"`
}

func (i SystemSettingsIntent) Validate() error {
	if i.Fields() == 0 {
		return ErrInvalidRequest
	}
	for _, value := range []*string{i.Name, i.Location, i.Contact} {
		if value != nil && strings.IndexFunc(*value, unicode.IsControl) >= 0 {
			return ErrInvalidRequest
		}
	}
	return nil
}

type SystemSettingsWriter interface {
	WritableSystemSettings() SystemSetting
	MutateSystemSettings(context.Context, SystemSettingsIntent, bool) (Result, error)
}

// Management IPv6 is independent of IPv4. A configured gateway is not
// necessarily the current effective route.
type ManagementIPv6 struct {
	Addresses         []ManagementIPv6Address `json:"addresses"`
	ConfiguredGateway string                  `json:"configured_gateway,omitempty"`
	EffectiveGateway  string                  `json:"effective_gateway,omitempty"`
}

type ManagementIPv6Address struct {
	Interface string `json:"interface"`
	Address   string `json:"address"`
	Origin    string `json:"origin,omitempty"`
}

type ManagementIPv6Reader interface {
	ManagementIPv6(context.Context) (ManagementIPv6, error)
}
