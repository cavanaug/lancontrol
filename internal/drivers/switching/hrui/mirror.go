package hrui

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"

	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

const (
	mirrorPath       = "/port.cgi?page=mirroring"
	deleteMirrorPath = "/port.cgi?page=delete_mirror"
)

type mirrorWrite struct {
	path  string
	form  url.Values
	after switches.MirrorSession
}

func emptyMirrorSession() switches.MirrorSession {
	return switches.MirrorSession{ID: 1, RXSourcePorts: []string{}, TXSourcePorts: []string{}}
}

func (d *Device) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	if d.profile == nil || d.profile.firmwareFeatures&switches.FirmwareMirroring == 0 {
		return nil, switches.ErrUnsupported
	}
	page, err := d.readPage(ctx, mirrorPath)
	if err != nil {
		return nil, err
	}
	session, err := d.parseMirror(page)
	if err != nil {
		return nil, err
	}
	return []switches.MirrorSession{session}, nil
}

func (d *Device) parseMirror(page *goquery.Document) (switches.MirrorSession, error) {
	rows := page.Find(`form[method=post][action="` + deleteMirrorPath + `"] tr`)
	if rows.Length() != 2 {
		return switches.MirrorSession{}, errors.New("incomplete HRUI mirror table")
	}
	header := rows.First().ChildrenFiltered("td,th")
	cells := rows.Last().ChildrenFiltered("td")
	if header.Length() != 3 || cellText(header, 0) != "Mirror Direction" ||
		cellText(header, 1) != "Mirroring Port" || cellText(header, 2) != "Mirrored Port List" || cells.Length() != 3 {
		return switches.MirrorSession{}, errors.New("unrecognized HRUI mirror table")
	}
	direction, destination, sourceList := cellText(cells, 0), cellText(cells, 1), cellText(cells, 2)
	session := emptyMirrorSession()
	if direction == "Disable" && destination == "-" && sourceList == "-" {
		return session, nil
	}
	if _, err := strconv.Atoi(destination); err == nil {
		destination = "Port " + destination
	}
	port, ok := d.portLabel(destination)
	if _, err := strconv.Atoi(port); !ok || err != nil {
		return switches.MirrorSession{}, errors.New("invalid HRUI mirror destination")
	}
	sources, err := d.portList(strings.TrimSuffix(sourceList, ","))
	if err != nil || len(sources) == 0 {
		return switches.MirrorSession{}, errors.New("invalid HRUI mirror sources")
	}
	seen := map[string]bool{port: true}
	for _, source := range sources {
		if _, err := strconv.Atoi(source); err != nil || seen[source] {
			return switches.MirrorSession{}, errors.New("invalid or duplicate HRUI mirror source")
		}
		seen[source] = true
	}
	session.Enabled, session.DestinationPort = true, port
	switch direction {
	case "Rx":
		session.RXSourcePorts = sources
	case "Tx":
		session.TXSourcePorts = sources
	case "BOTH":
		session.RXSourcePorts, session.TXSourcePorts = sources, slices.Clone(sources)
	default:
		return switches.MirrorSession{}, errors.New("invalid HRUI mirror direction")
	}
	return session, nil
}

func (d *Device) SetPortMirroring(ctx context.Context, intent switches.MirrorIntent, apply bool) (switches.Result, error) {
	if d.profile == nil || d.profile.firmwareFeatures&switches.FirmwareMirroring == 0 || webmgmt.VerifiedOnly(ctx) || d.mac == "" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.ID != 1 {
		return switches.Result{}, switches.ErrNotFound
	}
	if apply {
		lockDir, err := switches.ApplyLockDir()
		if err != nil {
			return switches.Result{}, err
		}
		lock, err := d.lockApply(lockDir)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return switches.Result{}, err
	}
	page, err := d.readPage(ctx, mirrorPath)
	if err != nil {
		return switches.Result{}, err
	}
	before, err := d.parseMirror(page)
	if err != nil {
		return switches.Result{}, err
	}
	if intent.Expected != nil && !before.Equal(*intent.Expected) {
		return switches.Result{}, fmt.Errorf("%w: mirror session changed; restage the edit", switches.ErrConflict)
	}
	after := before
	if intent.Enabled != nil && !*intent.Enabled {
		after = emptyMirrorSession()
	} else {
		after.Enabled = true
		if intent.DestinationPort != nil {
			after.DestinationPort = *intent.DestinationPort
		}
		if intent.DestinationIngress != nil {
			after.DestinationIngress = *intent.DestinationIngress
		}
		if intent.RXSourcePorts != nil {
			after.RXSourcePorts = append([]string{}, (*intent.RXSourcePorts)...)
		}
		if intent.TXSourcePorts != nil {
			after.TXSourcePorts = append([]string{}, (*intent.TXSourcePorts)...)
		}
	}
	result := switches.Result{Changed: !before.Equal(after), Before: before, After: after}
	if !result.Changed {
		return result, nil
	}
	steps, err := d.mirrorWrites(page, before, after)
	if err != nil {
		return switches.Result{}, err
	}
	var affected []string
	for _, state := range []switches.MirrorSession{before, after} {
		if state.Enabled {
			affected = append(affected, state.DestinationPort)
			affected = append(affected, state.RXSourcePorts...)
			affected = append(affected, state.TXSourcePorts...)
		}
	}
	slices.Sort(affected)
	affected = slices.Compact(affected)
	config, err := d.topologyWritePorts(ctx, affected, true)
	if err != nil || !apply {
		return result, err
	}
	for i, step := range steps {
		if err := d.applyMirrorWrite(ctx, before, step, affected, config); err != nil {
			if i > 0 && !errors.Is(err, switches.ErrApplyUncertain) {
				err = fmt.Errorf("%w: mirror session was cleared before replacement stopped: %v", switches.ErrApplyUncertain, err)
			}
			return switches.Result{}, err
		}
		before = step.after
	}
	return result, nil
}

func (d *Device) applyMirrorWrite(ctx context.Context, before switches.MirrorSession, step mirrorWrite, affected []string, config []switches.PortStatus) error {
	page, err := d.readPage(ctx, mirrorPath)
	if err != nil {
		return err
	}
	current, err := d.parseMirror(page)
	if err != nil {
		return err
	}
	if !current.Equal(before) {
		return fmt.Errorf("%w: mirror session changed during validation", switches.ErrConflict)
	}
	path, form, err := d.mirrorForm(page, step.after)
	if err != nil {
		return err
	}
	if path != step.path || form.Encode() != step.form.Encode() {
		return fmt.Errorf("%w: mirror form changed during validation", switches.ErrConflict)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Native readback resolves a lost response; a response alone cannot show
	// that the switch applied the request.
	_, _ = d.request(ctx, path, form.Encode())
	verified, err := d.PortMirroring(ctx)
	if err != nil {
		return fmt.Errorf("%w: mirror readback failed: %v", switches.ErrApplyUncertain, err)
	}
	if !step.after.Equal(verified[0]) {
		return fmt.Errorf("%w: mirror readback differs from the requested session", switches.ErrApplyUncertain)
	}
	if err := d.checkWriteIdentity(ctx); err != nil {
		return fmt.Errorf("%w: mirror readback identity: %v", switches.ErrApplyUncertain, err)
	}
	verifiedPorts, err := d.topologyWritePorts(ctx, affected, true)
	if err != nil || !slices.Equal(config, verifiedPorts) {
		return fmt.Errorf("%w: affected port configuration changed or could not be verified: %v", switches.ErrApplyUncertain, err)
	}
	return nil
}

func (d *Device) mirrorWrites(page *goquery.Document, before, after switches.MirrorSession) ([]mirrorWrite, error) {
	states := []switches.MirrorSession{after}
	if before.Enabled && after.Enabled {
		// The stock form submits a single source and cannot explicitly remove
		// old sources. Clear the old session and verify before creating one.
		states = []switches.MirrorSession{emptyMirrorSession(), after}
	}
	steps := make([]mirrorWrite, 0, len(states))
	for _, state := range states {
		path, form, err := d.mirrorForm(page, state)
		if err != nil {
			return nil, err
		}
		steps = append(steps, mirrorWrite{path: path, form: form, after: state})
	}
	return steps, nil
}

func (d *Device) mirrorForm(page *goquery.Document, after switches.MirrorSession) (string, url.Values, error) {
	if !after.Enabled {
		del := page.Find(`form[method=post][action="` + deleteMirrorPath + `"]`)
		if del.Length() != 1 || del.Find(`[name]`).Length() != 1 ||
			del.Find(`input[type=hidden][name=cmd][value=del_mirror]:not([disabled])`).Length() != 1 {
			return "", nil, fmt.Errorf("%w: unqualified HRUI mirror delete form", switches.ErrConflict)
		}
		return deleteMirrorPath, url.Values{"cmd": {"del_mirror"}}, nil
	}

	source, direction := "", ""
	switch {
	case len(after.RXSourcePorts) == 1 && len(after.TXSourcePorts) == 0:
		source, direction = after.RXSourcePorts[0], "1"
	case len(after.RXSourcePorts) == 0 && len(after.TXSourcePorts) == 1:
		source, direction = after.TXSourcePorts[0], "2"
	case len(after.RXSourcePorts) == 1 && slices.Equal(after.RXSourcePorts, after.TXSourcePorts):
		source, direction = after.RXSourcePorts[0], "3"
	}
	if source == "" || after.DestinationIngress {
		return "", nil, fmt.Errorf("%w: HRUI mirroring requires one source and does not expose destination ingress", switches.ErrUnsupported)
	}
	destination, destErr := strconv.Atoi(after.DestinationPort)
	sourceNumber, sourceErr := strconv.Atoi(source)
	if destErr != nil || sourceErr != nil || strconv.Itoa(destination) != after.DestinationPort || strconv.Itoa(sourceNumber) != source ||
		destination < 1 || sourceNumber < 1 || destination > d.profile.ports || sourceNumber > d.profile.ports || destination == sourceNumber {
		return "", nil, fmt.Errorf("%w: HRUI mirror source and destination must be distinct physical ports", switches.ErrInvalidRequest)
	}
	form := page.Find(`form[method=post][action="` + mirrorPath + `"]`)
	if form.Length() != 1 || form.Find(`[name]`).Length() != 4 ||
		form.Find(`input[type=hidden][name=cmd][value=mirror]:not([disabled])`).Length() != 1 ||
		!hasOption(form, "mirror_direction", direction, map[string]string{"1": "Rx", "2": "Tx", "3": "BOTH"}[direction]) ||
		!hasOption(form, "mirroring_port", strconv.Itoa(destination-1), "Port "+after.DestinationPort) ||
		!hasOption(form, "mirrored_port", "Port "+source, "Port "+source) {
		return "", nil, fmt.Errorf("%w: unqualified HRUI mirror configuration form", switches.ErrConflict)
	}
	return mirrorPath, url.Values{
		"cmd": {"mirror"}, "mirror_direction": {direction}, "mirroring_port": {strconv.Itoa(destination - 1)}, "mirrored_port": {"Port " + source},
	}, nil
}

func hasOption(form *goquery.Selection, name, value, label string) bool {
	selects := form.Find(`select[name="` + name + `"]:not([disabled]):not([multiple])`)
	option := selects.Find(`option[value="` + value + `"]:not([disabled])`)
	return selects.Length() == 1 && option.Length() == 1 && strings.TrimSpace(option.Text()) == label
}
