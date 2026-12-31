// Package snmpadapter serves read-only MIB views of switchclient data.
package snmpadapter

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type RefreshOptions struct {
	PortInterval, PortMaxAge     time.Duration
	SystemInterval, SystemMaxAge time.Duration
	Timeout                      time.Duration
}

func DefaultRefreshOptions() RefreshOptions {
	return RefreshOptions{
		PortInterval: time.Minute, PortMaxAge: 3 * time.Minute,
		SystemInterval: 5 * time.Minute, SystemMaxAge: 15 * time.Minute,
		Timeout: 5 * time.Second,
	}
}

type SourceHealth struct {
	LastSuccess time.Time
	LastError   error
}

type Health struct {
	Ports, System, Bridge, VLAN, LLDP, PVID, STP SourceHealth
	Counters                                     SourceHealth
	ConnectionError                              error
}

type switchSession interface {
	Device() switchclient.Device
	InterfaceStatus(context.Context) ([]switchclient.InterfaceStatus, error)
	SystemInfo(context.Context) (switchclient.SystemInfo, error)
	Close()
}

type dialSwitch func(context.Context) (switchSession, error)

type topologySession interface {
	MACTable(context.Context) ([]switches.MACEntry, error)
	StaticVLANs(context.Context) ([]switchclient.VLAN, error)
	LLDPLocal(context.Context) (switches.LLDPLocal, error)
}

var _ topologySession = (*switchclient.Client)(nil)

type sample struct {
	values []mibInstance
	SourceHealth
}

func (s sample) fresh(now time.Time, maxAge time.Duration) bool {
	return !s.LastSuccess.IsZero() && now.Before(s.LastSuccess.Add(maxAge))
}

type targetSnapshot struct {
	updated                       chan struct{}
	identity, ports, system       sample
	bridge, vlan, lldp, pvid, stp sample
	counters                      sample
	connectionErr                 error
}

// Target owns a background worker and a cache for one configured switch.
type Target struct {
	options                RefreshOptions
	indices                indexStore
	connect                dialSwitch
	allowNativeSNMPTargets bool
	started                time.Time
	runOnce                atomic.Bool
	demand                 atomic.Uint32
	wake                   chan struct{}
	current                atomic.Pointer[targetSnapshot]
}

// NewSwitchTarget creates a target without connecting. indexPath must name a
// distinct file in an existing durable state directory, and id must remain
// stable across restarts.
func NewSwitchTarget(id, indexPath string, config switchclient.Config, options RefreshOptions, allowNativeSNMPTargets bool) (*Target, error) {
	target, err := newTarget(id, indexPath, options, func(ctx context.Context) (switchSession, error) {
		client, err := switchclient.Connect(ctx, config)
		if err != nil {
			return nil, err
		}
		return client, nil
	})
	if err != nil {
		return nil, err
	}
	target.allowNativeSNMPTargets = allowNativeSNMPTargets
	return target, nil
}

func newTarget(id, indexPath string, options RefreshOptions, connect dialSwitch) (*Target, error) {
	if strings.TrimSpace(id) == "" || indexPath == "" || connect == nil {
		return nil, errors.New("target requires an ID, an ifIndex state file, and a connection factory")
	}
	if options.Timeout <= 0 ||
		options.PortInterval <= 0 || options.PortMaxAge < options.PortInterval ||
		options.SystemInterval <= 0 || options.SystemMaxAge < options.SystemInterval {
		return nil, errors.New("invalid switch refresh intervals, ages, or timeout")
	}
	target := &Target{
		options: options,
		indices: indexStore{path: indexPath, target: id},
		connect: connect,
		started: time.Now(),
		wake:    make(chan struct{}, 1),
	}
	target.current.Store(&targetSnapshot{updated: make(chan struct{})})
	return target, nil
}

// View captures the data and availability for a complete SNMP request.
func (t *Target) View() View { return t.viewAt(time.Now()) }

func (t *Target) viewAt(now time.Time) View {
	current := t.current.Load()
	portsFresh := current.ports.fresh(now, t.options.PortMaxAge)
	topologyAge := t.options.SystemMaxAge
	return View{
		updated: current.updated,
		system:  current.system.values, systemFresh: current.system.fresh(now, t.options.SystemMaxAge),
		ports: current.ports.values, portsFresh: portsFresh,
		bridge: current.bridge.values, bridgeFresh: portsFresh && current.bridge.fresh(now, topologyAge),
		vlan: current.vlan.values, vlanFresh: portsFresh && current.vlan.fresh(now, topologyAge),
		lldp: current.lldp.values, lldpFresh: current.lldp.fresh(now, topologyAge),
		pvid: current.pvid.values, pvidFresh: portsFresh && current.pvid.fresh(now, topologyAge),
		stp: current.stp.values, stpFresh: portsFresh && current.stp.fresh(now, topologyAge),
		counters: current.counters.values, countersFresh: portsFresh && current.counters.fresh(now, t.options.PortMaxAge),
		identity: current.identity.values, identityFresh: current.identity.fresh(now, t.options.SystemMaxAge),
		uptime: uptimeTicks(t.started, now),
	}
}

func (t *Target) Health() Health {
	current := t.current.Load()
	return Health{
		Ports: current.ports.SourceHealth, System: current.system.SourceHealth,
		Bridge: current.bridge.SourceHealth, VLAN: current.vlan.SourceHealth, LLDP: current.lldp.SourceHealth,
		PVID: current.pvid.SourceHealth, STP: current.stp.SourceHealth,
		Counters:        current.counters.SourceHealth,
		ConnectionError: current.connectionErr,
	}
}

// Demand queues only the groups needed by an authorized read. It never
// waits for a backend operation. Demand during cooldown is coalesced or
// dropped; it does not schedule a future refresh in the absence of requests.
func (t *Target) Demand(groups Group) {
	groups &= PortGroup | SystemGroup | IdentityGroup | portDependentGroups | LLDPGroup
	if groups == 0 {
		return
	}
	t.demand.Or(uint32(groups))
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// Run owns the switch session until cancellation. Start it once per target.
func (t *Target) Run(ctx context.Context) error {
	if !t.runOnce.CompareAndSwap(false, true) {
		return errors.New("target worker already started")
	}
	worker := targetWorker{target: t}
	defer worker.disconnect()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return nil
		case <-t.wake:
			worker.refreshGroups(ctx, Group(t.demand.Swap(0)))
		}
	}
	return nil
}

type targetWorker struct {
	target             *Target
	session            switchSession
	device             switchclient.Device
	current            targetSnapshot
	bridgePorts        map[string]int32
	ifIndices          map[string]int32
	portDue, systemDue time.Time
	bridgeDue, vlanDue time.Time
	lldpDue, pvidDue   time.Time
	stpDue             time.Time
	counterDue         time.Time
	retry              time.Time
	nextGroup          int
	backoff            time.Duration
}

func (w *targetWorker) publish() {
	snapshot := w.current
	snapshot.updated = make(chan struct{})
	previous := w.target.current.Swap(&snapshot)
	close(previous.updated)
}

func (w *targetWorker) disconnect() {
	if w.session != nil {
		w.session.Close()
		w.session = nil
	}
}

func (w *targetWorker) deferReconnect() {
	w.backoff = min(max(2*w.backoff, time.Second), 30*time.Second)
	// Spread retries when a group of switches loses connectivity at once.
	delay := w.backoff/2 + rand.N(w.backoff/2)
	w.retry = time.Now().Add(delay)
}

func (w *targetWorker) clearSamples() {
	w.current = targetSnapshot{}
	w.bridgePorts = nil
	w.ifIndices = nil
	w.portDue, w.systemDue = time.Time{}, time.Time{}
	w.counterDue, w.lldpDue = time.Time{}, time.Time{}
	w.bridgeDue, w.vlanDue = time.Time{}, time.Time{}
	w.pvidDue, w.stpDue = time.Time{}, time.Time{}
}

func (w *targetWorker) ensureSession(ctx context.Context) bool {
	if w.session != nil {
		return true
	}
	if ctx.Err() != nil || time.Now().Before(w.retry) {
		return false
	}
	started := time.Now()
	bounded, cancel := context.WithTimeout(ctx, w.target.options.Timeout)
	session, err := w.target.connect(bounded)
	if err == nil {
		err = bounded.Err()
	}
	if err == nil && session == nil {
		err = errors.New("switch connection returned no session")
	}
	cancel()
	var device switchclient.Device
	if err == nil {
		device = session.Device()
		if !w.target.allowNativeSNMPTargets && hasQualifiedNativeSNMP(device) {
			w.clearSamples()
			err = fmt.Errorf("%s %s: %w", device.Model, device.Firmware, ErrNativeSNMPTarget)
		}
	}
	w.current.connectionErr = err
	if err != nil {
		if session != nil {
			session.Close()
		}
		w.deferReconnect()
		w.publish()
		return false
	}
	w.session = session
	if device != w.device && !w.current.identity.LastSuccess.IsZero() {
		// A different qualified identity cannot inherit the previous samples.
		w.clearSamples()
	}
	w.device = device
	w.current.identity = sample{values: identityMIB(device), SourceHealth: SourceHealth{LastSuccess: started}}
	w.publish()
	return true
}

func (w *targetWorker) refreshIdentity(ctx context.Context) {
	if ctx.Err() != nil || w.current.identity.fresh(time.Now(), w.target.options.SystemMaxAge) {
		return
	}
	w.disconnect()
	if w.ensureSession(ctx) {
		w.backoff = 0
	}
}

const portDependentGroups = bridgePortDependentGroups | CounterGroup

func (w *targetWorker) refreshGroups(ctx context.Context, groups Group) {
	opts := w.target.options
	if groups&IdentityGroup != 0 {
		w.refreshIdentity(ctx)
	}
	if groups&portDependentGroups != 0 && !w.freshPortIndices(time.Now()) {
		groups |= PortGroup
	}
	jobs := []refreshJob{
		{PortGroup, &w.current.ports, &w.portDue, opts.PortInterval},
		{SystemGroup, &w.current.system, &w.systemDue, opts.SystemInterval},
		{LLDPGroup, &w.current.lldp, &w.lldpDue, opts.SystemInterval},
		{BridgeGroup, &w.current.bridge, &w.bridgeDue, opts.SystemInterval},
		{VLANGroup, &w.current.vlan, &w.vlanDue, opts.SystemInterval},
		{PVIDGroup, &w.current.pvid, &w.pvidDue, opts.SystemInterval},
		{STPGroup, &w.current.stp, &w.stpDue, opts.SystemInterval},
		{CounterGroup, &w.current.counters, &w.counterDue, opts.PortInterval},
	}
	deferred := w.refreshJobs(ctx, groups, jobs)
	if deferred != 0 && w.freshPortIndices(time.Now()) {
		w.refreshJobs(ctx, deferred, jobs)
	}
}

type refreshJob struct {
	group       Group
	destination *sample
	due         *time.Time
	interval    time.Duration
}

func (w *targetWorker) freshPortIndices(now time.Time) bool {
	return len(w.ifIndices) != 0 && w.current.ports.fresh(now, w.target.options.PortMaxAge)
}

func (w *targetWorker) refreshJobs(ctx context.Context, groups Group, jobs []refreshJob) Group {
	var deferred Group
	for offset := range jobs {
		i := (w.nextGroup + offset) % len(jobs)
		job := jobs[i]
		if job.group&groups == 0 {
			continue
		}
		now := time.Now()
		if ctx.Err() != nil || (w.session == nil && now.Before(w.retry)) {
			return 0
		}
		if job.group&portDependentGroups != 0 && !w.freshPortIndices(now) {
			deferred |= job.group
			continue
		}
		if !now.Before(*job.due) && w.refresh(ctx, job) {
			// After backoff, give the next eligible group the connection
			// first so a repeatedly failing read cannot starve others.
			w.nextGroup = (i + 1) % len(jobs)
			return 0
		}
	}
	return deferred
}

// refresh returns whether a failed backend operation interrupted the batch.
func (w *targetWorker) refresh(ctx context.Context, job refreshJob) bool {
	if !w.ensureSession(ctx) {
		return true
	}
	started := time.Now()
	if job.group&portDependentGroups != 0 && !w.freshPortIndices(started) {
		return false
	}
	defer func() {
		*job.due = time.Now().Add(job.interval)
		// This attempt already accounts for demand received during the read.
		w.target.demand.And(^uint32(job.group))
	}()
	bounded, cancel := context.WithTimeout(ctx, w.target.options.Timeout)
	var rows []switchclient.InterfaceStatus
	var values []mibInstance
	var readErr error
	switch job.group {
	case PortGroup:
		rows, readErr = w.session.InterfaceStatus(bounded)
	case SystemGroup:
		var info switchclient.SystemInfo
		info, readErr = w.session.SystemInfo(bounded)
		if readErr == nil {
			values = systemMIB(info)
		}
	case PVIDGroup:
		values, readErr = w.readPVIDs(bounded)
	case STPGroup:
		values, readErr = w.readSTP(bounded)
	case CounterGroup:
		values, readErr = w.readCounters(bounded)
	default:
		values, readErr = w.readTopology(bounded, job.group)
	}
	if readErr == nil {
		readErr = bounded.Err()
	}
	cancel()

	// Only explicit missing services (including the legacy bare sentinel)
	// are skipped. A wrapped driver rejection can be a qualification failure.
	var missing switches.MissingCapability
	absent := readErr == switchclient.ErrUnsupported || errors.As(readErr, &missing)
	if absent && job.group == PortGroup {
		w.finish(job.destination, started, nil, readErr)
		return false
	}
	// An absent non-port reader produces a fresh empty sample so walks
	// can advance past those objects.
	if readErr != nil && !absent {
		w.disconnect()
		w.deferReconnect()
		w.finish(job.destination, started, nil, readErr)
		return true
	}
	w.backoff = 0
	var err error
	if job.group == PortGroup {
		values, err = w.readPorts(rows)
	}
	w.finish(job.destination, started, values, err)
	return false
}

func (w *targetWorker) finish(destination *sample, started time.Time, values []mibInstance, err error) {
	destination.LastError = err
	if err == nil {
		destination.values = values
		destination.LastSuccess = started
	}
	w.publish()
}

func (w *targetWorker) readPorts(rows []switchclient.InterfaceStatus) ([]mibInstance, error) {
	if len(rows) == 0 {
		return nil, errors.New("physical port status returned no inventory")
	}
	ports := make([]string, 0, len(rows))
	for _, row := range rows {
		ports = append(ports, row.Port)
	}
	indices, err := w.target.indices.assign(ports)
	if err != nil {
		return nil, fmt.Errorf("assign ifIndex: %w", err)
	}
	if !maps.Equal(indices, w.ifIndices) {
		w.ifIndices = indices
		w.current.counters = sample{}
		w.counterDue = time.Time{}
	}
	numbers := bridgePortNumbers(indices)
	if !maps.Equal(numbers, w.bridgePorts) {
		w.bridgePorts = numbers
		w.current.bridge = sample{}
		w.current.vlan = sample{}
		w.current.pvid = sample{}
		w.current.stp = sample{}
		w.bridgeDue, w.vlanDue = time.Time{}, time.Time{}
		w.pvidDue, w.stpDue = time.Time{}, time.Time{}
	}
	return sortedInstances(append(interfaceMIB(rows, indices), bridgePortsMIB(indices, numbers)...)), nil
}

func (w *targetWorker) readCounters(ctx context.Context) ([]mibInstance, error) {
	reader, ok := w.session.(interface {
		InterfaceTrafficCounters(context.Context) ([]switches.PortCounters, error)
	})
	if !ok {
		return nil, switchclient.ErrUnsupported
	}
	rows, err := reader.InterfaceTrafficCounters(ctx)
	if err != nil {
		return nil, err
	}
	return interfaceCounterMIB(rows, w.ifIndices), nil
}

func (w *targetWorker) readPVIDs(ctx context.Context) ([]mibInstance, error) {
	session, ok := w.session.(interface {
		PortVLANs(context.Context) ([]switches.PortVLAN, error)
	})
	if !ok {
		return nil, switchclient.ErrUnsupported
	}
	rows, err := session.PortVLANs(ctx)
	if err != nil {
		return nil, err
	}
	return portPVIDMIB(rows, w.bridgePorts), nil
}

func (w *targetWorker) readSTP(ctx context.Context) ([]mibInstance, error) {
	session, ok := w.session.(interface {
		SpanningTree(context.Context) (switches.STPStatus, error)
	})
	if !ok {
		return nil, switchclient.ErrUnsupported
	}
	tree, err := session.SpanningTree(ctx)
	if err != nil {
		return nil, err
	}
	return spanningTreeMIB(tree, w.bridgePorts), nil
}

func (w *targetWorker) readTopology(ctx context.Context, group Group) ([]mibInstance, error) {
	session, ok := w.session.(topologySession)
	if !ok {
		return nil, switchclient.ErrUnsupported
	}
	switch group {
	case BridgeGroup:
		entries, err := session.MACTable(ctx)
		if err != nil {
			return nil, err
		}
		return bridgeFDBMIB(entries, w.bridgePorts), nil
	case VLANGroup:
		vlans, err := session.StaticVLANs(ctx)
		if err != nil {
			return nil, err
		}
		return staticVLANMIB(vlans, w.bridgePorts), nil
	case LLDPGroup:
		local, err := session.LLDPLocal(ctx)
		if err != nil {
			return nil, err
		}
		return lldpMIB(local), nil
	default:
		return nil, errors.New("unsupported topology group")
	}
}
