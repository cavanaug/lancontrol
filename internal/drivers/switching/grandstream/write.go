package grandstream

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) checkWriteIdentity(ctx context.Context) error {
	info, err := d.readSysInfo(ctx)
	if err != nil {
		return err
	}
	if info.Hardware != d.profile.hardware || info.Firmware != d.profile.firmware ||
		(d.mac != "" && normalizeMAC(info.MAC) != d.mac) {
		return fmt.Errorf("%w: Grandstream device identity changed", switches.ErrConflict)
	}
	return nil
}

type writeState struct {
	dot1Q    bool
	adminVID int
	vlans    map[int]nativeVLANRow
	pvids    []nativePVIDRow
	ports    []nativePortRow
	lags     []switches.LAG
}

func (d *device) readWriteState(ctx context.Context) (writeState, error) {
	ctx = readsnapshot.Bypass(ctx)
	table, err := d.readVLANTable(ctx)
	if err != nil {
		return writeState{}, err
	}
	var admin struct {
		AdminVid int `json:"adminVid"`
	}
	if err := d.getJSON(ctx, "get_admin_vlan", nil, &admin); err != nil {
		return writeState{}, err
	}
	if !validVLAN(admin.AdminVid) {
		return writeState{}, errors.New("Grandstream management VLAN is invalid")
	}
	pvids, err := d.readPVIDs(ctx)
	if err != nil {
		return writeState{}, err
	}
	ports, err := d.readPorts(ctx)
	if err != nil {
		return writeState{}, err
	}
	lags, err := d.LinkAggregation(ctx)
	if err != nil {
		return writeState{}, err
	}
	vlans := make(map[int]nativeVLANRow, len(table.rows))
	for _, row := range table.rows {
		vlans[row.VID] = row
	}
	return writeState{
		dot1Q:    table.dot1QEnabled,
		adminVID: admin.AdminVid,
		vlans:    vlans,
		pvids:    pvids,
		ports:    ports,
		lags:     lags,
	}, nil
}

func (s writeState) portInLAG(port string) bool {
	for _, lag := range s.lags {
		if slices.Contains(lag.Members, port) || slices.Contains(lag.ActiveMembers, port) {
			return true
		}
	}
	return false
}

func (s writeState) soleActiveLink(pid int) bool {
	upCount := 0
	targetUp := false
	for _, row := range s.ports {
		if row.Enable != nil && *row.Enable == 1 && row.Link != nil && *row.Link == 1 {
			upCount++
			if row.PID == pid {
				targetUp = true
			}
		}
	}
	return targetUp && upCount == 1
}

func (d *device) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	if d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	switch request.Resource {
	case "vlan_mode":
		if err := request.VLANMode.Validate(request.Action); err != nil {
			return switches.Result{}, err
		}
		return d.mutateVLANMode(ctx, request.VLANMode.Mode == "802.1q", apply)
	case "vlan":
		if request.VLAN == nil {
			return switches.Result{}, switches.ErrInvalidRequest
		}
		return d.mutateVLAN(ctx, request.Action, *request.VLAN, apply)
	case "interface":
		if request.Action != "update" || request.Interface == nil {
			return switches.Result{}, switches.ErrInvalidRequest
		}
		return d.mutateInterface(ctx, *request.Interface, apply)
	default:
		return switches.Result{}, switches.ErrUnsupported
	}
}

func (d *device) vlanModeValue(s writeState) switches.VLANMode {
	mode := "none"
	if s.dot1Q {
		mode = "802.1q"
	}
	var vlan1 []string
	if row, ok := s.vlans[1]; ok {
		untagged, _ := d.profile.decodePortMap(row.UntagMap)
		tagged, _ := d.profile.decodePortMap(row.TagMap)
		vlan1 = append(untagged, tagged...)
	}
	if vlan1 == nil {
		vlan1 = []string{}
	}
	pvids := make(map[string]int, len(s.pvids))
	for _, row := range s.pvids {
		pvids[strconv.Itoa(row.ID)] = row.PVID
	}
	return switches.VLANMode{Mode: mode, VLAN1Members: vlan1, PVIDs: pvids}
}

func (d *device) mutateVLANMode(ctx context.Context, enable bool, apply bool) (switches.Result, error) {
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	beforeMode := d.vlanModeValue(before)
	if before.dot1Q == enable {
		return switches.Result{Changed: false, Before: beforeMode, After: beforeMode}, nil
	}
	afterMode := beforeMode
	if enable {
		afterMode.Mode = "802.1q"
	} else {
		afterMode.Mode = "none"
		afterMode.VLAN1Members = []string{}
	}
	if !apply {
		return switches.Result{Changed: true, Before: beforeMode, After: afterMode}, nil
	}
	en := 0
	if enable {
		en = 1
	}
	sendErr := d.postJSON(ctx, "enable_vlan", map[string]int{"enable": en, "type": 2}, nil, true)
	actual, readErr := d.readWriteState(ctx)
	if sendErr != nil || readErr != nil || actual.dot1Q != enable {
		return switches.Result{}, fmt.Errorf("%w: could not verify Grandstream 802.1Q mode change", switches.ErrApplyUncertain)
	}
	return switches.Result{Changed: true, Before: beforeMode, After: d.vlanModeValue(actual)}, nil
}

func (d *device) rowToVLAN(row nativeVLANRow) (switches.VLAN, error) {
	tagged, err := d.profile.decodePortMap(row.TagMap)
	if err != nil {
		return switches.VLAN{}, err
	}
	untagged, err := d.profile.decodePortMap(row.UntagMap)
	if err != nil {
		return switches.VLAN{}, err
	}
	return switches.VLAN{ID: row.VID, Name: row.Descr, Tagged: tagged, Untagged: untagged}, nil
}

func (d *device) mutateVLAN(ctx context.Context, action string, intent switches.VLANIntent, apply bool) (switches.Result, error) {
	if !validVLAN(intent.ID) {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !before.dot1Q {
		return switches.Result{}, fmt.Errorf("%w: enable 802.1Q on the Grandstream switch before changing VLANs", switches.ErrConflict)
	}
	existingRow, exists := before.vlans[intent.ID]
	var current switches.VLAN
	if exists {
		current, err = d.rowToVLAN(existingRow)
		if err != nil {
			return switches.Result{}, err
		}
	}
	if err := intent.CheckBaseline(current); err != nil {
		return switches.Result{}, err
	}

	switch action {
	case "delete":
		if !exists {
			return switches.Result{Changed: false, Before: nil, After: nil}, nil
		}
		if intent.ID == 1 || intent.ID == before.adminVID {
			return switches.Result{}, &switches.ConflictError{
				Reason:  switches.ConflictProtectedVLAN,
				Message: fmt.Sprintf("cannot delete protected VLAN %d", intent.ID),
				VLAN:    intent.ID,
			}
		}
		for _, p := range before.pvids {
			if p.PVID == intent.ID {
				return switches.Result{}, &switches.ConflictError{
					Reason:  switches.ConflictVLANInUseAsPVID,
					Message: fmt.Sprintf("VLAN %d is in use as PVID on port %d", intent.ID, p.ID),
					Port:    strconv.Itoa(p.ID),
					VLAN:    intent.ID,
				}
			}
		}
		if !apply {
			return switches.Result{Changed: true, Before: current, After: nil}, nil
		}
		payload := map[string]any{
			"list": []map[string]any{{
				"id":       existingRow.ID,
				"vid":      existingRow.VID,
				"tagMap":   existingRow.TagMap,
				"untagMap": existingRow.UntagMap,
			}},
		}
		sendErr := d.postJSON(ctx, "del_8021q_vlan", payload, nil, true)
		actual, readErr := d.readWriteState(ctx)
		if _, stillThere := actual.vlans[intent.ID]; sendErr != nil || readErr != nil || stillThere {
			return switches.Result{}, fmt.Errorf("%w: could not verify Grandstream VLAN %d deletion", switches.ErrApplyUncertain, intent.ID)
		}
		return switches.Result{Changed: true, Before: current, After: nil}, nil

	case "create", "update":
		if action == "create" {
			if exists || len(before.vlans) >= maxVLANs {
				return switches.Result{}, fmt.Errorf("%w: Grandstream VLAN %d already exists or table is full", switches.ErrConflict, intent.ID)
			}
			if intent.Name == nil {
				return switches.Result{}, switches.ErrInvalidRequest
			}
		} else if !exists {
			return switches.Result{}, switches.ErrNotFound
		}

		desired := current
		desired.ID = intent.ID
		if desired.Tagged == nil {
			desired.Tagged = []string{}
		}
		if desired.Untagged == nil {
			desired.Untagged = []string{}
		}
		if intent.Name != nil {
			name := strings.TrimSpace(*intent.Name)
			if len(name) > 32 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
				return switches.Result{}, fmt.Errorf("%w: Grandstream VLAN description must be 0-32 printable characters", switches.ErrInvalidRequest)
			}
			desired.Name = name
		}
		if intent.Tagged != nil {
			desired.Tagged = slices.Clone(*intent.Tagged)
		}
		if intent.Untagged != nil {
			desired.Untagged = slices.Clone(*intent.Untagged)
		}
		tagHex, err := d.profile.encodePortMap(desired.Tagged)
		if err != nil {
			return switches.Result{}, err
		}
		untagHex, err := d.profile.encodePortMap(desired.Untagged)
		if err != nil {
			return switches.Result{}, err
		}
		// Normalize order via decodePortMap.
		desired.Tagged, _ = d.profile.decodePortMap(tagHex)
		desired.Untagged, _ = d.profile.decodePortMap(untagHex)
		for _, port := range desired.Tagged {
			if slices.Contains(desired.Untagged, port) {
				return switches.Result{}, fmt.Errorf("%w: port %s cannot be both tagged and untagged in VLAN %d", switches.ErrInvalidRequest, port, intent.ID)
			}
		}
		if len(desired.Tagged) == 0 && len(desired.Untagged) == 0 {
			return switches.Result{}, &switches.InvalidRequestError{
				Reason:  switches.InvalidVLANMemberRequired,
				Message: "Grandstream 802.1Q VLANs require at least one tagged or untagged member port.",
			}
		}
		if intent.ID == 1 && len(desired.Tagged) == d.profile.portCount {
			return switches.Result{}, fmt.Errorf("%w: Grandstream VLAN 1 cannot tag all ports", switches.ErrConflict)
		}
		// Ensure no port loses untagged membership in its current PVID VLAN.
		for _, p := range before.pvids {
			port := strconv.Itoa(p.ID)
			if p.PVID == intent.ID && !slices.Contains(desired.Untagged, port) && slices.Contains(current.Untagged, port) {
				return switches.Result{}, &switches.ConflictError{
					Reason:  switches.ConflictPVIDMembership,
					Message: fmt.Sprintf("port %s uses VLAN %d as PVID and must remain untagged", port, intent.ID),
					Port:    port,
					VLAN:    intent.ID,
				}
			}
		}
		// Reject editing VLAN membership of LAG member ports through physical VLAN intent.
		for _, port := range changedPorts(current.Tagged, desired.Tagged, current.Untagged, desired.Untagged) {
			if before.portInLAG(port) {
				return switches.Result{}, &switches.ConflictError{
					Reason:  switches.ConflictProtectedPort,
					Message: fmt.Sprintf("port %s belongs to a LAG", port),
					Port:    port,
				}
			}
		}

		var beforeVal any
		if exists {
			beforeVal = current
			if desired.Name == current.Name && slices.Equal(desired.Tagged, current.Tagged) && slices.Equal(desired.Untagged, current.Untagged) {
				return switches.Result{Changed: false, Before: current, After: current}, nil
			}
		}
		if !apply {
			return switches.Result{Changed: true, Before: beforeVal, After: desired}, nil
		}

		slotID := existingRow.ID
		cmd := "edit_8021q_vlan"
		if action == "create" {
			cmd = "add_8021q_vlan"
			used := make(map[int]bool, len(before.vlans))
			for _, r := range before.vlans {
				used[r.ID] = true
			}
			slotID = 2
			for used[slotID] {
				slotID++
			}
		}
		payload := map[string]any{
			"id":       slotID,
			"vid":      desired.ID,
			"descr":    desired.Name,
			"tagMap":   tagHex,
			"untagMap": untagHex,
		}
		sendErr := d.postJSON(ctx, cmd, payload, nil, true)
		actual, readErr := d.readWriteState(ctx)
		if sendErr != nil || readErr != nil {
			return switches.Result{}, fmt.Errorf("%w: could not verify Grandstream VLAN %d change", switches.ErrApplyUncertain, desired.ID)
		}
		gotRow, ok := actual.vlans[desired.ID]
		if !ok {
			return switches.Result{}, fmt.Errorf("%w: Grandstream VLAN %d missing after write", switches.ErrApplyUncertain, desired.ID)
		}
		got, err := d.rowToVLAN(gotRow)
		if err != nil || got.Name != desired.Name || !slices.Equal(got.Tagged, desired.Tagged) || !slices.Equal(got.Untagged, desired.Untagged) {
			return switches.Result{}, fmt.Errorf("%w: Grandstream VLAN %d readback did not match intent", switches.ErrApplyUncertain, desired.ID)
		}
		return switches.Result{Changed: true, Before: beforeVal, After: got}, nil

	default:
		return switches.Result{}, switches.ErrInvalidRequest
	}
}

func changedPorts(oldT, newT, oldU, newU []string) []string {
	var out []string
	check := func(a, b []string) {
		for _, p := range a {
			if !slices.Contains(b, p) && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
		for _, p := range b {
			if !slices.Contains(a, p) && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	check(oldT, newT)
	check(oldU, newU)
	return out
}

func (d *device) interfaceValue(s writeState, pid int) switches.Interface {
	pvidRow := s.pvids[pid-1]
	portRow := s.ports[pid-1]
	enabled := portRow.Enable != nil && *portRow.Enable == 1
	linkUp := enabled && portRow.Link != nil && *portRow.Link == 1
	descr := portRow.Descr
	pvid := pvidRow.PVID
	return switches.Interface{
		Port:        strconv.Itoa(pid),
		PVID:        &pvid,
		Description: &descr,
		Enabled:     &enabled,
		LinkUp:      &linkUp,
	}
}

func (d *device) mutateInterface(ctx context.Context, intent switches.InterfaceIntent, apply bool) (switches.Result, error) {
	if intent.Admission != nil || intent.Isolated != nil {
		return switches.Result{}, switches.ErrUnsupported
	}
	if intent.PVID == nil && intent.Description == nil && intent.Enabled == nil {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	pid, ok := d.profile.parsePortID(intent.Port)
	if !ok {
		return switches.Result{}, switches.ErrNotFound
	}
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	currentPortVLAN := switches.PortVLAN{Port: intent.Port, PVID: before.pvids[pid-1].PVID}
	if err := intent.CheckBaseline(currentPortVLAN); err != nil {
		return switches.Result{}, err
	}
	if intent.ExpectedDescription != nil && before.ports[pid-1].Descr != *intent.ExpectedDescription {
		return switches.Result{}, fmt.Errorf("%w: staged port %s description changed", switches.ErrConflict, intent.Port)
	}
	if before.portInLAG(intent.Port) {
		return switches.Result{}, &switches.ConflictError{
			Reason:  switches.ConflictProtectedPort,
			Message: fmt.Sprintf("port %s belongs to a LAG", intent.Port),
			Port:    intent.Port,
		}
	}

	beforeVal := d.interfaceValue(before, pid)
	desired := beforeVal
	portRow := before.ports[pid-1]
	pvidRow := before.pvids[pid-1]
	portChanged := false
	pvidChanged := false

	if intent.Description != nil {
		descr := strings.TrimSpace(*intent.Description)
		if len(descr) > 32 || strings.IndexFunc(descr, unicode.IsControl) >= 0 {
			return switches.Result{}, fmt.Errorf("%w: Grandstream port description must be 0-32 printable characters", switches.ErrInvalidRequest)
		}
		if descr != portRow.Descr {
			portRow.Descr = descr
			desired.Description = &descr
			portChanged = true
		}
	}
	if intent.Enabled != nil {
		curEn := *portRow.Enable == 1
		if *intent.Enabled != curEn {
			if !*intent.Enabled && before.soleActiveLink(pid) {
				return switches.Result{}, &switches.ConflictError{
					Reason:  switches.ConflictProtectedPort,
					Message: fmt.Sprintf("refusing to disable port %s because it is the sole active link", intent.Port),
					Port:    intent.Port,
				}
			}
			en := 0
			if *intent.Enabled {
				en = 1
			}
			portRow.Enable = &en
			wantEn := *intent.Enabled
			desired.Enabled = &wantEn
			if !wantEn {
				down := false
				desired.LinkUp = &down
			}
			portChanged = true
		}
	}
	if intent.PVID != nil {
		if !validVLAN(*intent.PVID) {
			return switches.Result{}, switches.ErrInvalidRequest
		}
		if *intent.PVID != pvidRow.PVID {
			if !before.dot1Q {
				return switches.Result{}, fmt.Errorf("%w: enable 802.1Q on the Grandstream switch before changing PVID", switches.ErrConflict)
			}
			row, exists := before.vlans[*intent.PVID]
			if !exists {
				return switches.Result{}, &switches.ConflictError{
					Reason:  switches.ConflictPVIDMembership,
					Message: fmt.Sprintf("VLAN %d does not exist", *intent.PVID),
					Port:    intent.Port,
					VLAN:    *intent.PVID,
				}
			}
			untagged, err := d.profile.decodePortMap(row.UntagMap)
			if err != nil || !slices.Contains(untagged, intent.Port) {
				return switches.Result{}, &switches.ConflictError{
					Reason:  switches.ConflictPVIDMembership,
					Message: fmt.Sprintf("port %s must be an untagged member of VLAN %d before setting PVID", intent.Port, *intent.PVID),
					Port:    intent.Port,
					VLAN:    *intent.PVID,
				}
			}
			pvidRow.PVID = *intent.PVID
			wantPVID := *intent.PVID
			desired.PVID = &wantPVID
			pvidChanged = true
		}
	}

	if !portChanged && !pvidChanged {
		return switches.Result{Changed: false, Before: beforeVal, After: beforeVal}, nil
	}
	if !apply {
		return switches.Result{Changed: true, Before: beforeVal, After: desired}, nil
	}

	portHex, _ := d.profile.encodePortMap([]string{intent.Port})
	attempted := false
	if portChanged {
		attempted = true
		payload := map[string]any{
			"portMap": portHex,
			"descr":   portRow.Descr,
			"enable":  *portRow.Enable,
			"ANEn":    *portRow.ANEn,
			"speed":   portRow.Speed,
			"duplex":  portRow.Duplex,
			"flowCtl": portRow.FlowCtl,
		}
		if err := d.postJSON(ctx, "set_port", payload, nil, true); err != nil {
			return switches.Result{}, fmt.Errorf("%w: Grandstream set_port failed for port %s", switches.ErrApplyUncertain, intent.Port)
		}
	}
	if pvidChanged {
		attempted = true
		payload := map[string]any{
			"portMap":      portHex,
			"pvid":         pvidRow.PVID,
			"ingressCheck": pvidRow.IngressCheck,
		}
		if err := d.postJSON(ctx, "edit_8021q_pvid", payload, nil, true); err != nil {
			return switches.Result{}, fmt.Errorf("%w: Grandstream edit_8021q_pvid failed for port %s", switches.ErrApplyUncertain, intent.Port)
		}
	}
	if !attempted {
		return switches.Result{Changed: false, Before: beforeVal, After: beforeVal}, nil
	}
	actual, readErr := d.readWriteState(ctx)
	if readErr != nil {
		return switches.Result{}, fmt.Errorf("%w: could not verify Grandstream port %s after write", switches.ErrApplyUncertain, intent.Port)
	}
	got := d.interfaceValue(actual, pid)
	if *got.PVID != *desired.PVID || *got.Description != *desired.Description || *got.Enabled != *desired.Enabled {
		return switches.Result{}, fmt.Errorf("%w: Grandstream port %s readback did not match intent", switches.ErrApplyUncertain, intent.Port)
	}
	return switches.Result{Changed: true, Before: beforeVal, After: got}, nil
}

func (d *device) WritableSystemSettings() switches.SystemSetting {
	return switches.SystemName | switches.SystemLocation | switches.SystemContact
}

func (d *device) MutateSystemSettings(ctx context.Context, intent switches.SystemSettingsIntent, apply bool) (switches.Result, error) {
	if d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	info, err := d.readSysInfo(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	beforeName, beforeLoc, beforeContact := info.DevName, info.SysLocation, info.SysContact
	before := switches.SystemSettings{Name: &beforeName, Location: &beforeLoc, Contact: &beforeContact}
	if intent.Expected != nil {
		if (intent.Expected.Name != nil && *intent.Expected.Name != beforeName) ||
			(intent.Expected.Location != nil && *intent.Expected.Location != beforeLoc) ||
			(intent.Expected.Contact != nil && *intent.Expected.Contact != beforeContact) {
			return switches.Result{}, fmt.Errorf("%w: Grandstream system settings changed", switches.ErrConflict)
		}
	}
	after := intent.Overlay(before)
	afterName := strings.TrimSpace(*after.Name)
	afterLoc := strings.TrimSpace(*after.Location)
	afterContact := strings.TrimSpace(*after.Contact)
	if len(afterName) < 1 || len(afterName) > 32 || len(afterLoc) > 32 || len(afterContact) > 32 {
		return switches.Result{}, fmt.Errorf("%w: Grandstream system name must be 1-32 chars and location/contact 0-32 chars", switches.ErrInvalidRequest)
	}
	after = switches.SystemSettings{Name: &afterName, Location: &afterLoc, Contact: &afterContact}
	changed := afterName != beforeName || afterLoc != beforeLoc || afterContact != beforeContact
	if !changed || !apply {
		return switches.Result{Changed: changed, Before: before, After: after}, nil
	}
	payload := map[string]string{
		"devName":     afterName,
		"sysLocation": afterLoc,
		"sysContact":  afterContact,
	}
	sendErr := d.postJSON(ctx, "set_sysinfo", payload, nil, true)
	got, readErr := d.readSysInfo(ctx)
	if sendErr != nil || readErr != nil ||
		got.DevName != afterName || got.SysLocation != afterLoc || got.SysContact != afterContact {
		return switches.Result{}, fmt.Errorf("%w: could not verify Grandstream system settings change", switches.ErrApplyUncertain)
	}
	gotName, gotLoc, gotContact := got.DevName, got.SysLocation, got.SysContact
	return switches.Result{
		Changed: true,
		Before:  before,
		After:   switches.SystemSettings{Name: &gotName, Location: &gotLoc, Contact: &gotContact},
	}, nil
}

func (d *device) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	ctx = readsnapshot.Bypass(ctx)
	if d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.DestinationIngress != nil && *intent.DestinationIngress {
		return switches.Result{}, switches.ErrUnsupported
	}
	if intent.ID != 1 {
		return switches.Result{}, switches.ErrNotFound
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	sessions, err := d.PortMirroring(ctx)
	if err != nil || len(sessions) == 0 {
		return switches.Result{}, fmt.Errorf("read Grandstream mirror session: %w", err)
	}
	before := sessions[0]
	if intent.Expected != nil && !before.Equal(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: Grandstream mirror session changed", switches.ErrConflict)
	}
	lags, err := d.LinkAggregation(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	desired := before
	if intent.Enabled != nil && !*intent.Enabled {
		desired = switches.MirrorSession{ID: 1, RXSourcePorts: []string{}, TXSourcePorts: []string{}}
	} else {
		if intent.DestinationPort != nil {
			desired.DestinationPort = *intent.DestinationPort
		}
		if intent.RXSourcePorts != nil {
			desired.RXSourcePorts = slices.Clone(*intent.RXSourcePorts)
		}
		if intent.TXSourcePorts != nil {
			desired.TXSourcePorts = slices.Clone(*intent.TXSourcePorts)
		}
		if desired.RXSourcePorts == nil {
			desired.RXSourcePorts = []string{}
		}
		if desired.TXSourcePorts == nil {
			desired.TXSourcePorts = []string{}
		}
		desired.Enabled = desired.DestinationPort != "" && (len(desired.RXSourcePorts) > 0 || len(desired.TXSourcePorts) > 0)
		if desired.Enabled {
			if _, ok := d.profile.parsePortID(desired.DestinationPort); !ok {
				return switches.Result{}, switches.ErrInvalidRequest
			}
			for _, lag := range lags {
				if slices.Contains(lag.Members, desired.DestinationPort) {
					return switches.Result{}, fmt.Errorf("%w: mirror destination port %s belongs to a LAG", switches.ErrConflict, desired.DestinationPort)
				}
			}
			rxHex, err := d.profile.encodePortMap(desired.RXSourcePorts)
			if err != nil {
				return switches.Result{}, err
			}
			txHex, err := d.profile.encodePortMap(desired.TXSourcePorts)
			if err != nil {
				return switches.Result{}, err
			}
			desired.RXSourcePorts, _ = d.profile.decodePortMap(rxHex)
			desired.TXSourcePorts, _ = d.profile.decodePortMap(txHex)
			if slices.Contains(desired.RXSourcePorts, desired.DestinationPort) || slices.Contains(desired.TXSourcePorts, desired.DestinationPort) {
				return switches.Result{}, fmt.Errorf("%w: mirror destination port %s cannot also be a source port", switches.ErrInvalidRequest, desired.DestinationPort)
			}
		} else {
			desired = switches.MirrorSession{ID: 1, RXSourcePorts: []string{}, TXSourcePorts: []string{}}
		}
	}
	if before.Equal(desired) {
		return switches.Result{Changed: false, Before: before, After: before}, nil
	}
	if !apply {
		return switches.Result{Changed: true, Before: before, After: desired}, nil
	}
	var sendErr error
	if !desired.Enabled {
		sendErr = d.postJSON(ctx, "reset_mirror_list", map[string]int{"session": 1}, nil, true)
	} else {
		destPID, _ := d.profile.parsePortID(desired.DestinationPort)
		rxHex, _ := d.profile.encodePortMap(desired.RXSourcePorts)
		txHex, _ := d.profile.encodePortMap(desired.TXSourcePorts)
		sendErr = d.postJSON(ctx, "edit_mirror_list", map[string]any{
			"session":   1,
			"obPort":    destPID,
			"inPortMap": rxHex,
			"ePortMap":  txHex,
		}, nil, true)
	}
	actual, readErr := d.PortMirroring(ctx)
	if sendErr != nil || readErr != nil || len(actual) == 0 || !actual[0].Equal(desired) {
		return switches.Result{}, fmt.Errorf("%w: could not verify Grandstream mirror session change", switches.ErrApplyUncertain)
	}
	return switches.Result{Changed: true, Before: before, After: actual[0]}, nil
}

func (d *device) MutateLoopDetection(ctx context.Context, intent switches.LoopDetectionIntent, apply bool) (switches.Result, error) {
	if d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.ValidateEnabled(); err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	before, err := d.LoopDetectionConfig(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && before != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: Grandstream loop detection configuration changed", switches.ErrConflict)
	}
	after := switches.LoopDetectionConfig{Enabled: *intent.Enabled}
	if before == after || !apply {
		return switches.Result{Changed: before != after, Before: before, After: after}, nil
	}
	en := 0
	if after.Enabled {
		en = 1
	}
	sendErr := d.postJSON(ctx, "set_port_loop", map[string]int{"loopEn": en}, nil, true)
	actual, readErr := d.LoopDetectionConfig(ctx)
	if sendErr != nil || readErr != nil || actual != after {
		return switches.Result{}, fmt.Errorf("%w: could not verify Grandstream loop detection change", switches.ErrApplyUncertain)
	}
	return switches.Result{Changed: true, Before: before, After: actual}, nil
}

// Keep url import used if needed in future helpers; ensure unused imports stay zero.
var _ = url.Values(nil)
