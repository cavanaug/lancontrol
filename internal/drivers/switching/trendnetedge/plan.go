package trendnetedge

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// The browser limits VLAN names to ten characters and restricts punctuation.
var vlanName = regexp.MustCompile("^[A-Za-z0-9~`!@#$%^&*.{}() _+=\\[\\]-]{0,10}$")

func (d *device) planVLAN(state writeState, action string, intent switches.VLANIntent) (writePlan, error) {
	if !validVID(intent.ID) {
		return writePlan{}, switches.ErrInvalidRequest
	}
	current := state.vlans[intent.ID]
	if err := intent.CheckBaseline(current.resource()); err != nil {
		return writePlan{}, err
	}
	p := writePlan{after: state}
	if current.id != 0 {
		p.result.Before = current.resource()
	}
	var next nativeVLAN
	switch action {
	case "create", "update":
		if action == "create" && current.id != 0 {
			return writePlan{}, fmt.Errorf("%w: EdgeSmart VLAN already exists", switches.ErrConflict)
		}
		if action == "update" && current.id == 0 {
			return writePlan{}, switches.ErrNotFound
		}
		next = current
		if current.id == 0 {
			if intent.Name == nil {
				return writePlan{}, switches.ErrInvalidRequest
			}
			if len(state.vlans) == d.maxVLANs {
				return writePlan{}, fmt.Errorf("%w: EdgeSmart VLAN table is full", switches.ErrConflict)
			}
			next = nativeVLAN{id: intent.ID, members: strings.Repeat("0", d.ports)}
		}
		if intent.Name != nil {
			next.name = *intent.Name
		}
		if !vlanName.MatchString(next.name) {
			return writePlan{}, fmt.Errorf("%w: invalid EdgeSmart VLAN name", switches.ErrInvalidRequest)
		}
		members, err := d.vlanMembers(next.members, intent.Tagged, intent.Untagged)
		if err != nil {
			return writePlan{}, err
		}
		next.members = members
		p.result.After = next.resource()
		p.path = "/cgi/q_vlan_add_edit.cgi"
		p.form = url.Values{"VID": {strconv.Itoa(intent.ID)}, "VName": {next.name}, "mem": {next.members}}
	case "delete":
		p.path = "/cgi/q_vlan_del.cgi"
		p.form = url.Values{"tag_id": {strconv.Itoa(intent.ID)}}
	default:
		return writePlan{}, switches.ErrInvalidRequest
	}
	if next == current {
		return p, nil
	}
	if intent.ID == 1 || intent.ID == state.management {
		return writePlan{}, fmt.Errorf("%w: EdgeSmart VLAN %d is protected", switches.ErrConflict, intent.ID)
	}
	p.after.vlans = maps.Clone(state.vlans)
	if next.id == 0 {
		delete(p.after.vlans, intent.ID)
	} else {
		p.after.vlans[intent.ID] = next
	}
	for index, pvid := range state.pvids {
		if !p.after.validPVID(index, pvid) {
			return writePlan{}, fmt.Errorf("%w: VLAN change would disrupt PVID %d on port %d", switches.ErrConflict, pvid, index+1)
		}
		// The stock CGI replaces a whole VLAN row, including unchanged
		// members. Check every port that could be programmed by the CGI.
		if member(current, index) || member(next, index) {
			p.ports = append(p.ports, index)
		}
		if next.id != 0 && next.members[index] == 'U' && !state.asymmetric {
			for id, other := range state.vlans {
				if id != intent.ID && other.members[index] == 'U' {
					return writePlan{}, fmt.Errorf("%w: EdgeSmart port %d is already untagged on VLAN %d", switches.ErrConflict, index+1, id)
				}
			}
		}
	}
	if err := state.checkPortTrunks(p.ports); err != nil {
		return writePlan{}, err
	}
	p.result.Changed = true
	return p, nil
}

func member(vlan nativeVLAN, index int) bool {
	return vlan.id != 0 && vlan.members[index] != '0'
}

func (d *device) vlanMembers(previous string, tagged, untagged *[]string) (string, error) {
	members := []byte(previous)
	groups := []struct {
		ports *[]string
		mode  byte
	}{{tagged, 'T'}, {untagged, 'U'}}
	for _, list := range groups {
		if list.ports == nil {
			continue
		}
		for i, mode := range members {
			if mode == list.mode {
				members[i] = '0'
			}
		}
	}
	for _, list := range groups {
		if list.ports == nil {
			continue
		}
		for _, label := range *list.ports {
			index := d.portIndex(label)
			if index < 0 || members[index] != '0' {
				return "", fmt.Errorf("%w: invalid, duplicate or overlapping EdgeSmart VLAN port %q", switches.ErrInvalidRequest, label)
			}
			members[index] = list.mode
		}
	}
	return string(members), nil
}

func (d *device) portIndex(label string) int {
	number, err := strconv.Atoi(label)
	if err != nil || number < 1 || number > d.ports || strconv.Itoa(number) != label {
		return -1
	}
	return number - 1
}

func (s writeState) managedInterface(index int) switches.Interface {
	return switches.InterfaceFromPort(switches.PortVLAN{Port: strconv.Itoa(index + 1), PVID: s.pvids[index]}, s.ports[index].status(index))
}

func (d *device) planInterface(state writeState, intent switches.InterfaceIntent) (writePlan, error) {
	index := d.portIndex(intent.Port)
	if index < 0 {
		return writePlan{}, switches.ErrNotFound
	}
	if intent.Description != nil || intent.Admission != nil {
		return writePlan{}, fmt.Errorf("%w: EdgeSmart exposes PVID and administrative state", switches.ErrUnsupported)
	}
	port := state.ports[index]
	current := state.pvids[index]
	if err := intent.CheckBaseline(switches.PortVLAN{Port: intent.Port, PVID: current}); err != nil {
		return writePlan{}, err
	}
	before := state.managedInterface(index)
	p := writePlan{after: state, ports: []int{index}, result: switches.Result{Before: before, After: before}}
	pvidChange := intent.PVID != nil && *intent.PVID != current
	adminChange := intent.Enabled != nil && *intent.Enabled != (port.admin == 1)
	if !pvidChange && !adminChange {
		return p, nil
	}
	if pvidChange && adminChange {
		return writePlan{}, fmt.Errorf("%w: change the EdgeSmart PVID and administrative state separately", switches.ErrUnsupported)
	}
	if !state.managementOn || state.management == 0 ||
		member(state.vlans[state.management], index) || current == state.management {
		return writePlan{}, fmt.Errorf("%w: EdgeSmart port %d may carry management traffic", switches.ErrConflict, index+1)
	}
	if err := state.checkPortTrunks(p.ports); err != nil {
		return writePlan{}, err
	}
	if pvidChange {
		if !validVID(*intent.PVID) {
			return writePlan{}, switches.ErrInvalidRequest
		}
		if !state.validPVID(index, *intent.PVID) {
			return writePlan{}, fmt.Errorf("%w: EdgeSmart port %d is not a member of VLAN %d", switches.ErrConflict, index+1, *intent.PVID)
		}
		p.after.pvids = slices.Clone(state.pvids)
		p.after.pvids[index] = *intent.PVID
		values := make([]string, len(p.after.pvids))
		for i, vid := range p.after.pvids {
			values[i] = strconv.Itoa(vid)
		}
		p.path = "/cgi/q_vlan_set_pvid.cgi"
		p.form = url.Values{"Pvid": values}
	} else {
		admin := 0
		if *intent.Enabled {
			admin = 1
		} else if !hasOtherEnabledPort(state.ports, index) {
			return writePlan{}, fmt.Errorf("%w: cannot disable the final enabled EdgeSmart port", switches.ErrConflict)
		}
		p.after.ports = slices.Clone(state.ports)
		p.after.ports[index].admin = admin
		value := strconv.Itoa(index) // CGI indices are zero-based.
		p.path = "/cgi/set_port.cgi"
		p.form = url.Values{
			"port_f": {value}, "port_t": {value}, "stats": {strconv.Itoa(admin)},
			"speed": {strconv.Itoa(port.mode)}, "flow": {strconv.Itoa(port.flow)}, "desc": {" "},
		}
	}
	p.result.After = p.after.managedInterface(index)
	p.result.Changed = true
	return p, nil
}

func hasOtherEnabledPort(ports []nativePort, excluded int) bool {
	for index, port := range ports {
		if index != excluded && port.admin == 1 {
			return true
		}
	}
	return false
}
