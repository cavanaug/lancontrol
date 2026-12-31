package trendnetrest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	stpGlobalPath      = "/api/stp"
	mstInstancesPath   = "/api/stp/mst"
	mstDeletePath      = "/api/stp/delete_mst"
	cistPortsPath      = "/api/stp/cist"
	mstInstanceLimit   = 4
	mstDefaultPriority = 32768
)

type nativeMSTGlobal struct {
	Priority     *int    `json:"priority"`
	ForwardDelay *int    `json:"forwardDelay"`
	MaximumAge   *int    `json:"maximumAge"`
	TXHoldCount  *int    `json:"txHoldCount"`
	HelloTime    *int    `json:"helloTime"`
	Name         *string `json:"configurationName,omitempty"`
	Revision     *int    `json:"configurationRev,omitempty"`
}

type nativeSTPConfig struct {
	Enabled  *bool           `json:"enable"`
	Protocol string          `json:"protocol"`
	Global   nativeMSTGlobal `json:"globalStpSettings"`
}

type nativeMSTInstance struct {
	ID       int     `json:"mstID"`
	VLANs    *string `json:"vlanList,omitempty"`
	Priority *int    `json:"priority,omitempty"`
}

type nativeMSTPort struct {
	ID       int    `json:"mstID"`
	Port     string `json:"portID"`
	Priority *int   `json:"priority"`
	Cost     *int   `json:"interPathCostConf"`
	Enabled  *bool  `json:"enable"`
}

type nativeCISTPort struct {
	Port       string `json:"portID"`
	Priority   *int   `json:"priority"`
	Cost       *int   `json:"pathCost"`
	EdgeConfig string `json:"edgePortConf"`
	P2PConfig  string `json:"p2PMacConf"`
	Enabled    *bool  `json:"enable"`
	RootGuard  string `json:"rootGuard"`
	LimitTCN   string `json:"restrictedTCN"`
	Edge       string `json:"edgePortOper"`
	Role       string `json:"portRole"`
	State      string `json:"portState"`
}

type mstpState struct {
	config        switches.MSTP
	native        nativeSTPConfig
	ports         []nativeMSTPort
	cist          map[string]nativeCISTPort
	defaultRegion bool
}

func (d *device) MSTP(ctx context.Context) (switches.MSTP, error) {
	state, err := d.readMSTP(ctx)
	return state.config, err
}

func (d *device) readMSTP(ctx context.Context) (mstpState, error) {
	return d.readMSTPState(ctx, false)
}

func (d *device) readMSTPState(ctx context.Context, includeInactive bool) (mstpState, error) {
	if !d.hasStockLayer2Reads() {
		return mstpState{}, switches.ErrUnsupported
	}
	var global struct {
		Config struct {
			Enabled  *bool  `json:"enable"`
			Protocol string `json:"protocol"`
			Global   struct {
				nativeMSTGlobal
				DefaultName     *string `json:"MSTPDefConfigurationName"`
				DefaultRevision *int    `json:"MSTPDefConfigurationRev"`
			} `json:"globalStpSettings"`
		} `json:"stpConfs"`
	}
	if err := d.get(ctx, stpGlobalPath, &global); err != nil {
		return mstpState{}, err
	}
	cfg := global.Config
	native := nativeSTPConfig{Enabled: cfg.Enabled, Protocol: cfg.Protocol, Global: cfg.Global.nativeMSTGlobal}
	if native.Enabled == nil || native.Protocol != "mstp" && native.Protocol != "rstp" {
		return mstpState{}, errors.New("TRENDnet returned invalid spanning tree mode")
	}
	out := mstpState{
		config: switches.MSTP{Enabled: *native.Enabled, Protocol: native.Protocol, Instances: []switches.MSTPInstance{}},
		native: native,
	}
	if native.Protocol != "mstp" && !includeInactive {
		return out, nil
	}
	// The stock form displays the default fields when the configured
	// fields are absent. Explicit empty names and zero revisions take
	// precedence over the defaults.
	if native.Global.Name == nil {
		native.Global.Name = cfg.Global.DefaultName
	}
	if native.Global.Revision == nil {
		native.Global.Revision = cfg.Global.DefaultRevision
	}
	out.native = native
	region := switches.MSTPRegionIntent{Name: native.Global.Name, Revision: native.Global.Revision}
	if region.Name == nil || region.Revision == nil || region.Validate() != nil {
		return mstpState{}, errors.New("TRENDnet returned no verified MSTP region configuration")
	}
	out.config.Region = &switches.MSTPRegion{Name: *region.Name, Revision: *region.Revision}
	// Some stock units report only the configured name and revision. On the
	// matched TEG, the default in that form is the bridge MAC at revision zero.
	defaultName := d.mac != "" && strings.EqualFold(*region.Name, d.mac)
	if cfg.Global.DefaultName != nil {
		defaultName = *region.Name == *cfg.Global.DefaultName
	}
	defaultRevision := 0
	if cfg.Global.DefaultRevision != nil {
		defaultRevision = *cfg.Global.DefaultRevision
	}
	out.defaultRegion = defaultName && *region.Revision == defaultRevision
	var reply struct {
		Config struct {
			Instances []nativeMSTInstance `json:"mstInstance"`
			Ports     []nativeMSTPort     `json:"mstPort"`
		} `json:"mstpConfs"`
	}
	if err := d.get(ctx, mstInstancesPath, &reply); err != nil {
		return mstpState{}, err
	}
	if reply.Config.Instances == nil || reply.Config.Ports == nil {
		return mstpState{}, errors.New("TRENDnet MSTP instance or port table is missing")
	}
	var IDs [mstInstanceLimit + 1]bool
	var mapped [4095]bool
	for _, row := range reply.Config.Instances {
		if row.ID < 1 || row.ID > mstInstanceLimit || IDs[row.ID] || row.Priority == nil || row.VLANs == nil {
			return mstpState{}, errors.New("TRENDnet returned an invalid or duplicate MSTP instance")
		}
		vids, ok := portVLANIDs(*row.VLANs)
		if !ok || (switches.MSTPInstanceIntent{Action: "create", ID: row.ID, VLANs: vids, Priority: row.Priority}).Validate() != nil {
			return mstpState{}, fmt.Errorf("TRENDnet returned invalid MSTP instance %d configuration", row.ID)
		}
		for _, vid := range vids {
			if mapped[vid] {
				return mstpState{}, fmt.Errorf("TRENDnet VLAN %d belongs to multiple MSTP instances", vid)
			}
			mapped[vid] = true
		}
		IDs[row.ID] = true
		out.config.Instances = append(out.config.Instances, switches.MSTPInstance{ID: row.ID, VLANs: vids, Priority: *row.Priority})
	}
	slices.SortFunc(out.config.Instances, func(a, b switches.MSTPInstance) int { return a.ID - b.ID })
	var seen [mstInstanceLimit + 1][]bool
	for i := range seen {
		seen[i] = d.profile.portSet()
	}
	for _, row := range reply.Config.Ports {
		num := d.profile.portNumber(row.Port)
		if row.ID < 1 || row.ID > mstInstanceLimit || !IDs[row.ID] || num == 0 || seen[row.ID][num] ||
			row.Priority == nil || row.Cost == nil || row.Enabled == nil || !validRSTPPortValues(*row.Priority, *row.Cost) {
			return mstpState{}, errors.New("TRENDnet returned invalid MSTP port configuration")
		}
		seen[row.ID][num] = true
	}
	out.ports = reply.Config.Ports
	slices.SortFunc(out.ports, func(a, b nativeMSTPort) int {
		if a.ID != b.ID {
			return a.ID - b.ID
		}
		return d.profile.portNumber(a.Port) - d.profile.portNumber(b.Port)
	})
	return out, nil
}

func (d *device) readMSTPWriteState(ctx context.Context) (mstpState, error) {
	out, err := d.readMSTP(ctx)
	if err != nil || !out.config.Enabled || out.config.Protocol != "mstp" {
		return out, err
	}
	global := out.native.Global
	if global.Priority == nil || global.ForwardDelay == nil || global.MaximumAge == nil || global.TXHoldCount == nil || global.HelloTime == nil {
		return mstpState{}, errors.New("TRENDnet MSTP global configuration is incomplete")
	}
	if !validRSTPConfig(switches.RSTPConfig{
		Protocol: out.config.Protocol, Priority: *global.Priority, ForwardDelaySeconds: *global.ForwardDelay,
		MaxAgeSeconds: *global.MaximumAge, TransmitHoldCount: *global.TXHoldCount, HelloTimeSeconds: *global.HelloTime,
	}) {
		return mstpState{}, errors.New("TRENDnet MSTP global configuration has invalid bridge priority or timers")
	}
	var reply struct {
		Ports []nativeCISTPort `json:"cistPortConfs"`
	}
	if err := d.get(ctx, cistPortsPath, &reply); err != nil {
		return mstpState{}, err
	}
	out.cist = make(map[string]nativeCISTPort, len(reply.Ports))
	seen := d.profile.portSet()
	for _, row := range reply.Ports {
		port := d.profile.portNumber(row.Port)
		if port == 0 || seen[port] || row.Priority == nil || row.Cost == nil || row.Enabled == nil ||
			row.EdgeConfig == "" || row.P2PConfig == "" || row.RootGuard == "" || row.LimitTCN == "" ||
			row.Edge == "" || row.Role == "" || row.State == "" || !validRSTPPortValues(*row.Priority, *row.Cost) {
			return mstpState{}, errors.New("TRENDnet returned invalid CIST port configuration")
		}
		seen[port] = true
		out.cist[row.Port] = row
	}
	if slices.Contains(seen[1:d.profile.physicalPorts+1], false) {
		return mstpState{}, errors.New("TRENDnet CIST physical port table is incomplete")
	}
	return out, nil
}

func (d *device) MutateMSTPRegion(ctx context.Context, intent switches.MSTPRegionIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	return applyAdvanced(ctx, d, apply, d.profile.is3102Stock() && d.layer2DraftWrites, d.readMSTPWriteState,
		func(before mstpState) (advancedChange[mstpState], error) {
			if err := checkMSTPWrite(before.config, intent.Expected); err != nil {
				return advancedChange[mstpState]{}, err
			}
			region := *before.config.Region
			if intent.Name != nil {
				region.Name = *intent.Name
			}
			if intent.Revision != nil {
				region.Revision = *intent.Revision
			}
			after := before
			after.native.Global.Name, after.native.Global.Revision = &region.Name, &region.Revision
			after.config.Region = &region
			return advancedChange[mstpState]{
				result: switches.Result{Changed: region != *before.config.Region, Before: *before.config.Region, After: region},
				method: http.MethodPatch, path: stpGlobalPath, payload: after.native,
				guard: func(tree mstpState, network writeState) error {
					if err := checkMappedVLANs(tree, network); err != nil {
						return err
					}
					return d.checkMSTRegionTopology(ctx, tree, network)
				},
				matches: func(actual mstpState) bool { return sameMSTPConfig(actual, after, 0) },
			}, nil
		})
}

func checkMSTPWrite(before switches.MSTP, expected *switches.MSTP) error {
	if err := checkAdvancedBaseline(before, expected); err != nil {
		return err
	}
	if before.Protocol != "mstp" || !before.Enabled || before.Region == nil {
		return fmt.Errorf("%w: TRENDnet spanning tree must already be enabled in MSTP mode", switches.ErrConflict)
	}
	return nil
}

func (d *device) checkMSTRegionTopology(ctx context.Context, tree mstpState, network writeState) error {
	groups, err := d.readLiveLAGMembership(ctx)
	if err != nil {
		return err
	}
	if len(groups) != 0 || len(network.blocked) != 1 {
		return fmt.Errorf("%w: MSTP region updates require no configured or active LAGs", switches.ErrConflict)
	}
	for id := range network.blocked {
		if network.portNumber(id) > network.physicalPorts {
			return fmt.Errorf("%w: MSTP region update requires a physical management uplink", switches.ErrConflict)
		}
	}
	for id, row := range network.ports {
		if network.portNumber(id) > network.physicalPorts || !linkUp(row) {
			continue
		}
		port, ok := tree.cist[id]
		if !ok || !*port.Enabled || port.EdgeConfig != "Yes" || port.Edge != "Yes" ||
			port.Role != "Designated" || port.State != "Forwarding" {
			return fmt.Errorf("%w: MSTP region update requires live port %s to be a configured, forwarding CIST edge", switches.ErrConflict, id)
		}
		if err := network.checkMembershipViews(id); err != nil {
			return err
		}
	}
	return nil
}

func (d *device) MutateMSTPInstance(ctx context.Context, intent switches.MSTPInstanceIntent, apply bool) (switches.Result, error) {
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.ID > mstInstanceLimit {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet supports MST instances 1–4", switches.ErrInvalidRequest)
	}
	return applyAdvanced(ctx, d, apply, d.profile.is3102Stock() && d.layer2DraftWrites, d.readMSTPWriteState,
		func(before mstpState) (advancedChange[mstpState], error) {
			if err := checkMSTPWrite(before.config, intent.Expected); err != nil {
				return advancedChange[mstpState]{}, err
			}
			return d.planMSTPInstance(ctx, before, intent)
		})
}

func (d *device) planMSTPInstance(ctx context.Context, before mstpState, intent switches.MSTPInstanceIntent) (advancedChange[mstpState], error) {
	after := before
	after.config.Instances = slices.Clone(before.config.Instances)
	index, exists := slices.BinarySearchFunc(before.config.Instances, intent.ID, func(row switches.MSTPInstance, id int) int { return row.ID - id })
	var prior, proposed *switches.MSTPInstance
	if exists {
		prior = &before.config.Instances[index]
	}
	if intent.Action != "delete" {
		row := switches.MSTPInstance{ID: intent.ID, Priority: mstDefaultPriority}
		if prior != nil && intent.Action == "update" {
			row = *prior
		}
		if intent.VLANs != nil {
			row.VLANs = slices.Clone(intent.VLANs)
			slices.Sort(row.VLANs)
		}
		if intent.Priority != nil {
			row.Priority = *intent.Priority
		}
		proposed = &row
	}
	var method, path string
	var payload any
	var affected []int
	portSideEffects := 0
	switch intent.Action {
	case "create":
		if exists {
			if reflect.DeepEqual(prior, proposed) {
				return advancedChange[mstpState]{result: switches.Result{Before: *prior, After: *proposed}}, nil
			}
			return advancedChange[mstpState]{}, fmt.Errorf("%w: MSTP instance %d already exists", switches.ErrConflict, intent.ID)
		}
		list := formatVLANs(proposed.VLANs)
		method, path = http.MethodPost, mstInstancesPath
		payload = []nativeMSTInstance{{ID: intent.ID, VLANs: &list, Priority: &proposed.Priority}}
		after.config.Instances = slices.Insert(after.config.Instances, index, *proposed)
		affected, portSideEffects = proposed.VLANs, intent.ID
	case "update":
		if !exists {
			return advancedChange[mstpState]{}, fmt.Errorf("%w: MSTP instance %d", switches.ErrNotFound, intent.ID)
		}
		list := formatVLANs(proposed.VLANs)
		method, path = http.MethodPatch, mstInstancesPath
		payload = struct {
			Rows []nativeMSTInstance `json:"mstInstance"`
		}{[]nativeMSTInstance{{ID: intent.ID, VLANs: &list, Priority: &proposed.Priority}}}
		after.config.Instances[index] = *proposed
		affected = append(slices.Clone(prior.VLANs), proposed.VLANs...)
	case "delete":
		if !exists {
			return advancedChange[mstpState]{}, nil
		}
		method, path = http.MethodPost, mstDeletePath
		payload = []nativeMSTInstance{{ID: intent.ID}}
		after.config.Instances = slices.Delete(after.config.Instances, index, index+1)
		affected, portSideEffects = prior.VLANs, intent.ID
	}
	seen := make(map[int]bool)
	for _, instance := range after.config.Instances {
		for _, vid := range instance.VLANs {
			if seen[vid] {
				return advancedChange[mstpState]{}, fmt.Errorf("%w: VLAN %d is already mapped to another MSTP instance", switches.ErrConflict, vid)
			}
			seen[vid] = true
		}
	}
	result := switches.Result{Changed: !reflect.DeepEqual(prior, proposed)}
	if prior != nil {
		result.Before = *prior
	}
	if proposed != nil {
		result.After = *proposed
	}
	return advancedChange[mstpState]{
		result: result, method: method, path: path, payload: payload,
		guard: func(tree mstpState, network writeState) error {
			if err := network.checkAdvancedVLANs(affected); err != nil {
				return err
			}
			if err := checkMappedVLANs(tree, network); err != nil {
				return err
			}
			// An instance change can change the MSTP region digest. VLAN
			// membership alone cannot prove the topology is isolated.
			return d.checkMSTRegionTopology(ctx, tree, network)
		},
		matches: func(actual mstpState) bool { return sameMSTPConfig(actual, after, portSideEffects) },
	}, nil
}

func checkMappedVLANs(tree mstpState, network writeState) error {
	for _, row := range tree.config.Instances {
		for _, id := range row.VLANs {
			if _, ok := network.vlans[id]; !ok {
				return fmt.Errorf("%w: mapped MSTP VLAN %d is missing", switches.ErrConflict, id)
			}
		}
	}
	return nil
}

func sameMSTPConfig(actual, expected mstpState, replaced int) bool {
	if !reflect.DeepEqual(actual.config, expected.config) || !reflect.DeepEqual(actual.native, expected.native) ||
		!maps.EqualFunc(actual.cist, expected.cist, func(a, b nativeCISTPort) bool {
			a.Edge, a.Role, a.State = "", "", ""
			b.Edge, b.Role, b.State = "", "", ""
			return reflect.DeepEqual(a, b)
		}) {
		return false
	}
	keepOther := func(rows []nativeMSTPort) []nativeMSTPort {
		return slices.DeleteFunc(slices.Clone(rows), func(row nativeMSTPort) bool { return row.ID == replaced })
	}
	return reflect.DeepEqual(keepOther(actual.ports), keepOther(expected.ports))
}

func formatVLANs(ids []int) string {
	var ranges []string
	for start := 0; start < len(ids); {
		end := start
		for end+1 < len(ids) && ids[end+1] == ids[end]+1 {
			end++
		}
		part := strconv.Itoa(ids[start])
		if end > start {
			part += "-" + strconv.Itoa(ids[end])
		}
		ranges = append(ranges, part)
		start = end + 1
	}
	return strings.Join(ranges, ",")
}
