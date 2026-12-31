package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	daiVLANPath       = "/api/system/settings/dai/vlan"
	daiPortPath       = "/api/system/settings/dai/port"
	daiValidationPath = "/api/system/settings/dai/validation"
)

type nativeDAIVLAN struct {
	ID      int   `json:"vlanID"`
	Enabled *bool `json:"vlanState,omitempty"`
}

type nativeDAIPort struct {
	Port    int   `json:"portNo"`
	Trusted *bool `json:"trustEnable"`
}

type nativeDAIValidation struct {
	SourceMAC      *bool `json:"srcMacState"`
	DestinationMAC *bool `json:"dstMacState"`
	IP             *bool `json:"ipState"`
}

func (d *device) DAI(ctx context.Context) (switches.DAI, error) {
	if !d.writeUI || !d.profile.is7124Stock() {
		return switches.DAI{}, switches.ErrUnsupported
	}
	var vlans struct {
		Rows []nativeDAIVLAN `json:"daiVlanConfs"`
	}
	var ports struct {
		Rows []nativeDAIPort `json:"daiPortConfs"`
	}
	var validation struct {
		Rows []nativeDAIValidation `json:"daiValidConfs"`
	}
	for _, req := range []struct {
		path string
		out  any
	}{{daiVLANPath, &vlans}, {daiPortPath, &ports}, {daiValidationPath, &validation}} {
		if err := d.get(ctx, req.path, req.out); err != nil {
			return switches.DAI{}, err
		}
	}
	if vlans.Rows == nil || len(ports.Rows) != d.profile.physicalPorts || len(validation.Rows) != 1 {
		return switches.DAI{}, errors.New("TRENDnet DAI configuration is incomplete")
	}
	out := switches.DAI{
		VLANs: make([]int, 0, len(vlans.Rows)),
		Ports: make([]switches.DAIPort, len(ports.Rows)),
	}
	seen := make(map[int]bool, len(vlans.Rows))
	for _, vlan := range vlans.Rows {
		// GET lists enabled VLAN IDs only. A false state is inconsistent
		// with that response contract.
		if !validVLAN(vlan.ID) || seen[vlan.ID] || vlan.Enabled != nil && !*vlan.Enabled {
			return switches.DAI{}, errors.New("TRENDnet returned an invalid or duplicate DAI VLAN")
		}
		seen[vlan.ID] = true
		out.VLANs = append(out.VLANs, vlan.ID)
	}
	slices.Sort(out.VLANs)
	for _, row := range ports.Rows {
		if row.Port < 1 || row.Port > len(out.Ports) || row.Trusted == nil || out.Ports[row.Port-1].Port != "" {
			return switches.DAI{}, errors.New("TRENDnet returned an invalid or duplicate DAI port")
		}
		out.Ports[row.Port-1] = switches.DAIPort{Port: strconv.Itoa(row.Port), Trusted: *row.Trusted}
	}
	flags := validation.Rows[0]
	if flags.SourceMAC == nil || flags.DestinationMAC == nil || flags.IP == nil {
		return switches.DAI{}, errors.New("TRENDnet DAI validation flags are incomplete")
	}
	out.Validation = switches.DAIValidation{SourceMAC: *flags.SourceMAC, DestinationMAC: *flags.DestinationMAC, IP: *flags.IP}
	return out, nil
}

func (d *device) MutateDAI(ctx context.Context, intent switches.DAIIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	// This stock profile is draft-only, so it cannot be opened under
	// verified-only. applyAdvanced also rejects a verified-only context.
	return applyAdvanced(ctx, d, apply, d.profile.is7124Stock() && d.layer2DraftWrites, d.DAI, func(before switches.DAI) (advancedChange[switches.DAI], error) {
		return d.planDAI(ctx, before, intent)
	})
}

func (d *device) planDAI(ctx context.Context, before switches.DAI, intent switches.DAIIntent) (advancedChange[switches.DAI], error) {
	if err := checkAdvancedBaseline(before, intent.Expected); err != nil {
		return advancedChange[switches.DAI]{}, err
	}
	after := before
	var change advancedChange[switches.DAI]
	var affectedVLANs []int
	var affectedPorts []string
	switch {
	case intent.VLAN != nil:
		id, enable := intent.VLAN.ID, *intent.VLAN.Enabled
		idx, existed := slices.BinarySearch(before.VLANs, id)
		if enable && !existed {
			after.VLANs = slices.Insert(slices.Clone(before.VLANs), idx, id)
		} else if !enable && existed {
			after.VLANs = slices.Delete(slices.Clone(before.VLANs), idx, idx+1)
		} else {
			// The vendor form requires an existing VLAN even when there is
			// no change to its inspection state.
			rows, err := d.VLANs(readsnapshot.Bypass(ctx))
			if err != nil {
				return advancedChange[switches.DAI]{}, err
			}
			if !slices.ContainsFunc(rows, func(row switches.VLAN) bool { return row.ID == id }) {
				return advancedChange[switches.DAI]{}, fmt.Errorf("%w: VLAN %d", switches.ErrNotFound, id)
			}
		}
		change.path = daiVLANPath
		change.payload = []nativeDAIVLAN{{ID: id, Enabled: &enable}}
		affectedVLANs = []int{id}
	case intent.Port != nil:
		port := intent.Port.Port
		num := d.profile.portNumber(port)
		if num == 0 || num > len(before.Ports) {
			return advancedChange[switches.DAI]{}, fmt.Errorf("%w: DAI physical port %s", switches.ErrNotFound, port)
		}
		after.Ports = slices.Clone(before.Ports)
		after.Ports[num-1].Trusted = *intent.Port.Trusted
		change.path = daiPortPath
		change.payload = []nativeDAIPort{{Port: num, Trusted: intent.Port.Trusted}}
		affectedPorts = []string{port}
	case intent.Validation != nil:
		flags := intent.Validation
		if flags.SourceMAC != nil {
			after.Validation.SourceMAC = *flags.SourceMAC
		}
		if flags.DestinationMAC != nil {
			after.Validation.DestinationMAC = *flags.DestinationMAC
		}
		if flags.IP != nil {
			after.Validation.IP = *flags.IP
		}
		change.path = daiValidationPath
		change.payload = []nativeDAIValidation{{
			SourceMAC: &after.Validation.SourceMAC, DestinationMAC: &after.Validation.DestinationMAC, IP: &after.Validation.IP,
		}}
		affectedVLANs = before.VLANs
	}
	change.result = switches.Result{Changed: !reflect.DeepEqual(before, after), Before: before, After: after}
	change.method = http.MethodPatch
	change.guard = func(native switches.DAI, network writeState) error {
		for _, id := range native.VLANs {
			if _, ok := network.vlans[id]; !ok {
				return fmt.Errorf("%w: DAI references missing VLAN %d", switches.ErrConflict, id)
			}
		}
		if err := network.checkAdvancedVLANs(affectedVLANs); err != nil {
			return err
		}
		if err := network.checkPorts(affectedPorts); err != nil {
			return err
		}
		return network.checkPortMembership(affectedPorts)
	}
	change.matches = func(actual switches.DAI) bool { return reflect.DeepEqual(actual, after) }
	return change, nil
}
