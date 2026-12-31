package trendnetedge

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	"github.com/gofrs/flock"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type writeState struct {
	nativeVLANState
	ports        []nativePort
	trunks       nativeTrunks
	managementOn bool
	asymmetric   bool
}

func (s writeState) sameConfig(other writeState) bool {
	return maps.Equal(s.vlans, other.vlans) && slices.Equal(s.pvids, other.pvids) &&
		s.management == other.management && s.managementOn == other.managementOn &&
		s.asymmetric == other.asymmetric && s.trunks.enabled == other.trunks.enabled &&
		slices.Equal(s.trunks.masks, other.trunks.masks) &&
		slices.EqualFunc(s.ports, other.ports, func(a, b nativePort) bool {
			return a.admin == b.admin && a.mode == b.mode && a.flow == b.flow
		})
}

type writePlan struct {
	path   string
	form   url.Values
	ports  []int
	after  writeState
	result switches.Result
}

func (d *device) Mutate(ctx context.Context, req switches.Mutation, apply bool) (switches.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	baseline, err := d.readWriteState(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	plan, err := d.planMutation(baseline, req)
	if err != nil {
		return switches.Result{}, err
	}
	if !apply || !plan.result.Changed {
		return plan.result, nil
	}
	actual, err := d.applyWritePlan(ctx, baseline, plan)
	if err != nil {
		return switches.Result{}, err
	}
	if req.Resource == "interface" {
		index := d.portIndex(req.Interface.Port)
		plan.result.After = actual.managedInterface(index)
	}
	return plan.result, nil
}

func (d *device) planMutation(baseline writeState, req switches.Mutation) (writePlan, error) {
	switch {
	case req.Resource == "vlan" && req.VLAN != nil:
		return d.planVLAN(baseline, req.Action, *req.VLAN)
	case req.Resource == "interface" && req.Action == "update" && req.Interface != nil:
		return d.planInterface(baseline, *req.Interface)
	default:
		return writePlan{}, switches.ErrInvalidRequest
	}
}

func (d *device) applyWritePlan(ctx context.Context, baseline writeState, plan writePlan) (writeState, error) {
	fresh, err := d.readWriteState(ctx)
	if err != nil {
		return writeState{}, err
	}
	if !baseline.sameConfig(fresh) {
		return writeState{}, fmt.Errorf("%w: EdgeSmart state changed before apply", switches.ErrConflict)
	}
	if err := fresh.checkPortTrunks(plan.ports); err != nil {
		return writeState{}, err
	}
	if err := ctx.Err(); err != nil {
		return writeState{}, err
	}
	if _, err := d.request(ctx, http.MethodPost, plan.path, plan.form); err != nil {
		return writeState{}, uncertain(err)
	}
	if err := d.checkIdentity(ctx); err != nil {
		return writeState{}, uncertain(err)
	}
	actual, err := d.readWriteState(ctx)
	if err != nil {
		return writeState{}, uncertain(err)
	}
	if !plan.after.sameConfig(actual) {
		return writeState{}, uncertain(fmt.Errorf("native readback did not match the EdgeSmart change for %s", plan.path))
	}
	if err := actual.checkPortTrunks(plan.ports); err != nil {
		return writeState{}, uncertain(err)
	}
	return actual, nil
}

func uncertain(err error) error {
	return fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
}

func (d *device) checkIdentity(ctx context.Context) error {
	identity, mac, err := d.readIdentity(ctx)
	if err != nil {
		return err
	}
	if identity.Model != d.identity.Model || identity.Hardware != d.identity.Hardware ||
		identity.Firmware != d.identity.Firmware || mac != d.mac {
		return fmt.Errorf("%w: EdgeSmart device identity changed", switches.ErrConflict)
	}
	return nil
}

func (d *device) readWriteState(ctx context.Context) (writeState, error) {
	vlan, data, err := d.readVLANs(ctx)
	if err != nil {
		return writeState{}, err
	}
	ports, portData, err := d.readPorts(ctx)
	if err != nil {
		return writeState{}, err
	}
	managementOn, err := d.flag(ctx, data, "ds_MgtEnable", "/DS/MgtVlan.js")
	if err != nil {
		return writeState{}, err
	}
	if managementOn {
		management, err := d.numberFrom(ctx, data, "ds_MgtVID", "/DS/MgtVlan.js", 1, 4094)
		if err != nil {
			return writeState{}, err
		}
		if management != vlan.management {
			return writeState{}, invalidData("native management VLAN")
		}
	}
	asymmetric, err := d.flag(ctx, data, "ds_AsyVlanEn", "/DS/AsyVlan.js")
	if err != nil {
		return writeState{}, err
	}
	for _, feature := range []struct{ key, script string }{
		{"ds_VVEnable", "/DS/VoiceVLAN.js"},
		{"ds_SVEnable", "/DS/SurvVlan.js"},
		{"ds_PVEnable", "/DS/PVLAN.js"},
	} {
		on, err := d.flag(ctx, data, feature.key, feature.script)
		if err != nil {
			return writeState{}, err
		}
		if on {
			return writeState{}, fmt.Errorf("%w: EdgeSmart voice, surveillance or port-based VLAN mode is enabled", switches.ErrUnsupported)
		}
	}
	trunks, err := d.readTrunks(ctx, portData)
	if err != nil {
		return writeState{}, err
	}
	return writeState{
		nativeVLANState: vlan, ports: ports, trunks: trunks, managementOn: managementOn, asymmetric: asymmetric,
	}, nil
}

func (d *device) numberFrom(ctx context.Context, data dataScript, name, path string, min, max int) (int, error) {
	if _, present := data[name]; !present {
		var err error
		data, err = d.script(ctx, path)
		if err != nil {
			return 0, err
		}
	}
	return data.number(name, min, max)
}

func (d *device) flag(ctx context.Context, data dataScript, name, path string) (bool, error) {
	number, err := d.numberFrom(ctx, data, name, path, 0, 1)
	return number == 1, err
}

func (s writeState) checkPorts(ports []int) error {
	for _, index := range ports {
		if s.ports[index].link != 0 {
			return fmt.Errorf("%w: EdgeSmart port %d is not down", switches.ErrConflict, index+1)
		}
	}
	return s.checkPortTrunks(ports)
}

func (s writeState) checkPortTrunks(ports []int) error {
	trunkMasks := s.trunks.enabledMasks()
	for _, index := range ports {
		for _, mask := range trunkMasks {
			if mask[index] == '1' {
				return fmt.Errorf("%w: EdgeSmart port %d belongs to a trunk", switches.ErrConflict, index+1)
			}
		}
	}
	return nil
}

func lockApply(mac string) (*flock.Flock, error) {
	dir, err := switches.ApplyLockDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("trendnetedge-%x.lock", sha256.Sum256([]byte(mac)))
	lock := flock.New(filepath.Join(dir, name))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, fmt.Errorf("%w: another EdgeSmart write is in progress", switches.ErrConflict)
	}
	return lock, nil
}
