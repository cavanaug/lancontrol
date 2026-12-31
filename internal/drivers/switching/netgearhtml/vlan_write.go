package netgearhtml

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const maxVLANs = 256

var vlanName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ]{0,31}$`)

func (d *device) mutateVLAN(ctx context.Context, action string, intent switches.VLANIntent, apply bool) (switches.Result, error) {
	before, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	id := intent.ID
	index := before.vlanIndex(id)
	var current switches.VLAN
	if index >= 0 {
		current = before.vlans[index]
	}
	if err := intent.CheckBaseline(current); err != nil {
		return switches.Result{}, err
	}
	old := current
	if index < 0 {
		old = switches.VLAN{ID: id, Tagged: []string{}, Untagged: []string{}}
	}
	result := switches.Result{}
	if index >= 0 {
		result.Before = old
	}
	if action == "delete" && (intent.Name != nil || intent.Tagged != nil || intent.Untagged != nil) {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	after := before
	after.vlans = slices.Clone(before.vlans)
	desired := old
	var affected []int
	var membershipChanged bool
	switch action {
	case "create", "update":
		if action == "create" && index >= 0 {
			return switches.Result{}, switches.ErrConflict
		}
		if action == "create" && len(before.vlans) >= maxVLANs {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR VLAN table is full", switches.ErrConflict)
		}
		if action == "update" && index < 0 {
			return switches.Result{}, switches.ErrNotFound
		}
		if intent.Name == nil {
			return switches.Result{}, switches.ErrInvalidRequest
		}
		if intent.Tagged != nil || intent.Untagged != nil {
			desired, affected, err = before.planMembership(old, intent, action == "create" && d.lagDraft)
			if err != nil {
				return switches.Result{}, err
			}
			membershipChanged = len(affected) > 0
		}
		desired.Name = *intent.Name
		result.After = desired
		result.Changed = index < 0 || old.Name != desired.Name || membershipChanged
		if !result.Changed {
			return result, nil
		}
		if old.Name != desired.Name || index < 0 {
			if !vlanName.MatchString(desired.Name) || strings.TrimSpace(desired.Name) != desired.Name {
				return switches.Result{}, switches.ErrInvalidRequest
			}
		}
		intermediate := old
		intermediate.Name = desired.Name
		if index < 0 {
			after.vlans = append(after.vlans, intermediate)
			slices.SortFunc(after.vlans, func(a, b switches.VLAN) int { return a.ID - b.ID })
		} else {
			after.vlans[index] = intermediate
		}
	case "delete":
		if index < 0 {
			return result, nil
		}
		if err := before.checkStaticMembership(id); err != nil {
			return switches.Result{}, err
		}
		for i, port := range before.ports {
			if port.PVID == id {
				return switches.Result{}, &switches.ConflictError{Reason: switches.ConflictVLANInUseAsPVID, Port: port.Port, Message: "NETGEAR VLAN is in use as a PVID"}
			}
			if membershipSlot(old, port.Port) != "0" {
				affected = append(affected, i)
				if err := before.checkPort(i); err != nil {
					return switches.Result{}, err
				}
			}
		}
		after.vlans = slices.Delete(after.vlans, index, index+1)
		result.Changed = true
	default:
		return switches.Result{}, switches.ErrInvalidRequest
	}
	if id == 1 || id == 4089 || id == before.management {
		return switches.Result{}, &switches.ConflictError{Reason: switches.ConflictProtectedVLAN, Message: "protected NETGEAR VLAN"}
	}
	membership := intent
	membership.Name = nil
	if membershipChanged && old.Name == desired.Name && action == "update" {
		return d.mutateMembership(ctx, membership, apply, nil)
	}
	step := xuiStep{path: vlanConfigPath, item: "VLAN config", after: after, form: vlanConfigurationForm(action, old, desired, before.vlans)}
	if membershipChanged {
		// The membership form for a newly created VLAN is only available
		// after Add. Check the selector shape and port dependencies first.
		if action == "create" {
			if _, err := d.membershipView(ctx, 1); err != nil {
				return switches.Result{}, err
			}
			if hasLogicalMemberChange(affected) {
				step.lags, err = d.liveLAGGroups(ctx)
				if err != nil {
					return switches.Result{}, err
				}
			}
		} else if _, err := d.mutateMembership(ctx, membership, false, nil); err != nil {
			return switches.Result{}, err
		}
	}
	actual, err := d.runXUIStep(ctx, before, step, affected, apply)
	if err != nil {
		return switches.Result{}, err
	}
	if membershipChanged && apply {
		// The initial step already checked the draft baseline and verified
		// the new native state. Membership now works from that state.
		membership.Expected = &after.vlans[after.vlanIndex(id)]
		var baseline *lagMembershipBaseline
		if step.lags != nil {
			baseline = &lagMembershipBaseline{state: actual, groups: step.lags}
		}
		verified, err := d.mutateMembership(ctx, membership, true, baseline)
		if err != nil {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR VLAN membership step failed: %v", switches.ErrApplyUncertain, err)
		}
		result.After = verified.After
	}
	return result, nil
}

func vlanConfigurationForm(action string, old, desired switches.VLAN, inventory []switches.VLAN) func(*goquery.Selection, url.Values) error {
	return func(form *goquery.Selection, values url.Values) error {
		if !sameVLANConfiguration(form, inventory) {
			return fmt.Errorf("%w: NETGEAR VLAN configuration and status disagree", switches.ErrConflict)
		}
		id := strconv.Itoa(old.ID)
		row, prefix, err := findXUIRow(form.Find("table#tbl1"), "2_1", "1", id)
		if err != nil {
			return err
		}
		if action == "create" {
			if row != nil {
				return fmt.Errorf("%w: NETGEAR VLAN already exists in configuration", switches.ErrConflict)
			}
			// The browser submits both the hidden fields and their edit
			// controls. Disable is the stock reset checkbox value for Add.
			values["v_g_2_1_1"] = []string{id, id}
			values["v_g_2_1_2"] = []string{desired.Name, desired.Name}
			values.Set("v_g_2_1_6", "Disable")
			values.Set("v_g_2_1_4", "Add")
			values.Set("v_1_1_1", "Disable")
			values.Set("v_6_1_1", "Add")
		} else {
			if err := xuiRowValues(values, row, prefix, "2_1", "1", "2", "3"); err != nil {
				return err
			}
			if values.Get(prefix+"v_2_1_3") != "Static" || values.Get(prefix+"v_2_1_2") != old.Name {
				return fmt.Errorf("%w: NETGEAR VLAN configuration disagrees with status or is not static", switches.ErrConflict)
			}
			if action == "delete" {
				values.Set(prefix+"v_2_1_4", "Delete")
				values.Set("v_2_2_1", id)
				values.Set("v_6_1_2", "Delete")
			} else {
				values.Set(prefix+"v_2_1_2", desired.Name)
				values.Set(prefix+"v_2_1_6", "Disable")
				values.Set(prefix+"v_2_1_4", "Active")
			}
		}
		values.Set("v_6_1_4", "Apply")
		return nil
	}
}

func sameVLANConfiguration(form *goquery.Selection, inventory []switches.VLAN) bool {
	table := form.Find("table#tbl1")
	rows := table.ChildrenFiltered("tbody, thead").ChildrenFiltered("tr")
	if table.Length() != 1 || strings.TrimSpace(rows.First().ChildrenFiltered(`[id="2_1_1"]`).Text()) != "VLAN ID" {
		return false
	}
	names := make(map[int]string, len(inventory))
	for _, vlan := range inventory {
		names[vlan.ID] = vlan.Name
	}
	valid := true
	rows.Each(func(i int, row *goquery.Selection) {
		rowID, _ := row.Attr("id")
		if i == 0 || i == 1 && rowID == "g_2_1" {
			return
		}
		idField := row.ChildrenFiltered(`[id="2_1_1"]`).Find(`input[type=hidden]`)
		nameField := row.ChildrenFiltered(`[id="2_1_2"]`).Find(`input[type=hidden]`)
		idText, _ := idField.Attr("value")
		name, hasName := nameField.Attr("value")
		id := vlanNumber(strings.TrimSpace(idText))
		expected, known := names[id]
		if idField.Length() != 1 || nameField.Length() != 1 || !hasName || !known || strings.TrimSpace(name) != expected {
			valid = false
		}
		delete(names, id)
	})
	return valid && len(names) == 0
}
