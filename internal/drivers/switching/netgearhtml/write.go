package netgearhtml

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/gofrs/flock"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/switches"
	"github.com/cavanaug/lancontrol/internal/transport/webmgmt"
)

type writeState struct {
	management int
	vlans      []switches.VLAN
	ports      []portVLANRow
	status     []portStatusRow
}

func (d *device) readWriteState(ctx context.Context) (writeState, error) {
	return d.readWriteStateWithMirror(ctx, nil)
}

func (d *device) readWriteStateWithMirror(ctx context.Context, mirror *switches.MirrorSession) (writeState, error) {
	ctx = readsnapshot.Bypass(ctx)
	page, err := d.page(ctx, "Read management IPv4", "/ipConfiguration.html", loginPath, nil)
	if err != nil {
		return writeState{}, err
	}
	form := page.Find(`form[action="/ipConfiguration.html/a1"]`)
	current := form.Find(`input[type=hidden][name=v_2_1_1]`)
	configured := form.Find(`input[type=hidden][name=v_2_1_2]`)
	value, _ := current.Attr("value")
	confirmation, _ := configured.Attr("value")
	management := vlanNumber(value)
	if !isPostForm(form) || current.Length() != 1 || configured.Length() != 1 || management == 0 || value != confirmation {
		return writeState{}, errors.New("could not confirm the NETGEAR management VLAN")
	}
	ports, err := d.portVLANRows(ctx)
	if err != nil {
		return writeState{}, err
	}
	status, err := d.portStatusRows(ctx)
	if err != nil {
		return writeState{}, err
	}
	vlans, err := d.vlans(ctx, ports, status, mirror)
	if err != nil {
		return writeState{}, err
	}
	state := writeState{management: management, ports: ports, status: status, vlans: vlans}
	if state.vlanIndex(management) < 0 {
		return writeState{}, errors.New("NETGEAR management VLAN is missing from VLAN status")
	}
	return state, nil
}

func (s writeState) vlanIndex(id int) int {
	return slices.IndexFunc(s.vlans, func(vlan switches.VLAN) bool { return vlan.ID == id })
}

func (s writeState) checkPort(index int) error {
	if index >= len(s.status) {
		return fmt.Errorf("%w: NETGEAR LAG settings cannot be changed", switches.ErrConflict)
	}
	port := s.status[index]
	if port.kind != "Normal" || port.LinkUp == nil {
		return fmt.Errorf("%w: NETGEAR port %s must be a standalone physical port with known link state", switches.ErrConflict, port.Port)
	}
	return nil
}

func (s writeState) sameConfig(other writeState) bool {
	return s.management == other.management && reflect.DeepEqual(s.vlans, other.vlans) &&
		slices.EqualFunc(s.ports, other.ports, func(a, b portVLANRow) bool {
			// Effective membership is checked against the VLAN Status table.
			a.tagged, a.untagged, b.tagged, b.untagged = nil, nil, nil, nil
			return reflect.DeepEqual(a, b)
		}) && slices.EqualFunc(s.status, other.status, samePortConfiguration)
}

func samePortConfiguration(a, b portStatusRow) bool {
	a.LinkUp, b.LinkUp = nil, nil
	a.Negotiated, b.Negotiated = "", ""
	return reflect.DeepEqual(a, b)
}

func (d *device) writeIdentity(ctx context.Context) (string, error) {
	page, err := d.page(ctx, "Verify identity", identityPath, loginPath, nil)
	if err != nil {
		return "", err
	}
	if _, ok := qualifiedIdentity(page); !ok {
		return "", fmt.Errorf("%w: NETGEAR authenticated identity changed", switches.ErrConflict)
	}
	serial := systemSerial(page)
	if serial == "" {
		return "", errors.New("could not qualify the NETGEAR serial number for writes")
	}
	return serial, nil
}

func lockWrite(serial string) (*flock.Flock, error) {
	dir, err := switches.ApplyLockDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create NETGEAR apply lock directory: %w", err)
	}
	lock := flock.New(filepath.Join(dir, fmt.Sprintf("netgear-html-%x.lock", sha256.Sum256([]byte(serial)))))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("take NETGEAR apply lock: %w", err)
	}
	if !locked {
		return nil, &switches.ConflictError{Reason: switches.ConflictApplyInProgress, Message: "another local NETGEAR apply is in progress"}
	}
	return lock, nil
}

func (d *device) beginQualifiedConfiguration(ctx context.Context, apply bool) (func(), error) {
	if d.verifiedOnly || webmgmt.VerifiedOnly(ctx) || d.identity.Boot != rebootBootloader || d.serial == "" {
		return nil, switches.ErrUnsupported
	}
	unlock := func() {}
	if apply {
		lock, err := lockWrite(d.serial)
		if err != nil {
			return nil, err
		}
		unlock = func() { lock.Close() }
	}
	if err := d.checkQualifiedConfigurationIdentity(ctx); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func (d *device) checkQualifiedConfigurationIdentity(ctx context.Context) error {
	page, err := d.page(ctx, "Verify identity", identityPath, loginPath, nil)
	if err != nil {
		return err
	}
	id, ok := qualifiedIdentity(page)
	if !ok || id != d.identity || systemSerial(page) != d.serial {
		return fmt.Errorf("%w: NETGEAR authenticated chassis or firmware changed", switches.ErrConflict)
	}
	return nil
}

func (d *device) checkQualifiedWriteIdentity(ctx context.Context, serial string) error {
	// The serial used for the apply lock must be the one qualified at login.
	if serial != d.serial {
		return fmt.Errorf("%w: NETGEAR authenticated chassis changed", switches.ErrConflict)
	}
	return d.checkQualifiedConfigurationIdentity(ctx)
}

func (d *device) Mutate(ctx context.Context, request switches.Mutation, apply bool) (switches.Result, error) {
	switch request.Resource {
	case "syslog":
		return d.mutateSyslog(ctx, request, apply)
	case "vlan":
		if request.VLAN == nil || request.VLAN.ID < 1 || request.VLAN.ID > 4093 {
			return switches.Result{}, switches.ErrInvalidRequest
		}
	case "interface":
		if request.Action != "update" || request.Interface == nil {
			return switches.Result{}, switches.ErrInvalidRequest
		}
		if request.Interface.Isolated != nil {
			return switches.Result{}, switches.ErrUnsupported
		}
	default:
		return switches.Result{}, switches.ErrUnsupported
	}
	serial, err := d.writeIdentity(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if apply {
		lock, err := lockWrite(serial)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		current, err := d.writeIdentity(ctx)
		if err != nil {
			return switches.Result{}, err
		}
		if current != serial {
			return switches.Result{}, fmt.Errorf("%w: NETGEAR authenticated device changed before apply", switches.ErrConflict)
		}
	}
	if request.Resource == "interface" {
		return d.mutateInterface(ctx, serial, *request.Interface, apply)
	}
	if request.Action == "update" && request.VLAN.Name == nil {
		return d.mutateMembership(ctx, *request.VLAN, apply, nil)
	}
	return d.mutateVLAN(ctx, request.Action, *request.VLAN, apply)
}
