package snmpadapter

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/switchclient"
)

// Group identifies a backend read that can refresh a set of related objects.
type Group uint32

const (
	SystemGroup Group = 1 << iota
	PortGroup
	IdentityGroup
)

type Syntax uint8

const (
	Integer Syntax = iota
	OctetString
	Gauge32
	TimeTicks
	Counter32
	Counter64
)

// Binding contains a numeric OID and an immutable scalar.
type Binding struct {
	OID    string
	Syntax Syntax
	Value  any
}

type LookupStatus uint8

const (
	Found LookupStatus = iota
	NoSuchObject
	NoSuchInstance
	EndOfView
	Unavailable
)

type Lookup struct {
	Binding Binding
	Status  LookupStatus
	Demand  Group
}

const (
	sysDescr       = ".1.3.6.1.2.1.1.1"
	sysUpTime      = ".1.3.6.1.2.1.1.3"
	sysContact     = ".1.3.6.1.2.1.1.4"
	sysName        = ".1.3.6.1.2.1.1.5"
	sysLocation    = ".1.3.6.1.2.1.1.6"
	dot3Duplex     = ".1.3.6.1.2.1.10.7.2.1.19"
	ifNumber       = ".1.3.6.1.2.1.2.1"
	ifIndex        = ".1.3.6.1.2.1.2.2.1.1"
	ifDescr        = ".1.3.6.1.2.1.2.2.1.2"
	ifType         = ".1.3.6.1.2.1.2.2.1.3"
	ifSpeed        = ".1.3.6.1.2.1.2.2.1.5"
	ifAdminStatus  = ".1.3.6.1.2.1.2.2.1.7"
	ifOperStatus   = ".1.3.6.1.2.1.2.2.1.8"
	ifName         = ".1.3.6.1.2.1.31.1.1.1.1"
	ifHighSpeed    = ".1.3.6.1.2.1.31.1.1.1.15"
	ifAlias        = ".1.3.6.1.2.1.31.1.1.1.18"
	ethernetCsmacd = int32(6)

	entPhysicalEntry       = ".1.3.6.1.2.1.47.1.1.1.1"
	entPhysicalContainedIn = entPhysicalEntry + ".4"
	entPhysicalClass       = entPhysicalEntry + ".5"
	entPhysicalFirmwareRev = entPhysicalEntry + ".9"
	entPhysicalSerialNum   = entPhysicalEntry + ".11"
	entPhysicalModelName   = entPhysicalEntry + ".13"
)

type mibObject struct {
	prefix, last []uint32
	group        Group
	scalar       bool
}

func object(oid string, group Group, scalar bool) mibObject {
	prefix := parseOID(oid)
	last := uint32(math.MaxInt32)
	if scalar {
		last = 0
	}
	return mibObject{prefix: prefix, last: append(slices.Clone(prefix), last), group: group, scalar: scalar}
}

// OID order lets a successor find the first possible column or scalar without
// probing groups beyond it. Group zero represents local agent uptime.
var baseObjects = []mibObject{
	object(sysDescr, IdentityGroup, true),
	object(sysUpTime, 0, true),
	object(sysContact, SystemGroup, true),
	object(sysName, SystemGroup, true),
	object(sysLocation, SystemGroup, true),
	object(ifNumber, PortGroup, true),
	object(ifIndex, PortGroup, false),
	object(ifDescr, PortGroup, false),
	object(ifType, PortGroup, false),
	object(ifSpeed, PortGroup, false),
	object(ifAdminStatus, PortGroup, false),
	object(ifOperStatus, PortGroup, false),
	object(dot3Duplex, PortGroup, false),
	object(ifName, PortGroup, false),
	object(ifHighSpeed, PortGroup, false),
	object(ifAlias, PortGroup, false),
	topologyColumn(entPhysicalContainedIn, SystemGroup, 1),
	topologyColumn(entPhysicalClass, SystemGroup, 1),
	topologyColumn(entPhysicalFirmwareRev, SystemGroup, 1),
	topologyColumn(entPhysicalSerialNum, SystemGroup, 1),
	topologyColumn(entPhysicalModelName, SystemGroup, 1),
}

var mibObjects = func() []mibObject {
	objects := append(slices.Clone(baseObjects), topologyObjects...)
	objects = append(objects, trafficCounterObjects()...)
	slices.SortFunc(objects, func(a, b mibObject) int { return slices.Compare(a.prefix, b.prefix) })
	return objects
}()

type mibInstance struct {
	Binding
	arcs []uint32
}

func instance(oid string, index int32, syntax Syntax, value any) mibInstance {
	name := oid + "." + strconv.FormatInt(int64(index), 10)
	return mibInstance{Binding: Binding{name, syntax, value}, arcs: parseOID(name)}
}

var uptimeInstance = instance(sysUpTime, 0, TimeTicks, uint32(0))

// View pins the map and freshness of each group, and agent uptime, for one PDU.
type View struct {
	updated                                <-chan struct{}
	identity                               []mibInstance
	system, ports                          []mibInstance
	bridge, vlan, lldp                     []mibInstance
	pvid, stp                              []mibInstance
	counters                               []mibInstance
	identityFresh, systemFresh, portsFresh bool
	bridgeFresh, vlanFresh, lldpFresh      bool
	pvidFresh, stpFresh                    bool
	countersFresh                          bool
	uptime                                 uint32
}

// Updated closes when the worker publishes a newer snapshot.
func (v View) Updated() <-chan struct{} { return v.updated }

// Get returns the exact value or exception, and the group the request needs
// refreshed when eligible. A missing instance of a known object is distinct
// from an object this adapter does not implement.
func (v View) Get(oid string) Lookup {
	query := parseOID(oid)
	for _, o := range mibObjects {
		if !o.contains(query) {
			continue
		}
		if !o.validInstance(query) {
			return Lookup{Status: NoSuchInstance}
		}
		values, fresh, demand := v.values(o.group)
		if !fresh {
			return Lookup{Status: Unavailable, Demand: demand}
		}
		index := searchInstances(values, query, false)
		if index < len(values) && slices.Equal(values[index].arcs, query) {
			return Lookup{Binding: values[index].Binding, Status: Found, Demand: demand}
		}
		return Lookup{Status: NoSuchInstance, Demand: demand}
	}
	return Lookup{Status: NoSuchObject}
}

// Next walks available instances in numeric order. If an earlier candidate
// group is unavailable, it cannot safely return a later object as successor.
func (v View) Next(oid string) Lookup {
	query := parseOID(oid)
	if query == nil {
		return Lookup{Status: EndOfView}
	}
	var demand Group
	for _, o := range mibObjects {
		if slices.Compare(query, o.last) >= 0 {
			continue
		}
		values, fresh, groupDemand := v.values(o.group)
		demand |= groupDemand
		if !fresh {
			return Lookup{Status: Unavailable, Demand: demand}
		}
		index := searchInstances(values, o.prefix, false)
		if slices.Compare(query, o.prefix) >= 0 {
			index = searchInstances(values, query, true)
		}
		if index < len(values) && o.contains(values[index].arcs) {
			return Lookup{Binding: values[index].Binding, Status: Found, Demand: demand}
		}
	}
	return Lookup{Status: EndOfView, Demand: demand}
}

func (o mibObject) contains(oid []uint32) bool {
	return len(oid) >= len(o.prefix) && slices.Equal(o.prefix, oid[:len(o.prefix)])
}

func (o mibObject) validInstance(oid []uint32) bool {
	if len(oid) != len(o.last) {
		return false
	}
	prefix := len(o.prefix)
	for i, arc := range oid[prefix:] {
		if arc > o.last[prefix+i] {
			return false
		}
	}
	// Single-arc table indices start at one. An FDB MAC
	// index may end in zero; scalars have exactly the instance .0.
	return o.scalar || len(oid)-prefix != 1 || oid[len(oid)-1] != 0
}

func (v View) values(group Group) ([]mibInstance, bool, Group) {
	switch group {
	case IdentityGroup:
		if v.identityFresh {
			return v.identity, true, 0
		}
		return nil, false, IdentityGroup
	case SystemGroup:
		return v.system, v.systemFresh, SystemGroup
	case PortGroup:
		return v.ports, v.portsFresh, PortGroup
	case BridgeGroup:
		return v.bridge, v.bridgeFresh, BridgeGroup
	case VLANGroup:
		return v.vlan, v.vlanFresh, VLANGroup
	case LLDPGroup:
		return v.lldp, v.lldpFresh, LLDPGroup
	case PVIDGroup:
		return v.pvid, v.pvidFresh, PVIDGroup
	case STPGroup:
		return v.stp, v.stpFresh, STPGroup
	case CounterGroup:
		return v.counters, v.countersFresh, CounterGroup
	default:
		uptime := uptimeInstance
		uptime.Value = v.uptime
		return []mibInstance{uptime}, true, 0
	}
}

func parseOID(name string) []uint32 {
	name = strings.TrimPrefix(name, ".")
	if len(name) > 128*11 {
		return nil
	}
	arcs := make([]uint32, 0, strings.Count(name, ".")+1)
	for part := range strings.SplitSeq(name, ".") {
		arc, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil
		}
		arcs = append(arcs, uint32(arc))
	}
	if len(arcs) < 2 || len(arcs) > 128 || arcs[0] > 2 || (arcs[0] < 2 && arcs[1] > 39) {
		return nil
	}
	return arcs
}

func searchInstances(values []mibInstance, query []uint32, strict bool) int {
	return sort.Search(len(values), func(i int) bool {
		order := slices.Compare(values[i].arcs, query)
		return order > 0 || (!strict && order == 0)
	})
}

func sortedInstances(values []mibInstance) []mibInstance {
	slices.SortFunc(values, func(a, b mibInstance) int { return slices.Compare(a.arcs, b.arcs) })
	return values
}

func identityMIB(device switchclient.Device) []mibInstance {
	description := strings.Join(strings.Fields(device.Brand+" "+device.Model+" "+device.Firmware), " ")
	if description != "" && len(description) <= 255 {
		return []mibInstance{instance(sysDescr, 0, OctetString, description)}
	}
	return nil
}

func systemMIB(info switchclient.SystemInfo) []mibInstance {
	var values []mibInstance
	if settings := info.Settings; settings != nil {
		if settings.Contact != nil && len(*settings.Contact) <= 255 {
			values = append(values, instance(sysContact, 0, OctetString, *settings.Contact))
		}
		if settings.Name != nil && len(*settings.Name) <= 255 {
			values = append(values, instance(sysName, 0, OctetString, *settings.Name))
		}
		if settings.Location != nil && len(*settings.Location) <= 255 {
			values = append(values, instance(sysLocation, 0, OctetString, *settings.Location))
		}
	}
	// The agent represents one switch. Index 1 identifies its chassis,
	// independently of the indices of its interfaces.
	if serial := info.SerialNumber; strings.TrimSpace(serial) != "" && len(serial) <= 32 && utf8.ValidString(serial) {
		const chassisIndex = 1
		values = append(values,
			instance(entPhysicalContainedIn, chassisIndex, Integer, int32(0)),
			instance(entPhysicalClass, chassisIndex, Integer, int32(3)), // chassis(3)
		)
		if firmware := info.Device.Firmware; firmware != "" && len(firmware) <= 255 && utf8.ValidString(firmware) {
			values = append(values, instance(entPhysicalFirmwareRev, chassisIndex, OctetString, firmware))
		}
		values = append(values, instance(entPhysicalSerialNum, chassisIndex, OctetString, serial))
		if model := info.Device.Model; model != "" && len(model) <= 255 && utf8.ValidString(model) {
			values = append(values, instance(entPhysicalModelName, chassisIndex, OctetString, model))
		}
	}
	return values
}

func interfaceMIB(ports []switchclient.InterfaceStatus, indices map[string]int32) []mibInstance {
	values := []mibInstance{instance(ifNumber, 0, Integer, int32(len(ports)))}
	for _, port := range ports {
		index := indices[port.Port]
		values = append(values, instance(ifIndex, index, Integer, index),
			instance(ifType, index, Integer, ethernetCsmacd))
		if len(port.Port) <= 255 {
			values = append(values, instance(ifName, index, OctetString, port.Port),
				instance(ifDescr, index, OctetString, port.Port))
		}
		if port.Description != nil && len(*port.Description) <= 64 {
			values = append(values, instance(ifAlias, index, OctetString, *port.Description))
		}
		if port.Enabled != nil {
			values = append(values, instance(ifAdminStatus, index, Integer, upDown(*port.Enabled)))
		}
		if port.LinkUp != nil {
			values = append(values, instance(ifOperStatus, index, Integer, upDown(*port.LinkUp)))
			if *port.LinkUp {
				speed, duplex := negotiatedLink(port.Negotiated)
				if speed > 0 {
					values = append(values,
						instance(ifSpeed, index, Gauge32, uint32(min(uint64(speed)*1_000_000, math.MaxUint32))),
						instance(ifHighSpeed, index, Gauge32, speed))
				}
				if duplex != 0 {
					values = append(values, instance(dot3Duplex, index, Integer, duplex))
				}
			}
		}
	}
	return sortedInstances(values)
}

func upDown(up bool) int32 {
	if up {
		return 1
	}
	return 2
}

// Negotiated values use rates in Mbps or Gbps, optionally with duplex text.
var negotiatedRate = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*(gbps|mbps|gbe|m|g)?(?:[\s/-]*(full|half)(?:\s+duplex)?)?$`)

func negotiatedLink(text string) (uint32, int32) {
	match := negotiatedRate.FindStringSubmatch(strings.ToLower(strings.TrimSpace(text)))
	if match == nil {
		return 0, 0
	}
	rate, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0, 0
	}
	if strings.HasPrefix(match[2], "g") {
		rate *= 1000
	}
	if rate <= 0 || rate > math.MaxUint32 || math.Trunc(rate) != rate {
		return 0, 0
	}
	var duplex int32
	switch match[3] {
	case "half":
		duplex = 2
	case "full":
		duplex = 3
	}
	return uint32(rate), duplex
}

func uptimeTicks(started, now time.Time) uint32 {
	return uint32(max(now.Sub(started), 0) / (10 * time.Millisecond))
}
