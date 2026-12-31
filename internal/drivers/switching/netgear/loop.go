package netgear

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const loopProtectionBoot = "1.0.0.1"

type loopProtectionPort struct {
	Status *int
	State  *int
	Action *int `json:"act"`
	Loop   json.RawMessage
}

type protectedLoopState struct {
	loop  loopProtectionState
	vlan  vlanWriteState
	ports []switches.PortStatus
}

func (d *device) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	if err := intent.ValidateEnabled(); err != nil {
		return switches.Result{}, err
	}
	if d.verifiedOnly || webmgmt.VerifiedOnly(ctx) || d.Identity().Boot != loopProtectionBoot || d.serial == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	return d.withConfigurationSession(ctx, apply, func(token string) (switches.Result, error) {
		before, err := d.LoopDetectionConfig(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if intent.Expected != nil && *intent.Expected != before {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR loop protection changed; abort and restage", switches.ErrConflict)
		}
		desired := switches.LoopDetectionConfig{Enabled: *intent.Enabled}
		result := switches.Result{Changed: before != desired, Before: before, After: desired}
		if !result.Changed {
			return result, nil
		}
		protected, err := d.readProtectedLoopState(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if (*protected.loop.Admin == 1) != before.Enabled {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR loop protection changed before validation", switches.ErrConflict)
		}
		state := 0
		if desired.Enabled {
			state = 1
		}
		form := url.Values{
			"admin": {strconv.Itoa(state)}, "txInterval": {strconv.Itoa(*protected.loop.Interval)},
			"rxPdu": {strconv.Itoa(*protected.loop.Receive)}, "disableTimer": {strconv.Itoa(*protected.loop.Recovery)},
		}
		target := protected
		target.loop.Admin = &state
		steps := []configurationStep[protectedLoopState]{{command: "loop_protect", form: form, after: target}}
		_, err = runConfigurationSteps(ctx, d, protected, steps, nil, apply, token, d.readProtectedLoopState,
			func(a, b protectedLoopState) bool {
				return reflect.DeepEqual(a.loop, b.loop) && a.vlan.equal(b.vlan) && reflect.DeepEqual(a.ports, b.ports)
			})
		if err != nil {
			return switches.Result{}, err
		}
		return result, nil
	})
}

func (d *device) readProtectedLoopState(ctx context.Context) (protectedLoopState, error) {
	identity, err := d.readIdentity(ctx)
	if err != nil {
		return protectedLoopState{}, err
	}
	if !d.profile.matches(identity) || identity.Boot != loopProtectionBoot {
		return protectedLoopState{}, fmt.Errorf("%w: NETGEAR identity changed", switches.ErrConflict)
	}
	loop, err := d.readLoopProtection(ctx)
	if err != nil {
		return protectedLoopState{}, err
	}
	if len(loop.Ports) != len(d.portLabels) || *loop.Interval < 1 || *loop.Interval > 10 ||
		loop.Receive == nil || *loop.Receive < 1 || *loop.Receive > 10 || *loop.Recovery < 0 || *loop.Recovery > 604800 {
		return protectedLoopState{}, fmt.Errorf("%w: NETGEAR writable loop protection settings are incomplete", switches.ErrConflict)
	}
	for _, port := range loop.Ports {
		// The current loop flag and diagnostic-disable state are separate.
		if !enumValue(port.Status, 2) || !enumValue(port.State, 2) || !enumValue(port.Action, 3) ||
			(string(port.Loop) != "0" && string(port.Loop) != "false") {
			return protectedLoopState{}, fmt.Errorf("%w: NETGEAR loop or interface policy is not clear", switches.ErrConflict)
		}
	}
	if err := d.checkWritePorts(ctx, d.portLabels[:d.profile.ports]); err != nil {
		return protectedLoopState{}, err
	}
	vlan, err := d.readVLANWriteState(ctx)
	if err != nil {
		return protectedLoopState{}, err
	}
	management, ok := vlan.vlans[vlan.reserved[0]]
	if !ok {
		return protectedLoopState{}, fmt.Errorf("%w: NETGEAR management VLAN is missing", switches.ErrConflict)
	}
	ports, err := d.PortStatus(readsnapshot.Bypass(ctx))
	if err != nil {
		return protectedLoopState{}, err
	}
	live := 0
	for i, port := range ports {
		if port.LinkUp == nil || port.Enabled == nil {
			return protectedLoopState{}, fmt.Errorf("%w: NETGEAR loop protection requires known link and administrative state", switches.ErrConflict)
		}
		if !*port.LinkUp {
			continue
		}
		live++
		// Only one live link is allowed. Its RX policy must not shut the
		// port down, and its VLAN membership must carry management.
		carriesManagement := slices.Contains(management.value.Tagged, port.Port) ||
			(vlan.ports[i].PVID == management.value.ID && slices.Contains(management.value.Untagged, port.Port))
		if live > 1 || !*port.Enabled || !carriesManagement || *loop.Ports[i].Action != 0 {
			return protectedLoopState{}, fmt.Errorf("%w: NETGEAR loop protection requires a quiescent switch or one live management port with Log-only RX action", switches.ErrConflict)
		}
	}
	return protectedLoopState{loop: loop, vlan: vlan, ports: ports}, nil
}
