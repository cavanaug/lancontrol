package trendnetrest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type multicastProtocol struct {
	path       string
	maxVersion int
}

var (
	trafficIGMP = multicastProtocol{path: "/api/igmp", maxVersion: 3}
	trafficMLD  = multicastProtocol{path: "/api/mld", maxVersion: 2}
)

// nativeMulticastVLAN holds VLAN policy. The elected querier's version
// (querierVer) is operational and does not belong in the write baseline.
type nativeMulticastVLAN struct {
	ID      int   `json:"vlanID"`
	Enabled *bool `json:"enable"`
	Version *int  `json:"versionID"`

	// These additional configured fields are preserved by the scoped form.
	FastLeave            *bool   `json:"fastLeave"`
	QuerierEnabled       *bool   `json:"querierState"`
	QueryInterval        *int    `json:"queryInterval"`
	ResponseInterval     *int    `json:"responseInterval"`
	StartupQueryCounter  *int    `json:"startupQueryCounter"`
	StartupQueryInterval *int    `json:"startupQueryInterval"`
	StaticRouters        *string `json:"routerStaticList"`
	ForbiddenRouters     *string `json:"routerForbiddenList"`
}

type nativeMulticastPort struct {
	ID        int   `json:"portID"`
	FastLeave *bool `json:"fastLeave"`
}

type nativeMulticastConfig struct {
	Enabled           *bool                 `json:"enable"`
	Mode              string                `json:"mode"`
	ReportSuppression *int                  `json:"reportSuppression"`
	VLANs             []nativeMulticastVLAN `json:"vlan"`
	Ports             []nativeMulticastPort `json:"port"`
}

type nativeMulticastGlobalPatch struct {
	Enabled           bool   `json:"enable"`
	ReportSuppression int    `json:"reportSuppression"`
	Mode              string `json:"mode,omitempty"`
}

type nativeMulticastVLANPatch struct {
	ID      int  `json:"vlanID"`
	Enabled bool `json:"enable"`
	Version int  `json:"versionID"`
}

type multicastState struct {
	config switches.MulticastSnoopingConfig
	native nativeMulticastConfig
}

func (d *device) readMulticastConfig(ctx context.Context, protocol multicastProtocol) (multicastState, error) {
	if !d.hasStockLayer2Reads() {
		return multicastState{}, switches.ErrUnsupported
	}
	var reply struct {
		IGMP nativeMulticastConfig `json:"igmpConfs"`
		MLD  nativeMulticastConfig `json:"mldConfs"`
	}
	if err := d.get(ctx, protocol.path, &reply); err != nil {
		return multicastState{}, err
	}
	native := reply.IGMP
	if protocol == trafficMLD {
		native = reply.MLD
	}
	if native.Enabled == nil || native.ReportSuppression == nil || *native.ReportSuppression < 0 || *native.ReportSuppression > 25 ||
		(native.Mode != "MAC" && native.Mode != "IP") || native.VLANs == nil {
		return multicastState{}, errors.New("TRENDnet multicast snooping configuration is missing or invalid")
	}
	slices.SortFunc(native.VLANs, func(a, b nativeMulticastVLAN) int { return cmp.Compare(a.ID, b.ID) })
	rows := make([]switches.MulticastSnoopingVLAN, 0, len(native.VLANs))
	versionsMissing := false
	for i, row := range native.VLANs {
		if !validVLAN(row.ID) || row.Enabled == nil || (i > 0 && native.VLANs[i-1].ID == row.ID) {
			return multicastState{}, errors.New("TRENDnet multicast snooping VLAN table contains an invalid or duplicate row")
		}
		if row.Version == nil {
			versionsMissing = true
			continue
		}
		if *row.Version < 1 || *row.Version > protocol.maxVersion {
			return multicastState{}, fmt.Errorf("TRENDnet multicast snooping VLAN %d has an invalid version", row.ID)
		}
		rows = append(rows, switches.MulticastSnoopingVLAN{ID: row.ID, Enabled: *row.Enabled, Version: *row.Version})
	}
	if versionsMissing {
		// Stock browser data can omit versionID while reporting
		// querierVer. The elected querier's version is not the VLAN setting.
		rows = rows[:0]
	}
	if native.Ports != nil {
		if err := d.orderMulticastPorts(native.Ports); err != nil {
			return multicastState{}, err
		}
	}
	return multicastState{
		config: switches.MulticastSnoopingConfig{
			Global: switches.MulticastSnoopingGlobal{Enabled: *native.Enabled, ReportSuppression: native.ReportSuppression, Mode: strings.ToLower(native.Mode)},
			VLANs:  rows, VLANsUnavailable: versionsMissing,
		},
		native: native,
	}, nil
}

func (d *device) readMulticastWriteBaseline(ctx context.Context, protocol multicastProtocol) (multicastState, error) {
	state, err := d.readMulticastConfig(ctx, protocol)
	if err != nil {
		return multicastState{}, err
	}
	if state.config.VLANsUnavailable {
		return multicastState{}, errors.New("TRENDnet multicast snooping VLAN version is missing from the write baseline")
	}
	return state, nil
}

func (d *device) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	state, err := d.readMulticastConfig(ctx, trafficIGMP)
	return state.config, err
}

func (d *device) MLDConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	state, err := d.readMulticastConfig(ctx, trafficMLD)
	return state.config, err
}

func (d *device) UpdateIGMP(ctx context.Context, intent switches.MulticastSnoopingIntent, apply bool) (switches.Result, error) {
	return d.updateMulticast(ctx, trafficIGMP, intent, apply)
}

func (d *device) UpdateMLD(ctx context.Context, intent switches.MulticastSnoopingIntent, apply bool) (switches.Result, error) {
	return d.updateMulticast(ctx, trafficMLD, intent, apply)
}

func (d *device) updateMulticast(ctx context.Context, protocol multicastProtocol, intent switches.MulticastSnoopingIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if i := intent.Global; i != nil && i.ReportSuppression != nil && *i.ReportSuppression > 25 {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if i := intent.VLAN; i != nil && i.Version != nil && *i.Version > protocol.maxVersion {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	return applyTrafficEdit(ctx, d, apply, func(ctx context.Context) (multicastState, error) {
		return d.readMulticastWriteBaseline(ctx, protocol)
	}, func(before multicastState) (trafficEdit[multicastState], error) {
		return planMulticastEdit(before, protocol, intent)
	})
}

func planMulticastEdit(before multicastState, protocol multicastProtocol, intent switches.MulticastSnoopingIntent) (trafficEdit[multicastState], error) {
	edit := trafficEdit[multicastState]{desired: before, path: protocol.path}
	if i := intent.Global; i != nil {
		after := before.config.Global
		applyTrafficField(&after.Enabled, i.Enabled)
		if i.ReportSuppression != nil {
			after.ReportSuppression = i.ReportSuppression
		}
		result, err := trafficResult(before.config.Global, after, i.Expected)
		if err != nil {
			return edit, err
		}
		edit.result, edit.desired.config.Global = result, after
		edit.desired.native.Enabled, edit.desired.native.ReportSuppression = &after.Enabled, after.ReportSuppression
		body := nativeMulticastGlobalPatch{Enabled: after.Enabled, ReportSuppression: *after.ReportSuppression}
		if protocol == trafficMLD {
			body.Mode = before.native.Mode
		}
		edit.payload = body
		edit.check = func(state writeState) error {
			if !before.config.Global.Enabled && !after.Enabled {
				return nil
			}
			if !trafficVLANInventoryMatches(state, before.config.VLANs, func(v switches.MulticastSnoopingVLAN) int { return v.ID }) {
				return fmt.Errorf("%w: TRENDnet multicast and VLAN inventory views disagree", switches.ErrConflict)
			}
			for _, row := range before.config.VLANs {
				if row.Enabled {
					if err := checkMulticastVLAN(state, row.ID); err != nil {
						return err
					}
				}
			}
			return nil
		}
		return edit, nil
	}

	i := intent.VLAN
	index := slices.IndexFunc(before.config.VLANs, func(row switches.MulticastSnoopingVLAN) bool { return row.ID == i.ID })
	if index < 0 {
		return edit, switches.ErrNotFound
	}
	old := before.config.VLANs[index]
	after := old
	applyTrafficField(&after.Enabled, i.Enabled)
	applyTrafficField(&after.Version, i.Version)
	result, err := trafficResult(old, after, i.Expected)
	if err != nil {
		return edit, err
	}
	edit.result = result
	edit.desired.config.VLANs = slices.Clone(before.config.VLANs)
	edit.desired.config.VLANs[index] = after
	edit.desired.native.VLANs = slices.Clone(before.native.VLANs)
	edit.desired.native.VLANs[index].Enabled, edit.desired.native.VLANs[index].Version = &after.Enabled, &after.Version
	edit.payload = struct {
		VLANs []nativeMulticastVLANPatch `json:"vlan"`
	}{VLANs: []nativeMulticastVLANPatch{{ID: after.ID, Enabled: after.Enabled, Version: after.Version}}}
	edit.check = func(state writeState) error { return checkMulticastVLAN(state, after.ID) }
	return edit, nil
}

func checkMulticastVLAN(state writeState, id int) error {
	members, err := trafficVLANMembers(state, id)
	if err != nil {
		return err
	}
	return checkTrafficPorts(state, members)
}
