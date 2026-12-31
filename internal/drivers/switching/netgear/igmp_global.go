package netgear

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const igmpGlobalCommand = "mcast_igsGlobal"

// IGMPGlobalConfig is the GS308T global snooping form, independent of
// operational multicast state and per-VLAN configuration.
type IGMPGlobalConfig struct {
	Enabled           bool `json:"enabled"`
	ValidateIPHeaders bool `json:"validate_ip_headers"`
}

type IGMPGlobalIntent struct {
	Enabled  *bool             `json:"enabled,omitempty"`
	Expected *IGMPGlobalConfig `json:"-"`
}

type igmpGlobalForm struct {
	State             *int `json:"igsState"`
	ValidateIPHeaders *int `json:"vlaidIgmpState"`
}

func (d *device) IGMPGlobal(ctx context.Context) (IGMPGlobalConfig, error) {
	if !d.profile.igmpGlobal {
		return IGMPGlobalConfig{}, switches.ErrUnsupported
	}
	var form igmpGlobalForm
	if err := d.get(ctx, igmpGlobalCommand, &form); err != nil {
		return IGMPGlobalConfig{}, err
	}
	if !enumValue(form.State, 2) || !enumValue(form.ValidateIPHeaders, 2) {
		return IGMPGlobalConfig{}, errors.New("NETGEAR global IGMP configuration is incomplete")
	}
	return IGMPGlobalConfig{Enabled: *form.State == 1, ValidateIPHeaders: *form.ValidateIPHeaders == 1}, nil
}

func (d *device) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	config, err := d.IGMPGlobal(ctx)
	if err != nil {
		return switches.MulticastSnoopingConfig{}, err
	}
	return switches.MulticastSnoopingConfig{
		Global: normalizedIGMP(config), VLANs: []switches.MulticastSnoopingVLAN{}, VLANsUnavailable: true,
	}, nil
}

func normalizedIGMP(config IGMPGlobalConfig) switches.MulticastSnoopingGlobal {
	return switches.MulticastSnoopingGlobal{Enabled: config.Enabled, ValidateIPv4Headers: &config.ValidateIPHeaders}
}

func (d *device) UpdateIGMP(ctx context.Context, intent switches.MulticastSnoopingIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.Global == nil || intent.Global.ReportSuppression != nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	native := IGMPGlobalIntent{Enabled: intent.Global.Enabled}
	if baseline := intent.Global.Expected; baseline != nil {
		if baseline.ValidateIPv4Headers == nil {
			return switches.Result{}, switches.ErrConflict
		}
		native.Expected = &IGMPGlobalConfig{Enabled: baseline.Enabled, ValidateIPHeaders: *baseline.ValidateIPv4Headers}
	}
	result, err := d.MutateIGMPGlobal(ctx, native, apply)
	if err != nil {
		return switches.Result{}, err
	}
	result.Before = normalizedIGMP(result.Before.(IGMPGlobalConfig))
	result.After = normalizedIGMP(result.After.(IGMPGlobalConfig))
	return result, nil
}

func (d *device) MutateIGMPGlobal(ctx context.Context, intent IGMPGlobalIntent, apply bool) (switches.Result, error) {
	if !d.profile.igmpGlobal || d.verifiedOnly || webmgmt.VerifiedOnly(ctx) {
		return switches.Result{}, switches.ErrUnsupported
	}
	if intent.Enabled == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	return d.withConfigurationSession(ctx, apply, func(token string) (switches.Result, error) {
		before, err := d.IGMPGlobal(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if intent.Expected != nil && *intent.Expected != before {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR global IGMP settings changed", switches.ErrConflict)
		}
		desired := before
		desired.Enabled = *intent.Enabled
		result := switches.Result{Changed: desired != before, Before: before, After: desired}
		if !result.Changed {
			return result, nil
		}
		// Apply serializes both radio buttons. Keep the stock spelling and
		// preserve the unrelated IPv4-header validation setting.
		form := url.Values{
			"igsState":       {igmpFlag(desired.Enabled)},
			"vlaidIgmpState": {igmpFlag(desired.ValidateIPHeaders)},
		}
		steps := []configurationStep[IGMPGlobalConfig]{{command: igmpGlobalCommand, form: form, after: desired}}
		actual, err := runConfigurationSteps(ctx, d, before, steps, nil, apply, token, d.readProtectedIGMPGlobal,
			func(a, b IGMPGlobalConfig) bool { return a == b })
		if err != nil {
			return switches.Result{}, err
		}
		result.After = actual
		return result, nil
	})
}

func igmpFlag(enabled bool) string {
	if enabled {
		return "1"
	}
	return "0"
}

func (d *device) readProtectedIGMPGlobal(ctx context.Context) (IGMPGlobalConfig, error) {
	if err := d.checkIGMPDependencies(ctx); err != nil {
		return IGMPGlobalConfig{}, err
	}
	return d.IGMPGlobal(ctx)
}

// The global enable bit changes multicast behavior wherever snooping is
// configured, including the management VLAN and logical LAG interfaces.
// Decline both directions when a dependent policy is enabled or unreadable.
func (d *device) checkIGMPDependencies(ctx context.Context) error {
	var interfaces struct {
		Ports []struct{ Admin *int }
	}
	if err := d.get(ctx, "mcast_igsIntf", &interfaces); err != nil {
		return err
	}
	if len(interfaces.Ports) != d.profile.ports+d.profile.lags {
		return errors.New("NETGEAR IGMP interface table has an unexpected layout")
	}
	for _, port := range interfaces.Ports {
		if !enumValue(port.Admin, 2) {
			return errors.New("NETGEAR IGMP interface configuration is incomplete")
		}
		if *port.Admin != 0 {
			return fmt.Errorf("%w: NETGEAR IGMP snooping is configured on an interface", switches.ErrConflict)
		}
	}

	var table struct {
		Rows json.RawMessage `json:"igsVlans"`
	}
	if err := d.get(ctx, "mcast_igsVlan", &table); err != nil {
		return err
	}
	var vlans []struct {
		ID      int  `json:"vlanId"`
		State   *int `json:"state"`
		Querier *int `json:"qryEn"`
	}
	// Stock emits an explicit null when no VLAN is configured for snooping.
	// An absent or malformed table cannot establish a safe topology.
	if len(table.Rows) == 0 || json.Unmarshal(table.Rows, &vlans) != nil {
		return fmt.Errorf("%w: NETGEAR IGMP VLAN table is unavailable", switches.ErrConflict)
	}
	seen := make(map[int]bool, len(vlans))
	for _, vlan := range vlans {
		if !validVID(vlan.ID) || seen[vlan.ID] || !enumValue(vlan.State, 2) || !enumValue(vlan.Querier, 2) {
			return errors.New("NETGEAR IGMP VLAN configuration is incomplete")
		}
		seen[vlan.ID] = true
		if *vlan.State != 0 || *vlan.Querier != 0 {
			return fmt.Errorf("%w: NETGEAR snooping or an IGMP querier is configured on VLAN %d", switches.ErrConflict, vlan.ID)
		}
	}

	var global struct {
		State *int `json:"igsQryState"`
	}
	if err := d.get(ctx, "mcast_igsQry", &global); err != nil {
		return err
	}
	if !enumValue(global.State, 2) {
		return errors.New("NETGEAR global IGMP querier state is incomplete")
	}
	if *global.State != 0 {
		return fmt.Errorf("%w: NETGEAR global IGMP querier is enabled", switches.ErrConflict)
	}
	return d.checkIGMPRouterPolicies(ctx)
}

func (d *device) checkIGMPRouterPolicies(ctx context.Context) error {
	var interfaces struct {
		Ports []struct {
			Enabled *int `json:"rtEn"`
		}
	}
	if err := d.get(ctx, "mcast_igsRtIntf", &interfaces); err != nil {
		return err
	}
	total := d.profile.ports + d.profile.lags
	if len(interfaces.Ports) != total {
		return fmt.Errorf("%w: incomplete NETGEAR IGMP router interface table", switches.ErrConflict)
	}
	for i, port := range interfaces.Ports {
		if !enumValue(port.Enabled, 2) {
			return fmt.Errorf("%w: invalid NETGEAR IGMP router interface state at index %d", switches.ErrConflict, i)
		}
		if *port.Enabled != 0 {
			return fmt.Errorf("%w: NETGEAR IGMP router policy enabled on interface index %d", switches.ErrConflict, i)
		}
	}
	// The stock VLAN router table is scoped to one zero-based physical or
	// logical interface. Confirm the echoed selector before trusting the rows.
	for i := range total {
		var table struct {
			Port *int            `json:"selPort"`
			Rows json.RawMessage `json:"igsVlans"`
		}
		if err := d.get(ctx, "mcast_igsRtVlan&selPort="+strconv.Itoa(i), &table); err != nil {
			return err
		}
		var rows []struct {
			VLAN    int  `json:"vlanId"`
			Enabled *int `json:"rtEn"`
		}
		// Firmware returns an explicit null when the selected port has no rows.
		if table.Port == nil || *table.Port != i || len(table.Rows) == 0 || json.Unmarshal(table.Rows, &rows) != nil {
			return fmt.Errorf("%w: incomplete NETGEAR IGMP VLAN router table for interface index %d", switches.ErrConflict, i)
		}
		seen := make(map[int]bool, len(rows))
		for _, row := range rows {
			if !validVID(row.VLAN) || seen[row.VLAN] || !enumValue(row.Enabled, 2) {
				return fmt.Errorf("%w: invalid NETGEAR IGMP VLAN router policy for interface index %d", switches.ErrConflict, i)
			}
			seen[row.VLAN] = true
			if *row.Enabled != 0 {
				return fmt.Errorf("%w: NETGEAR IGMP router policy enabled on VLAN %d at interface index %d",
					switches.ErrConflict, row.VLAN, i)
			}
		}
	}
	return nil
}
