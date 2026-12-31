package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type mirrorStep struct {
	after     switches.MirrorSession
	ports     []string
	direction string
}

const (
	mirrorPath       = "/multiple_port_mirror.html"
	mirrorForm       = `form[action="` + mirrorPath + `/a1"]`
	mirrorAllFilters = "^Physical$|^Channel$|^CPU$"
)

func (d *device) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	if d.identity.Boot != rebootBootloader {
		return nil, switches.ErrUnsupported
	}
	page, err := d.page(ctx, "Read port mirroring", mirrorPath, loginPath, nil)
	if err != nil {
		return nil, err
	}
	token, err := csrfToken(page.Find(mirrorForm))
	if err != nil {
		return nil, err
	}
	// The initial page only includes physical ports. XUI's reload action
	// selects the full display without submitting mirror configuration.
	page, err = d.page(ctx, "Read mirror session", mirrorPath+"/a1", mirrorPath, url.Values{
		"CSRFToken": {token}, "submit_flag": {"1"}, "submit_target": {"multiple_port_mirror.html"},
		"clazz_information": {"multiple_port_mirror.html"}, "err_flag": {"0"}, "err_msg": {""},
		"v_2_1_1_extn": {"All"}, "v_2_1_2": {mirrorAllFilters}, "v_2_3_1_extn": {"All"},
		"inputBox_interface_2_1_null": {""}, "inputBox_interface_2_3_null": {""},
	})
	if err != nil {
		return nil, err
	}
	form := page.Find(mirrorForm)
	view, _ := xuiInput(form, "v_2_1_1_extn")
	filter, _ := xuiInput(form, "v_2_1_2")
	id, _ := xuiInput(form, "v_1_1_1")
	mode, _ := xuiInput(form, "v_1_2_1")
	destination, _ := xuiInput(form, "v_1_3_1")
	if !xuiAck(page, mirrorPath) || view != "All" || filter != mirrorAllFilters ||
		id != "1" || (mode != "Enable" && mode != "Disable") {
		return nil, errors.New("invalid NETGEAR mirror configuration view")
	}
	session := switches.MirrorSession{
		ID: 1, Enabled: mode == "Enable", RXSourcePorts: []string{}, TXSourcePorts: []string{},
	}
	if destination == "None" && !session.Enabled {
		destination = ""
	} else if port := interfaceNumber(destination); port == 0 || port > physicalPorts {
		return nil, errors.New("invalid NETGEAR mirror destination")
	}
	session.DestinationPort = destination
	if err := mirrorSources(form, &session); err != nil {
		return nil, err
	}
	return []switches.MirrorSession{session}, nil
}

func (d *device) confirmMirrorProbe(ctx context.Context, port string, status []portStatusRow, mirror *switches.MirrorSession) error {
	if d.identity.Boot != rebootBootloader ||
		slices.ContainsFunc(status, func(row portStatusRow) bool { return row.kind == "Probe" && row.Port != port }) {
		return errVLANMembership
	}
	// Reuse an independently read session during mirror verification. Other
	// VLAN readers need to read it only when they see the exact omission.
	if mirror == nil {
		sessions, err := d.PortMirroring(ctx)
		if err != nil {
			return fmt.Errorf("%w: could not confirm the NETGEAR mirror Probe: %w", errVLANMembership, err)
		}
		mirror = &sessions[0]
	}
	if !mirror.Enabled || mirror.DestinationPort != port {
		return errVLANMembership
	}
	return nil
}

func mirrorSources(form *goquery.Selection, session *switches.MirrorSession) error {
	const slots = physicalPorts + logicalPorts + 1
	var ports, directions [slots]string
	var header bool
	for _, row := range form.Find("tr").EachIter() {
		labelCell := row.ChildrenFiltered(`[id="2_2_1"]`)
		if labelCell.Length() == 0 {
			continue
		}
		directionCell := row.ChildrenFiltered(`[id="2_2_2"]`)
		if labelCell.Length() != 1 || directionCell.Length() != 1 {
			return errors.New("invalid NETGEAR mirror source row")
		}
		label, direction := strings.TrimSpace(labelCell.Text()), strings.TrimSpace(directionCell.Text())
		if !header && label == "Interface" && direction == "Direction" {
			header = true
			continue
		}
		index := interfaceNumber(label)
		if label == "cpu" {
			label, index = "CPU", slots
		}
		if !header || index == 0 || ports[index-1] != "" ||
			(label == session.DestinationPort && direction != "None") {
			return errors.New("invalid or duplicate NETGEAR mirror source")
		}
		ports[index-1], directions[index-1] = label, direction
	}
	for i, port := range ports {
		switch directions[i] {
		case "None":
		case "Rx":
			session.RXSourcePorts = append(session.RXSourcePorts, port)
		case "Tx":
			session.TXSourcePorts = append(session.TXSourcePorts, port)
		case "Tx and Rx":
			session.RXSourcePorts = append(session.RXSourcePorts, port)
			session.TXSourcePorts = append(session.TXSourcePorts, port)
		default:
			return errors.New("incomplete or invalid NETGEAR mirror source table")
		}
	}
	return nil
}

func (d *device) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.ID != 1 {
		return switches.Result{}, switches.ErrNotFound
	}
	if intent.DestinationIngress != nil && *intent.DestinationIngress {
		return switches.Result{}, &switches.WriteUnavailableError{Reason: "field_unsupported", Message: "NETGEAR does not expose destination ingress."}
	}
	unlock, err := d.beginQualifiedConfiguration(ctx, apply)
	if err != nil {
		return switches.Result{}, err
	}
	defer unlock()
	sessions, err := d.PortMirroring(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	before := sessions[0]
	if intent.Expected != nil && !before.Equal(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: NETGEAR mirror configuration changed; abort and restage", switches.ErrConflict)
	}
	after, err := desiredMirror(before, intent)
	if err != nil {
		return switches.Result{}, err
	}
	result := switches.Result{Before: before, After: after, Changed: !before.Equal(after)}
	if !result.Changed {
		return result, nil
	}
	affected, err := mirrorAffected(before, after)
	if err != nil {
		return switches.Result{}, err
	}
	guard, err := d.readMirrorGuard(ctx, before, affected, before.DestinationPort, after.DestinationPort)
	if err != nil {
		return switches.Result{}, err
	}
	steps := mirrorSteps(before, after)
	page, err := d.page(ctx, "Read port mirroring", mirrorPath, loginPath, nil)
	if err != nil {
		return switches.Result{}, err
	}
	for _, step := range steps {
		if _, err := mirrorApplyValues(page.Find(mirrorForm), before, step); err != nil {
			return switches.Result{}, err
		}
	}
	if !apply {
		return result, nil
	}
	current := before
	for i, step := range steps {
		if err := d.verifyMirrorState(ctx, current, guard, affected, before.DestinationPort, after.DestinationPort); err != nil {
			return switches.Result{}, mirrorApplyError(i, err)
		}
		page, err := d.page(ctx, "Read port mirroring", mirrorPath, loginPath, nil)
		if err != nil {
			return switches.Result{}, mirrorApplyError(i, err)
		}
		values, err := mirrorApplyValues(page.Find(mirrorForm), current, step)
		if err != nil {
			return switches.Result{}, mirrorApplyError(i, err)
		}
		if err := ctx.Err(); err != nil {
			return switches.Result{}, mirrorApplyError(i, err)
		}
		reply, err := d.postChange(ctx, "Apply port mirroring", mirrorPath+"/a1", mirrorPath, values)
		if err != nil || !xuiAck(reply, mirrorPath) {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR mirror Apply was not acknowledged", switches.ErrApplyUncertain)
		}
		if err := d.verifyMirrorState(ctx, step.after, guard, affected, before.DestinationPort, after.DestinationPort); err != nil {
			return switches.Result{}, mirrorApplyError(i+1, err)
		}
		current = step.after
	}
	return result, nil
}

func desiredMirror(before switches.MirrorSession, intent switches.MirrorIntent) (switches.MirrorSession, error) {
	if intent.Enabled != nil && !*intent.Enabled {
		return switches.MirrorSession{ID: 1, RXSourcePorts: []string{}, TXSourcePorts: []string{}}, nil
	}
	after := before
	if intent.DestinationPort != nil {
		after.DestinationPort = *intent.DestinationPort
		if index := interfaceNumber(after.DestinationPort); index < 1 || index > physicalPorts {
			return switches.MirrorSession{}, switches.ErrInvalidRequest
		}
	}
	if intent.RXSourcePorts != nil {
		after.RXSourcePorts = append([]string{}, (*intent.RXSourcePorts)...)
	}
	if intent.TXSourcePorts != nil {
		after.TXSourcePorts = append([]string{}, (*intent.TXSourcePorts)...)
	}
	for _, ports := range [][]string{after.RXSourcePorts, after.TXSourcePorts} {
		seen := make(map[string]bool)
		for _, port := range ports {
			if seen[port] || port == after.DestinationPort || (port != "CPU" && interfaceNumber(port) == 0) {
				return switches.MirrorSession{}, switches.ErrInvalidRequest
			}
			seen[port] = true
		}
	}
	if intent.Enabled != nil || intent.DestinationPort != nil || intent.RXSourcePorts != nil || intent.TXSourcePorts != nil {
		after.Enabled = after.DestinationPort != "" && len(after.RXSourcePorts)+len(after.TXSourcePorts) != 0
		if intent.Enabled != nil && !after.Enabled {
			return switches.MirrorSession{}, fmt.Errorf("%w: enable requires a mirror destination and source", switches.ErrConflict)
		}
	}
	return after, nil
}

func mirrorAffected(before, after switches.MirrorSession) ([]string, error) {
	var affected []string
	for _, port := range slices.Concat(before.RXSourcePorts, before.TXSourcePorts, after.RXSourcePorts, after.TXSourcePorts) {
		old, next := mirrorDirection(before, port), mirrorDirection(after, port)
		if old == next && before.Enabled == after.Enabled && before.DestinationPort == after.DestinationPort {
			continue
		}
		if index := interfaceNumber(port); index < 1 || index > physicalPorts {
			return nil, &switches.WriteUnavailableError{Reason: "field_unsupported", Message: "NETGEAR mirroring changes require standalone physical sources."}
		}
		affected = append(affected, port)
	}
	affected = append(affected, before.DestinationPort, after.DestinationPort)
	slices.Sort(affected)
	return slices.DeleteFunc(slices.Compact(affected), func(port string) bool { return port == "" }), nil
}

func mirrorDirection(session switches.MirrorSession, port string) string {
	switch rx, tx := slices.Contains(session.RXSourcePorts, port), slices.Contains(session.TXSourcePorts, port); {
	case rx && tx:
		return "Tx and Rx"
	case rx:
		return "Rx"
	case tx:
		return "Tx"
	default:
		return "None"
	}
}

func mirrorSteps(before, after switches.MirrorSession) []mirrorStep {
	current := before
	var steps []mirrorStep
	add := func(direction string, selected []string, global switches.MirrorSession) {
		current.Enabled, current.DestinationPort = global.Enabled, global.DestinationPort
		for _, port := range selected {
			current.RXSourcePorts = mirrorDirectionPorts(current.RXSourcePorts, port, direction == "Tx and Rx" || direction == "Rx")
			current.TXSourcePorts = mirrorDirectionPorts(current.TXSourcePorts, port, direction == "Tx and Rx" || direction == "Tx")
		}
		steps = append(steps, mirrorStep{after: current, ports: selected, direction: direction})
	}
	if after.DestinationPort != before.DestinationPort && mirrorDirection(before, after.DestinationPort) != "None" {
		add("None", []string{after.DestinationPort}, before)
	}
	if after.DestinationPort != before.DestinationPort && mirrorDirection(after, before.DestinationPort) != "None" {
		add("", nil, after)
	}
	// Clear source directions before resetting the global destination.
	global := after
	if after.DestinationPort == "" && before.DestinationPort != "" {
		global = before
	}
	ports := slices.Concat(before.RXSourcePorts, before.TXSourcePorts, after.RXSourcePorts, after.TXSourcePorts)
	slices.Sort(ports)
	ports = slices.Compact(ports)
	for _, direction := range []string{"None", "Tx and Rx", "Rx", "Tx"} {
		var selected []string
		for _, port := range ports {
			if mirrorDirection(after, port) == direction && mirrorDirection(current, port) != direction {
				selected = append(selected, port)
			}
		}
		if len(selected) > 0 {
			add(direction, selected, global)
		}
	}
	if current.Enabled != after.Enabled || current.DestinationPort != after.DestinationPort {
		add("", nil, after)
	}
	return steps
}

func mirrorDirectionPorts(ports []string, port string, include bool) []string {
	index := slices.Index(ports, port)
	if include && index < 0 {
		return append(slices.Clone(ports), port)
	}
	if !include && index >= 0 {
		return slices.Delete(slices.Clone(ports), index, index+1)
	}
	return ports
}

type mirrorGuard struct {
	switching writeState
	lags      []switches.LAG
}

func (d *device) readMirrorGuard(ctx context.Context, session switches.MirrorSession, affected []string, oldDest, newDest string) (mirrorGuard, error) {
	state, err := d.readWriteStateWithMirror(ctx, &session)
	if err != nil {
		return mirrorGuard{}, err
	}
	lags, err := d.liveLAGGroups(ctx)
	if err != nil {
		return mirrorGuard{}, err
	}
	management := state.vlans[state.vlanIndex(state.management)]
	for i, row := range state.status {
		// Port Configuration can label a source Mirrored and a destination
		// Probe. Only accept that side effect when it agrees with the
		// separately checked native mirror session.
		if row.kind == "Mirrored" && mirrorDirection(session, row.Port) != "None" ||
			row.kind == "Probe" && row.Port == session.DestinationPort {
			state.status[i].kind = "Normal"
		}
	}
	for _, port := range affected {
		index := interfaceNumber(port) - 1
		if err := state.checkPort(index); err != nil {
			return mirrorGuard{}, err
		}
		row := state.status[index]
		if *row.LinkUp && (port == oldDest || port == newDest || slices.Contains(management.Tagged, port) ||
			slices.Contains(management.Untagged, port)) {
			return mirrorGuard{}, fmt.Errorf("%w: NETGEAR mirror change would affect a live destination or management port %s", switches.ErrConflict, port)
		}
		for _, lag := range lags {
			if slices.Contains(lag.Members, port) || slices.Contains(lag.ActiveMembers, port) {
				return mirrorGuard{}, fmt.Errorf("%w: NETGEAR mirror port %s belongs to a LAG", switches.ErrConflict, port)
			}
		}
	}
	return mirrorGuard{switching: state, lags: lags}, nil
}

func (d *device) verifyMirrorState(ctx context.Context, expected switches.MirrorSession, guard mirrorGuard,
	affected []string, oldDest, newDest string) error {
	if err := d.checkQualifiedConfigurationIdentity(ctx); err != nil {
		return err
	}
	actual, err := d.PortMirroring(ctx)
	if err != nil {
		return err
	}
	if !actual[0].Equal(expected) {
		return fmt.Errorf("%w: NETGEAR mirror session changed", switches.ErrConflict)
	}
	state, err := d.readMirrorGuard(ctx, actual[0], affected, oldDest, newDest)
	if err != nil {
		return err
	}
	if !state.switching.sameConfig(guard.switching) || !reflect.DeepEqual(state.lags, guard.lags) {
		return fmt.Errorf("%w: NETGEAR mirror or protected port state changed", switches.ErrConflict)
	}
	return nil
}

func mirrorApplyValues(form *goquery.Selection, current switches.MirrorSession, step mirrorStep) (url.Values, error) {
	token, err := csrfToken(form)
	if err != nil {
		return nil, err
	}
	values, err := buildXUIValues(form, mirrorPath, token)
	if err != nil {
		return nil, err
	}
	beforeMode, beforeDestination := mirrorGlobals(current)
	for key, want := range map[string]string{
		"v_1_1_1": "1", "v_1_2_1": beforeMode, "v_1_3_1": beforeDestination, "v_2_1_1": "1",
		"v_2_3_1": "1", "v_2_1_2": "^Physical$", "v_5_2_1": "Apply",
	} {
		if got, ok := xuiInput(form, key); !ok || got != want {
			return nil, fmt.Errorf("%w: NETGEAR mirror Apply form differs from the running state", switches.ErrConflict)
		}
		values.Set(key, want)
	}
	values.Set("v_2_1_1_extn", "1")
	values.Set("v_2_3_1_extn", "1")
	values.Set("inputBox_interface_2_1_null", "")
	values.Set("inputBox_interface_2_3_null", "")
	mode, dest := mirrorGlobals(step.after)
	values["v_1_2_1"], values["v_1_3_1"] = []string{mode, mode}, []string{dest, dest}
	for _, port := range step.ports {
		if err := mirrorApplyRow(form, values, current, port, step.direction); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func mirrorApplyRow(form *goquery.Selection, values url.Values, current switches.MirrorSession, port, direction string) error {
	var selected *goquery.Selection
	var prefix string
	for _, row := range form.Find(`tr[id="2_2"]`).EachIter() {
		label, ok := tableField(row, "2_2_1")
		if !ok || label != port {
			continue
		}
		input := row.ChildrenFiltered(`[id="2_2_1"]`).Find("input[type=hidden]")
		name, _ := input.Attr("name")
		key, ok := strings.CutSuffix(name, "v_2_2_1")
		if selected != nil || !ok || !xuiRowPrefix.MatchString(key) {
			return fmt.Errorf("%w: invalid NETGEAR mirror row", switches.ErrConflict)
		}
		checkbox := row.Find(`input[type=checkbox][name="` + key + `gecb_2_2"]`)
		if checkbox.Length() != 1 || checkbox.Is("[disabled]") {
			return fmt.Errorf("%w: NETGEAR mirror source %s cannot be selected", switches.ErrConflict, port)
		}
		selected, prefix = row, key
	}
	if err := xuiRowValues(values, selected, prefix, "2_2", "1", "2"); err != nil {
		return err
	}
	key := prefix + "v_2_2_2"
	if values.Get(key) != mirrorDirection(current, port) {
		return fmt.Errorf("%w: NETGEAR mirror source %s changed", switches.ErrConflict, port)
	}
	values.Set(key, direction)
	return nil
}

func mirrorGlobals(session switches.MirrorSession) (mode, destination string) {
	mode, destination = "Disable", session.DestinationPort
	if session.Enabled {
		mode = "Enable"
	}
	if destination == "" {
		destination = "None"
	}
	return mode, destination
}

func mirrorApplyError(attempted int, err error) error {
	if attempted == 0 {
		return err
	}
	return fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
}
