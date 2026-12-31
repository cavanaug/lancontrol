package trendnetrest

import (
	"context"
	"net/http"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (d *device) supportsChangeSetLLDP() bool {
	return d.supportsChangeSet() && d.profile.model == "TEG-3102WS" && d.profile.isPhysicalServicesStock()
}

func (d *device) readChangeSetState(ctx context.Context, includeLLDP bool) (writeState, error) {
	if includeLLDP && !d.supportsChangeSetLLDP() {
		return writeState{}, switches.ErrUnsupported
	}
	state, err := d.readWriteState(ctx)
	if err != nil || !includeLLDP {
		return state, err
	}
	cfg, err := d.LLDPConfig(ctx)
	if err != nil {
		return writeState{}, err
	}
	state.lldp = &cfg
	return state, nil
}

func (s writeState) planLLDP(req switches.Mutation) ([]writeStep, func(writeState) any, error) {
	if s.lldp == nil {
		return nil, nil, switches.ErrUnsupported
	}
	if err := validateLLDPUpdate(req); err != nil {
		return nil, nil, err
	}
	before := *s.lldp
	after, err := overlayLLDP(before, req.LLDP)
	if err != nil {
		return nil, nil, err
	}
	value := func(state writeState) any { return *state.lldp }
	if before == after {
		return nil, value, nil
	}
	s.lldp = &after
	return []writeStep{{method: http.MethodPatch, path: lldpPath, body: lldpPayload(after), after: s}}, value, nil
}
