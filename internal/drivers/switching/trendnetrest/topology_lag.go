package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const topologyLAGPath = "/api/lag"

var topologyLAGModes = [...]switches.LAGMode{switches.LAGModeDisabled, switches.LAGModeStatic, switches.LAGModeLACP}

type nativeLAGSlotPatch struct {
	ID      int    `json:"lagID"`
	Mode    int    `json:"mode"`
	Members string `json:"memberPorts"`
}

type lagTopology struct {
	config switches.LinkAggregationConfig
	active [][]string
	raw    []nativeLAGSlotPatch
}

func (a lagTopology) equal(b lagTopology) bool {
	return reflect.DeepEqual(a.config, b.config) && reflect.DeepEqual(a.active, b.active)
}

func (d *device) LinkAggregationConfig(ctx context.Context) (switches.LinkAggregationConfig, error) {
	if !d.hasStockLayer2Reads() {
		return switches.LinkAggregationConfig{}, switches.ErrUnsupported
	}
	view, err := d.readLAGView(ctx)
	if err != nil {
		return switches.LinkAggregationConfig{}, err
	}
	if view.configErr != nil {
		return switches.LinkAggregationConfig{}, view.configErr
	}
	config := view.config
	config.PortLACP = slices.Clone(config.PortLACP)
	config.Slots = slices.Clone(config.Slots)
	for i := range config.Slots {
		config.Slots[i].Members = slices.Clone(config.Slots[i].Members)
	}
	return config, nil
}

func (d *device) readLAGTopology(ctx context.Context) (lagTopology, error) {
	if !d.hasStockLayer2Reads() {
		return lagTopology{}, switches.ErrUnsupported
	}
	native, err := d.readLAGResponse(ctx)
	if err != nil {
		return lagTopology{}, err
	}
	return d.decodeLAGTopology(native)
}

func (d *device) decodeLAGTopology(data json.RawMessage) (lagTopology, error) {
	var native struct {
		Priority  *int            `json:"systemPriority"`
		Algorithm string          `json:"loadBalanceAlgorithm"`
		Slots     []nativeLAGSlot `json:"portTrunkings"`
		Timeouts  []struct {
			Port    int                      `json:"portNo"`
			Timeout switches.LACPPortTimeout `json:"timeout"`
		} `json:"portTimeout"`
	}
	if err := decodeLAGResponse(data, &native); err != nil {
		return lagTopology{}, err
	}
	p := d.profile
	if len(native.Slots) != p.trunkPorts || native.Priority == nil || *native.Priority < 0 || *native.Priority > 65535 ||
		!validLACPAlgorithm(native.Algorithm) {
		return lagTopology{}, errors.New("TRENDnet incomplete or invalid LAG or LACP configuration")
	}
	timeouts := make([]switches.LACPPortConfig, len(native.Timeouts))
	for i, row := range native.Timeouts {
		if row.Timeout != switches.LACPTimeoutLong && row.Timeout != switches.LACPTimeoutShort {
			return lagTopology{}, errors.New("TRENDnet invalid LACP port timeout")
		}
		timeouts[i] = switches.LACPPortConfig{Port: strconv.Itoa(row.Port), Timeout: row.Timeout}
	}
	timeouts, err := orderedPolicyRows(p, timeouts, func(row switches.LACPPortConfig) string { return row.Port })
	if err != nil {
		return lagTopology{}, err
	}
	state := lagTopology{
		config: switches.LinkAggregationConfig{
			Slots:    make([]switches.LAGSlot, p.trunkPorts),
			LACP:     switches.LACPSettings{SystemPriority: *native.Priority, LoadBalanceAlgorithm: native.Algorithm},
			PortLACP: timeouts,
		},
		active: make([][]string, p.trunkPorts),
		raw:    make([]nativeLAGSlotPatch, p.trunkPorts),
	}
	occupied := p.portSet()
	for _, row := range native.Slots {
		index := row.ID - 1
		if row.ID < 1 || row.ID > p.trunkPorts || state.raw[index].ID != 0 || row.Mode == nil || *row.Mode < 0 ||
			*row.Mode >= len(topologyLAGModes) || row.Members == nil || row.Active == nil {
			return lagTopology{}, errors.New("TRENDnet incomplete, invalid, or duplicate LAG slot")
		}
		mode := topologyLAGModes[*row.Mode]
		members, err := p.vlanMembers(*row.Members, occupied)
		if err != nil || !validLAGSize(mode, members) {
			return lagTopology{}, errors.New("TRENDnet invalid or overlapping LAG membership")
		}
		for _, id := range members {
			if p.portNumber(id) > p.physicalPorts {
				return lagTopology{}, errors.New("TRENDnet LAG has a logical member")
			}
		}
		active, err := p.vlanMembers(*row.Active, p.portSet())
		if err != nil {
			return lagTopology{}, errors.New("TRENDnet LAG has invalid active membership")
		}
		for _, id := range active {
			if !slices.Contains(members, id) {
				return lagTopology{}, errors.New("TRENDnet LAG has an active port outside the configured members")
			}
		}
		state.config.Slots[index] = switches.LAGSlot{ID: "t" + strconv.Itoa(row.ID), Mode: mode, Members: p.orderedPorts(members)}
		state.active[index] = p.orderedPorts(active)
		state.raw[index] = nativeLAGSlotPatch{ID: row.ID, Mode: *row.Mode, Members: *row.Members}
	}
	return state, nil
}

func validLAGSize(mode switches.LAGMode, members []string) bool {
	if mode == switches.LAGModeDisabled {
		return len(members) == 0
	}
	return len(members) >= 2 && len(members) <= 8
}

func validLACPAlgorithm(algorithm string) bool {
	switch algorithm {
	case "src-mac", "dest-mac", "src-dest-mac", "src-ip", "dest-ip", "src-dest-ip", "dest-l4-port", "src-l4-port":
		return true
	}
	return false
}

func (d *device) MutateLAG(ctx context.Context, intent switches.LAGIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	closeLock, err := d.beginTopology(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer closeLock()

	index := d.profile.portNumber(intent.ID) - d.profile.physicalPorts - 1
	if index < 0 {
		return switches.Result{}, switches.ErrNotFound
	}
	before, err := d.readLAGTopology(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	slot := before.config.Slots[index]
	if intent.Expected != nil && !sameLAGSlot(slot, *intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet LAG slot changed; abort and restage", switches.ErrConflict)
	}
	target := slot
	if intent.Mode != nil {
		target.Mode = *intent.Mode
	}
	if intent.Members != nil {
		target.Members = append(make([]string, 0, len(*intent.Members)), (*intent.Members)...)
	}
	if err := d.checkLAGMembers(before, index, target); err != nil {
		return switches.Result{}, err
	}
	target.Members = d.profile.orderedPorts(target.Members)
	result := switches.Result{Changed: !sameLAGSlot(slot, target), Before: slot, After: target}
	if !result.Changed {
		return result, nil
	}
	affected := append(slices.Clone(slot.Members), target.Members...)
	affected = slices.Compact(d.profile.orderedPorts(affected))
	guard, err := d.readLAGGuard(ctx, before, index, affected)
	if err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	latest, err := d.readLAGTopology(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !before.equal(latest) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet LAG state changed before apply", switches.ErrConflict)
	}
	fresh, err := d.readLAGGuard(ctx, latest, index, affected)
	if err != nil {
		return switches.Result{}, err
	}
	if !guard.equal(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet LAG dependencies changed before apply", switches.ErrConflict)
	}
	patches := slices.Clone(latest.raw)
	patches[index] = nativeLAGSlotPatch{
		ID: index + 1, Mode: slices.Index(topologyLAGModes[:], target.Mode), Members: encodeLAGMembers(target.Members),
	}
	payload := struct {
		Slots []nativeLAGSlotPatch `json:"portTrunkings"`
	}{Slots: patches}
	if err := d.patchTopology(ctx, topologyLAGPath, payload); err != nil {
		return switches.Result{}, err
	}
	after := before
	after.config.Slots = slices.Clone(before.config.Slots)
	after.config.Slots[index] = target
	actual, err := d.readLAGTopology(ctx)
	if err != nil || !after.equal(actual) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet LAG or LACP readback differs", switches.ErrApplyUncertain)
	}
	fresh, err = d.readLAGGuard(ctx, actual, index, affected)
	if err != nil || !guard.equal(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet LAG dependencies could not be verified", switches.ErrApplyUncertain)
	}
	return result, nil
}

func sameLAGSlot(a, b switches.LAGSlot) bool {
	return a.ID == b.ID && a.Mode == b.Mode && slices.Equal(a.Members, b.Members)
}

func (d *device) checkLAGMembers(before lagTopology, index int, target switches.LAGSlot) error {
	if !validLAGSize(target.Mode, target.Members) {
		return fmt.Errorf("%w: a LAG requires two to eight physical members, or no members when disabled", switches.ErrInvalidRequest)
	}
	used := d.profile.portSet()
	for i, slot := range before.config.Slots {
		if i != index {
			for _, id := range slot.Members {
				used[d.profile.portNumber(id)] = true
			}
		}
	}
	seen := d.profile.portSet()
	for _, id := range target.Members {
		n := d.profile.portNumber(id)
		if n == 0 || n > d.profile.physicalPorts || seen[n] {
			return fmt.Errorf("%w: TRENDnet LAG members must be distinct physical port IDs", switches.ErrInvalidRequest)
		}
		if used[n] {
			return fmt.Errorf("%w: TRENDnet port %s is assigned to another LAG", switches.ErrConflict, id)
		}
		seen[n] = true
	}
	return nil
}

func encodeLAGMembers(members []string) string {
	var ranges []string
	for first := 0; first < len(members); {
		last := first
		for last+1 < len(members) {
			a, _ := strconv.Atoi(members[last])
			b, _ := strconv.Atoi(members[last+1])
			if b != a+1 {
				break
			}
			last++
		}
		part := members[first]
		if last != first {
			part += "-" + members[last]
		}
		ranges = append(ranges, part)
		first = last + 1
	}
	return strings.Join(ranges, ",")
}
