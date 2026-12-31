package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const qosGlobalPath = "/api/system/settings/qos"
const qosQueueCount = 8

var qosTrustNames = map[switches.QoSTrustMode]string{
	switches.QoSTrustCoS: "802.1p", switches.QoSTrustDSCP: "DSCP", switches.QoSTrustCoSDSCP: "802.1p-DSCP",
}

var qosSchedulerNames = map[switches.QoSScheduler]string{
	switches.QoSSchedulerStrict: "Strict Priority", switches.QoSSchedulerWRR: "WRR",
}

type nativeQoSWeight struct {
	ID     *int `json:"queueID"`
	Weight *int `json:"queueWeight"`
}

type nativeQoSGlobal struct {
	Enabled   *bool             `json:"enable"`
	Scheduler string            `json:"scheduleMethod"`
	TrustMode string            `json:"trustMode"`
	Weights   []nativeQoSWeight `json:"wrrWeight"`
}

func (d *device) QoSGlobal(ctx context.Context) (switches.QoSGlobal, error) {
	if !d.hasStockLayer2Reads() {
		return switches.QoSGlobal{}, switches.ErrUnsupported
	}
	var reply struct {
		Config nativeQoSGlobal `json:"qosConfs"`
	}
	if err := d.get(ctx, qosGlobalPath, &reply); err != nil {
		return switches.QoSGlobal{}, err
	}
	native := reply.Config
	out := switches.QoSGlobal{WRRWeights: make([]int, len(native.Weights))}
	for mode, value := range qosTrustNames {
		if native.TrustMode == value {
			out.TrustMode = mode
		}
	}
	for mode, value := range qosSchedulerNames {
		if native.Scheduler == value {
			out.Scheduler = mode
		}
	}
	// The stock GET omits the weights when strict priority is selected.
	if native.Enabled == nil || out.TrustMode == "" || out.Scheduler == "" ||
		out.Scheduler == switches.QoSSchedulerStrict && len(native.Weights) != 0 ||
		out.Scheduler == switches.QoSSchedulerWRR && len(native.Weights) != qosQueueCount {
		return switches.QoSGlobal{}, errors.New("TRENDnet global QoS configuration is invalid or incomplete")
	}
	out.Enabled = *native.Enabled
	var seen [qosQueueCount]bool
	for pos, row := range native.Weights {
		id := pos + 1 // The stock UI keys GET rows by position if IDs are absent.
		if row.ID != nil {
			id = *row.ID
		}
		if (native.Weights[0].ID == nil) != (row.ID == nil) ||
			id < 1 || id > qosQueueCount || seen[id-1] || row.Weight == nil || !validQoSWeight(*row.Weight) {
			return switches.QoSGlobal{}, errors.New("TRENDnet returned invalid WRR queue weights")
		}
		seen[id-1] = true
		out.WRRWeights[id-1] = *row.Weight
	}
	return out, nil
}

func validQoSWeight(weight int) bool { return weight >= 0 && weight <= 128 }

type globalQoSState struct {
	global switches.QoSGlobal
	ports  []switches.PortQoS
}

func (d *device) readGlobalQoSWriteState(ctx context.Context) (globalQoSState, error) {
	global, err := d.QoSGlobal(ctx)
	if err != nil {
		return globalQoSState{}, err
	}
	ports, err := d.PortQoS(ctx)
	return globalQoSState{global: global, ports: ports}, err
}

func (d *device) MutateQoSGlobal(ctx context.Context, intent switches.QoSGlobalIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	return applyAdvanced(ctx, d, apply, d.profile.is3102Stock() && d.layer2DraftWrites, d.readGlobalQoSWriteState,
		func(before globalQoSState) (advancedChange[globalQoSState], error) {
			if err := checkAdvancedBaseline(before.global, intent.Expected); err != nil {
				return advancedChange[globalQoSState]{}, err
			}
			after := before.global
			if intent.Enabled != nil {
				after.Enabled = *intent.Enabled
			}
			if intent.TrustMode != nil {
				after.TrustMode = *intent.TrustMode
			}
			if intent.Scheduler != nil {
				after.Scheduler = *intent.Scheduler
			}
			if intent.WRRWeights != nil {
				after.WRRWeights = slices.Clone(intent.WRRWeights)
			} else if after.Scheduler == switches.QoSSchedulerStrict {
				after.WRRWeights = []int{}
			}
			if after.Scheduler == switches.QoSSchedulerStrict && len(after.WRRWeights) != 0 {
				return advancedChange[globalQoSState]{}, fmt.Errorf("%w: strict priority has no WRR weights", switches.ErrInvalidRequest)
			}
			if after.Scheduler == switches.QoSSchedulerWRR && len(after.WRRWeights) != qosQueueCount {
				return advancedChange[globalQoSState]{}, fmt.Errorf("%w: WRR requires eight queue weights", switches.ErrInvalidRequest)
			}
			weights := make([]nativeQoSWeight, len(after.WRRWeights))
			for pos, weight := range after.WRRWeights {
				if !validQoSWeight(weight) {
					return advancedChange[globalQoSState]{}, fmt.Errorf("%w: TRENDnet WRR weights must be 0–128", switches.ErrInvalidRequest)
				}
				weights[pos] = nativeQoSWeight{ID: new(pos + 1), Weight: new(weight)}
			}
			return advancedChange[globalQoSState]{
				result: switches.Result{Changed: !reflect.DeepEqual(before.global, after), Before: before.global, After: after},
				method: http.MethodPatch,
				path:   qosGlobalPath,
				payload: nativeQoSGlobal{
					Enabled: &after.Enabled, Scheduler: qosSchedulerNames[after.Scheduler],
					TrustMode: qosTrustNames[after.TrustMode], Weights: weights,
				},
				matches: func(actual globalQoSState) bool {
					return reflect.DeepEqual(after, actual.global) && slices.Equal(before.ports, actual.ports)
				},
			}, nil
		})
}
