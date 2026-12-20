package netgearhtml

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/switchctl/internal/switches"
)

const vlanConfigPath = "/vlanConfiguration.html"

var xuiRowPrefix = regexp.MustCompile(`^1\.[0-9]{1,4}\.[0-9]{1,4}\.$`)

type xuiStep struct {
	path  string
	after writeState
	form  func(*goquery.Selection, url.Values) error
	lags  []switches.LAG // Pin logical membership targets when creating a VLAN.
}

func (d *device) runXUISteps(ctx context.Context, before writeState, steps []xuiStep, affected []int, apply bool) (writeState, error) {
	current := before
	for i, step := range steps {
		actual, err := d.runXUIStep(ctx, current, step, affected, apply)
		if err != nil {
			if i != 0 && apply && !errors.Is(err, switches.ErrApplyUncertain) {
				return writeState{}, fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
			return writeState{}, err
		}
		if apply {
			current = actual
		}
	}
	if !apply && len(steps) > 0 {
		return steps[len(steps)-1].after, nil
	}
	return current, nil
}

func (d *device) runXUIStep(ctx context.Context, expected writeState, step xuiStep, affected []int, apply bool) (writeState, error) {
	topology, err := d.readWriteState(ctx)
	if err != nil {
		return writeState{}, err
	}
	if !expected.sameConfig(topology) {
		return writeState{}, fmt.Errorf("%w: NETGEAR configuration changed during validation", switches.ErrConflict)
	}
	page, err := d.page(ctx, step.path, loginPath, nil)
	if err != nil {
		return writeState{}, err
	}
	form := page.Find(`form[action="` + step.path + `/a1"]`)
	token, err := csrfToken(form)
	if err != nil {
		return writeState{}, err
	}
	values, err := buildXUIValues(form, step.path, token)
	if err != nil {
		return writeState{}, err
	}
	if err := step.form(form, values); err != nil {
		return writeState{}, err
	}
	if len(affected) > 0 {
		status, err := d.portStatusRows(ctx)
		if err != nil {
			return writeState{}, err
		}
		if !slices.EqualFunc(topology.status, status, samePortConfiguration) {
			return writeState{}, fmt.Errorf("%w: NETGEAR port configuration changed before submission", switches.ErrConflict)
		}
		topology.status = status
		if err := d.checkXUILAGState(ctx, expected, topology, affected, step.lags); err != nil {
			return writeState{}, err
		}
	}
	if !apply {
		return step.after, nil
	}
	if err := ctx.Err(); err != nil {
		return writeState{}, err
	}
	response, writeErr := d.page(ctx, step.path+"/a1", step.path, values)
	actual, readErr := d.readWriteState(ctx)
	if writeErr != nil || !xuiAck(response, step.path) || readErr != nil || !step.after.sameConfig(actual) {
		return writeState{}, fmt.Errorf("%w: could not verify NETGEAR %s change", switches.ErrApplyUncertain, step.path)
	}
	if step.lags != nil {
		if err := d.checkXUILAGState(ctx, expected, actual, affected, step.lags); err != nil {
			return writeState{}, fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
		}
	}
	return actual, nil
}

func (d *device) checkXUILAGState(ctx context.Context, before, current writeState, affected []int, groups []switches.LAG) error {
	if groups != nil {
		fresh, err := d.LinkAggregation(ctx)
		if err != nil {
			return err
		}
		if !sameLAGConfiguration(groups, fresh) || !sameLAGMemberVLANs(before, current, affected, groups) {
			return fmt.Errorf("%w: NETGEAR LAG or member VLAN state changed during VLAN creation", switches.ErrConflict)
		}
	}
	return current.checkMembershipPorts(affected, groups)
}

func xuiAck(page *goquery.Document, path string) bool {
	if page == nil {
		return false
	}
	form := page.Find(`form[action="` + path + `/a1"]`)
	flag, flagOK := xuiInput(form, "err_flag")
	message, messageOK := xuiInput(form, "err_msg")
	return isPostForm(form) && flagOK && flag == "0" && messageOK && message == ""
}

func buildXUIValues(form *goquery.Selection, path, token string) (url.Values, error) {
	target := strings.TrimPrefix(path, "/")
	fields := map[string]string{
		"submit_flag": "0", "submit_target": target, "err_flag": "0", "err_msg": "", "clazz_information": target,
	}
	values := url.Values{"CSRFToken": {token}}
	for name, want := range fields {
		if value, ok := xuiInput(form, name); !ok || value != want {
			return nil, fmt.Errorf("invalid NETGEAR %s configuration form", path)
		}
		values.Set(name, want)
	}
	values.Set("submit_flag", "8")
	return values, nil
}

func xuiInput(scope *goquery.Selection, name string) (string, bool) {
	input := scope.Find(`input[type=hidden][name="` + name + `"]`)
	value, ok := input.Attr("value")
	return value, ok && input.Length() == 1
}

func findXUIRow(table *goquery.Selection, group, keyColumn, label string) (*goquery.Selection, string, error) {
	if table.Length() != 1 {
		return nil, "", errors.New("incomplete NETGEAR configuration table")
	}
	var selected *goquery.Selection
	var prefix string
	var rowErr error
	rows := table.ChildrenFiltered("tbody, thead").ChildrenFiltered("tr")
	key := group + "_" + keyColumn
	rows.Each(func(_ int, row *goquery.Selection) {
		input := row.ChildrenFiltered(`[id="` + key + `"]`).Find(`input[type=hidden]`)
		value, _ := input.Attr("value")
		if input.Length() != 1 || strings.TrimSpace(value) != label {
			return
		}
		name, _ := input.Attr("name")
		p, ok := strings.CutSuffix(name, "v_"+key)
		if selected != nil || !ok || !xuiRowPrefix.MatchString(p) {
			rowErr = errors.New("invalid NETGEAR configuration table row")
			return
		}
		checkbox := row.Find(`input[type=checkbox][name="` + p + `gecb_` + group + `"]`)
		if checkbox.Length() != 1 || checkbox.Is("[disabled]") {
			rowErr = errors.New("invalid NETGEAR configuration table row")
			return
		}
		selected, prefix = row, p
	})
	return selected, prefix, rowErr
}

func xuiRowValues(values url.Values, row *goquery.Selection, prefix, group string, columns ...string) error {
	if row == nil {
		return fmt.Errorf("%w: NETGEAR configuration row disappeared", switches.ErrConflict)
	}
	values.Set(prefix+"gecb_"+group, "on")
	for _, column := range columns {
		key := prefix + "v_" + group + "_" + column
		value, ok := xuiInput(row.ChildrenFiltered(`[id="`+group+`_`+column+`"]`), key)
		if !ok {
			return errors.New("incomplete NETGEAR configuration row")
		}
		values.Set(key, value)
	}
	return nil
}
