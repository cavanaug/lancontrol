package netgearhtml

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) LogicalPortDescription(ctx context.Context, port string) (switches.LogicalDescription, error) {
	index := interfaceNumber(port) - physicalPorts - 1
	if index < 0 {
		return switches.LogicalDescription{}, switches.ErrNotFound
	}
	if !d.lagDraft {
		return switches.LogicalDescription{}, switches.ErrUnsupported
	}
	slots, err := d.lagSlots(ctx)
	if err != nil {
		return switches.LogicalDescription{}, err
	}
	description := slots[index].status.Description
	if description == nil {
		return switches.LogicalDescription{}, switches.ErrUnsupported
	}
	return switches.LogicalDescription{Port: port, Description: *description}, nil
}

var lagConfigColumns = [...]string{"1", "2", "3", "4", "5", "6", "8", "9"}

const lagDescriptionIndex = 1 // Column 2 in lagConfigColumns.

type lagDescriptionForm struct {
	settings       [logicalPorts][len(lagConfigColumns)]string
	values         url.Values
	descriptionKey string
}

func (d *device) readLAGDescriptionForm(ctx context.Context, index int) (lagDescriptionForm, error) {
	page, err := d.page(ctx, "Read LAG descriptions", lagConfigurationPath, loginPath, nil)
	if err != nil {
		return lagDescriptionForm{}, err
	}
	form := page.Find(`form[action="` + lagConfigurationPath + `/a1"]`)
	token, err := csrfToken(form)
	if err != nil {
		return lagDescriptionForm{}, err
	}
	values, err := buildXUIValues(form, lagConfigurationPath, token)
	if err != nil {
		return lagDescriptionForm{}, err
	}
	table := form.Find(`table#tbl1[aid="1_1"]`)
	out := lagDescriptionForm{values: values}
	for i := range out.settings {
		port := "l" + strconv.Itoa(i+1)
		row, prefix, err := findXUIRow(table, "1_1", "3", port)
		if err != nil {
			return lagDescriptionForm{}, err
		}
		rowValues := make(url.Values)
		if err := xuiRowValues(rowValues, row, prefix, "1_1", lagConfigColumns[:]...); err != nil {
			return lagDescriptionForm{}, err
		}
		for j, column := range lagConfigColumns {
			out.settings[i][j] = rowValues.Get(prefix + "v_1_1_" + column)
		}
		if i == index {
			// Preserve the selected row as in the native form, including its
			// read-only operational fields. Only the description is changed.
			if err := xuiRowValues(values, row, prefix, "1_1", "10", "11"); err != nil {
				return lagDescriptionForm{}, err
			}
			for key, value := range rowValues {
				values[key] = value
			}
			values.Set("v_2_1_4", "Apply")
			out.descriptionKey = prefix + "v_1_1_2"
		}
	}
	return out, nil
}

func (d *device) mutateLAGDescription(ctx context.Context, intent switches.InterfaceIntent, index int, apply bool) (switches.Result, error) {
	if !d.lagDraft || !intent.DescriptionOnly() || intent.Force || intent.Expected != nil || len(intent.ExpectedLAGMembers) != 0 {
		return switches.Result{}, switches.ErrUnsupported
	}
	description := *intent.Description
	if !validInterfaceDescription(description) {
		return switches.Result{}, switches.ErrInvalidRequest
	}
	members, err := d.lagMembers(ctx, index+1, intent.Port)
	if err != nil {
		return switches.Result{}, err
	}
	form, err := d.readLAGDescriptionForm(ctx, index)
	if err != nil {
		return switches.Result{}, err
	}
	old := form.settings[index][lagDescriptionIndex]
	if expect := intent.ExpectedDescription; expect != nil && *expect != strings.TrimSpace(old) {
		return switches.Result{}, fmt.Errorf("%w: staged description of %s changed; abort and restage", switches.ErrConflict, intent.Port)
	}
	result := switches.Result{
		Changed: old != description,
		Before:  switches.Interface{Port: intent.Port, Description: &old},
		After:   switches.Interface{Port: intent.Port, Description: &description},
	}
	if !apply || !result.Changed {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return switches.Result{}, err
	}
	form.values.Set(form.descriptionKey, description)
	form.settings[index][lagDescriptionIndex] = description
	response, writeErr := d.postChange(ctx, "Apply LAG description", lagConfigurationPath+"/a1", lagConfigurationPath, form.values)
	after, readErr := d.readLAGDescriptionForm(ctx, index)
	afterMembers, memberErr := d.lagMembers(ctx, index+1, intent.Port)
	if writeErr != nil || !xuiAck(response, lagConfigurationPath) || readErr != nil ||
		after.settings != form.settings || memberErr != nil || !slices.Equal(members, afterMembers) {
		return switches.Result{}, fmt.Errorf("%w: could not verify NETGEAR LAG description change for %s", switches.ErrApplyUncertain, intent.Port)
	}
	return result, nil
}
