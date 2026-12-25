# Layer 2 model and MIB alignment

This audit covers the shared Go model and qualified services against handoff
§6 (model alignment), §8 (acceptance evidence), and §9 (references). The
method/path API replaces the old machine invocation surface. It should reuse
the types and services in [`internal/switches`](../internal/switches) and
[`internal/switchclient`](../internal/switchclient), including existing
plan/apply, baseline and readback behavior. The human CLI and SNMP daemon
consume those services directly. The [OpenAPI 3.1 contract][openapi] describes
the process API; the [SNMP adapter](../internal/snmpadapter) owns OIDs, wire
types, and agent-local indices.

**How to read the tables:** R is a typed read; W is a typed write on the
qualified profile, field and target. A nil `Services` binding is unavailable;
a failed write probe (`WriteCapabilityError`) is different from unavailable
support. An advertised operation may still be rejected for a specific target
or live state. MIB access declarations do not establish driver support or
native SET support. The daemon is currently read-only. See the
[support matrix](supported-devices.md), [cross-driver qualification](adr/0013-layer2-cross-driver-qualification.md)
and [SNMP coverage](snmpd.md#refresh-and-mib-coverage).

## VLANs and port VLAN policy

Sources: [`VLAN`, `PortVLAN`, and `Services`](../internal/switches/switch.go),
[`Interface`, `VLANIntent`, `InterfaceIntent`, and `VLANMode`](../internal/switches/automation.go),
[`VLANs`, `Interfaces`, and `ValidateMutation`](../internal/switchclient/client.go),
[`StaticVLANs`](../internal/switchclient/static_vlan.go);
[Q-BRIDGE-MIB §5][q-bridge] and [IEEE 802.1Q][dot1q].

| Shared field | Type, scope and access | Alignment and decision |
| --- | --- | --- |
| `VLAN.ID` (`vlan_id`) | `int`, unitless VID, device-local row key; R, selected at create/delete, immutable on update | Keep IEEE VID `1`–`4094` for this resource. Zero is not a VLAN resource ID; 4095 is reserved. The MIB `VlanIndex` can also describe agent-local VLANs outside this range. Profile write ranges and reserved VIDs are stricter in some drivers. |
| `VLAN.Name` | `string`, per VID; R/W where qualified | Semantically `dot1qVlanStaticName` for known static rows. Keep profile character, length, and clearing rules; the common intent requires a name on create and rejects an explicit empty name on create/update. |
| `VLAN.Tagged`, `VLAN.Untagged` | `[]string`, sets of device-local interface IDs per VID; tagged is R/W where qualified, untagged is read-only in the public API | Keep disjoint sets. For a complete observation, egress is their union and tagged equals egress minus untagged. An omitted `tagged_ports` preserves the set, and explicit `[]` requests clearing it subject to driver constraints. Two views of membership must agree for the same observation. |
| `PortVLAN.Port`, `Interface.Port` | `string`, stable device-local interface key; R/selector | The Q-BRIDGE port policy table uses bridge-port numbers. Keep device labels and let SNMP map them; a logical port may be a VLAN member where the profile supports it. |
| `PortVLAN.PVID`, `Interface.PVID` | `int` in the port policy row; `*int` in automation view and write intent; VID per interface, R/W where qualified | `dot1qPvid` classifies admitted untagged and priority-tagged (VID 0) ingress frames. It is independent of egress tagging. Preserve unknown; `InterfaceFromPort` always takes the address of `PVID`, so a source using zero for unavailable needs handling before it becomes a reported PVID. |
| `PortVLAN.Admission`, `Interface.Admission` | `string`; `*string` write intent; per interface, R/W where qualified | Normalized values are `all`, `tagged-only`, `untagged-only`; unrecognized or unreported input normalizes to empty/omitted. RFC 4363 defines `admitAll` and `admitOnlyVlanTagged` (the latter discards both untagged and priority-tagged frames). Keep `untagged-only` as a profile-supported mode and verify priority-tag behavior before claiming equivalence to a standard mode. |
| Ingress filtering | No shared field or intent; native RPC row has an optional value | `dot1qPortIngressFiltering` is an independent Boolean: reject ingress classified to a VLAN that does not include this port. RPC parses it and preserves it during qualified admission writes; the family adapter drops it from `PortVLAN`. Expose it as a separately qualified optional read; existing read/preserve evidence does not qualify a setter. |
| Forbidden membership and provenance | No shared fields distinguishing forbidden, absent, static, effective, or incomplete membership | `dot1qVlanForbiddenEgressPorts` is separate from static egress/untagged lists. `dot1qVlanCurrentTable` reports effective egress and untagged membership, including dynamic registrations where present. Keep these distinctions where known. Generic `VLANs` is a driver inventory view; the separately qualified RPC `StaticVLANs` path feeds the daemon's static projection. |
| `PortVLAN.Isolated`, `Interface.Isolated` | `*bool`, per interface, R/W where independently qualified | Keep as port isolation/protected-port membership. It is neither VLAN ingress filtering nor a per-VLAN forbidden flag and does not describe arbitrary isolation groups. |
| `VLANMode.Mode`, `VLAN1Members`, `PVIDs` | `string`, `[]string` of interface IDs, `map[string]int` of VIDs; device scope | Scoped mode transition (`802.1q`/`none`) with typed intent and state checks on supported profiles. It is distinct from per-port admission and per-VLAN row lifecycle; retain the driver's transition guards. |

`VLAN`/`PortVLAN` bind reads; `VLANWrite`/`InterfaceWrite` bind machine
mutations. The staged console's `VLANEdit`/`PortEdit` are separate.
The existing client coerces nil VLAN member slices to `[]`. That is safe only
where the driver established complete membership. Derive the port-centric
`tagged_vlans`/`untagged_vlans` view from the same authoritative keys and
egress observation as the VLAN view; a missing member in an incomplete table
does not establish absence. When a profile reads several native tables, verify
agreement where possible rather than promising an atomic snapshot. For example,
NETGEAR cross-checks per-interface tagging against the VLAN table's named
members ([`netgear/read.go`](../internal/drivers/switching/netgear/read.go)).
The RPC driver rechecks and preserves native ingress filtering in
[`state.go`](../internal/drivers/switching/trendnetrpc/state.go) and
[`write.go`](../internal/drivers/switching/trendnetrpc/write.go);
[`trendnet.go`](../internal/drivers/switching/trendnet.go) projects the policy.

Retain profile-specific PVID/untagged constraints and preserve other VLAN
policy on edits. For example, several writers require existing untagged
membership before setting a PVID; on TRENDnet RPC adding an untagged member
can move PVID and old untagged membership. NETGEAR blocks membership rewrites
for dynamic or forbidden members. GS324T has fixture-qualified tagged
membership changes on existing eligible LAGs, distinct from logical untagged
or PVID writes. See [profile write restrictions](automation.md#supported-profiles).
Access/trunk/hybrid can be derived when meaningful. Those labels cannot
replace ingress classification, filtering, admission, or egress tagging.

## Interfaces

Sources: [`PortStatus` and `SFPModule`](../internal/switches/switch.go),
[`Interface`](../internal/switches/automation.go),
[`Interfaces`](../internal/switchclient/client.go),
[`InterfaceStatus`](../internal/switchclient/layer2.go);
[IF-MIB][if-mib], [EtherLike-MIB][etherlike] and [BRIDGE-MIB][bridge].

| Shared field | Type, scope and access | Alignment and decision |
| --- | --- | --- |
| `Interface.Port`, `PortStatus.Port` | `string`, device-local row key; R/selector | Comparable to a local name (`ifName`), not necessarily the native SNMP `ifName` string. Keep opaque identifiers such as `g3`, `l1`, `t8`, `po1` or `1/0/7`; resolve exact reads through the same IDs as collections. The appliance, bridge and SNMP numbering scopes are independent. |
| `Enabled`, `Admin` | `*bool`, separate diagnostic `string`; per interface, R, W for `Enabled` where qualified | `ifAdminStatus` up/down correspond where the Boolean is known; testing and other textual values are not Boolean states. Keep configured enablement and preserve absence separately from false. |
| `LinkUp` | `*bool`, per interface, R | An observed link corresponds to a subset of `ifOperStatus` (up/down); the Boolean cannot describe dormant, lower-layer-down, testing or other states. Neither administrative enablement nor a missing observation supplies a link state. |
| `Description` | `*string`, per interface, R/W where qualified | Operator alias, closest to `ifAlias`, rather than `ifDescr`. Nil is unreported; explicit `""` is an empty alias. Profile validation controls limits and clearing. A native agent that falls back to the port name is a separate observation. Logical aliases may be native or a guarded projection from member descriptions. |
| `Speed`, `Negotiated` | `string`, configured link setting vs observed rate/duplex text, per interface, R in current intents | Configuration can be `Auto` or forced mode. `ifSpeed` (bps) and `ifHighSpeed` (millions of bps) are bandwidth estimates, not configuration. The daemon projects recognized negotiated rates of up links and applies protocol width limits. Add optional typed configured mode/rate and negotiated bps/duplex only from sources establishing those meanings. |
| `FlowControl`, `ActiveFlow` | `string`, per interface, R | Preserve configured and operational pause information separately. These display values do not establish independent RX/TX pause or a full EtherLike-MIB pause capability/status mapping. |
| `SFPModule` | `uint8` enum in `PortStatus`, string projection in `switchclient.InterfaceStatus`; per interface, R | Keep confirmed `empty` separate from unknown and preserve `fiber`, `rj45`, `dac` when reported. This is media/absence evidence, not a replaceable-module inventory or a per-port MTU. |

`Interfaces` uses port VLAN policy and status joined by label, or the
profile's `Inventory`. The API's `InterfaceDetails` read adds description
and status evidence and logical rows from `InterfaceDescRead` where
qualified. `InterfaceStatus` still reads `Status` independently.
Keep these capabilities independent:
missing PVID must not imply missing interface, and logical description read
or write must not imply logical counters, status, or port-policy writes.
Typed kind, physical attachment, and logical relationships are not universal.
`InterfaceIntent.Force` is a guarded description-only operation option, not
interface configuration. See [`lag_description.go`](../internal/switches/lag_description.go)
and the adapter's [index reservations](../internal/snmpadapter/indices.go)
and [bridge-port mapping](../internal/snmpadapter/topology.go).

## Interface and Ethernet counters

Sources: [`PortCounters`](../internal/switches/switch.go),
[`TrafficDirection`](../internal/switches/counters.go),
[`InterfaceCounters` and `InterfaceTrafficCounters`](../internal/switchclient/layer2.go),
[`snmpadapter/counters.go`](../internal/snmpadapter/counters.go);
[IF-MIB][if-mib] and [EtherLike-MIB][etherlike]. These are read-only cumulative
counts indexed by interface ID and direction in the model, `ifIndex` in SNMP.

| Shared field | Type and units | Alignment and decision |
| --- | --- | --- |
| `Port`, `Link` | `string` ID and optional link text | `Link` is descriptive context, not a timestamp, an `ifOperStatus` enum, or a continuity marker. |
| `TXGood`, `TXBad`, `RXGood`, `RXBad` | `uint64`, legacy native packet totals | Retain documented profile semantics. Good is not unicast or octets; bad is not necessarily an IF-MIB error total, discard total, or Ethernet FCS count. Bare integers cannot encode field absence; storage width does not establish native wrap width. |
| `Traffic.In`, `Traffic.Out`, `Octets`, `HCOctets` | Optional `*TrafficCounters`, two directional records, `*uint32` low value and `*uint64` native HC value, octets | Closest to `ifIn/OutOctets` and `ifHCIn/OutOctets` only with qualified counting scope. Preserve explicit zero, native width and missing values. Do not promote a wrapping 32-bit sample to a high-capacity series. |
| `Unicast`, `NonUnicast`, `Multicast`, `Broadcast` | `*uint32`, packet counts by direction and class | Separate class counters; non-unicast is the combined class where reported, not an additional class to add. IF-MIB inbound delivery and outbound transmission-request semantics can differ from native wire totals. No HC packet fields today. |
| `Errors`, `Discards` | `*uint32`, packets by direction | Errors count packets affected by errors; IF-MIB discards count eligible packets discarded without an error preventing delivery/transmission. Keep separate. Qualified native error totals may be projected modulo 2³² by `TrafficErrorTotals`; this is a presentation limit, not evidence of the native width. |

`Counters` alone establishes native totals where offered; `TrafficCounters`
and `CounterDiscards` qualify more measurements, not the presence of every
field on every read. TRENDnet stock REST reports richer fields, while the
matched RPC statistics table provides 32-bit data without qualified HC octets
or separate multicast/broadcast. NETGEAR web summaries qualify packet errors;
the detailed native octet path is not established. OpenWrt DSA Linux netdevice
errors/drops are scoped to that interface; hardware-offloaded traffic need
not appear there. HRUI/SODOLA's legacy good/bad table remains useful as
reported. See [counter profiles](snmpd.md#interface-traffic-measurements).
Neither generic errors nor totals establish EtherLike FCS, alignment or
collision counts; last counter discontinuity and last link change are absent.

## Forwarding database

[`MACEntry`/`MACReader`](../internal/switches/switch.go) (`MAC` service) provides
R `Address` (`string`, MAC address), `Type` (`string`, optional native
classification), `Port` (`string`, interface ID) and `VLAN` (`int`, optional
VID; zero omitted). Preserve multiple observed locations/scopes; do not use
MAC alone as a unique API row key. For the [BRIDGE-MIB][bridge] learned table
the adapter deliberately collapses rows by MAC, only projecting explicitly
learned/dynamic unicast entries on known bridge ports. A valid projected port
can differ from the native agent's chosen port when several locations are
valid. [Q-BRIDGE-MIB][q-bridge] keys `dot1qTpFdbTable` by filtering database
ID and MAC; multiple VIDs can share a filtering database. The shared type has
no FID or VID-to-FID mapping; a missing VID is not VLAN 1. Keep this a read of
reported entries; static forwarding policy, aging controls, table completeness
and FDB flush have no shared setter here. See
[`bridgeFDBMIB`](../internal/snmpadapter/topology.go) and
[profile evidence for OpenWrt and TRENDnet MAC reads](adr/0013-layer2-cross-driver-qualification.md).

## System and management identity

Sources: [`Identity`](../internal/switches/switch.go),
[`SystemInfo` and `SystemSettings`](../internal/switches/system.go),
[`switchclient.Device`](../internal/switchclient/client.go) and
[`snmpadapter/target.go`](../internal/snmpadapter/target.go); [SNMPv2-MIB][system].
All are scoped to one connected device (SNMP system objects are scalars).

| Shared field | Type, units and access | Alignment and decision |
| --- | --- | --- |
| `Device.Brand`, `Model`, `Hardware`, `Firmware`, `Boot`, `Draft` | Strings for authenticated identity/revisions; `bool` for profile qualification, R | Preserve distinct revisions and evidence status; `Draft` is tool metadata. These do not by themselves provide `sysObjectID`. Device identity is available independently of the optional `SystemInfoRead`. |
| `ProductName`, `Description`, `ObjectID`, `ProtocolVersion` | Optional strings, R | Product and native protocol version are separate from configured name. Description is comparable to `sysDescr`; the daemon can construct an authenticated identity description, so equality is not guaranteed. `ObjectID` is a reported native system identification OID, not an API resource ID; preserve it as optional evidence. |
| `BaseMAC`, `SerialNumber` | Optional strings, R | Chassis identity attributes. Base MAC need not be any individual interface MAC, bridge ID or LLDP Chassis ID. Serial is chassis evidence, not component inventory. |
| `UptimeSeconds` | `*uint64`, reported seconds, R | Keep device uptime. SNMP `sysUpTime` is time since the network management portion was reinitialized, in hundredths of a second; the daemon uses its own target start. Compare the respective clocks, not the numeric values. |
| `TotalMemoryBytes`, `FreeMemoryBytes`, `AvailableMemoryBytes`; `CPUUtilizationPercent` | Optional `*uint64` bytes and `*float64` percent, R | Useful device telemetry with no direct system-group equivalent. Free and available memory are separate. Do not infer sampling window, precision, or missing values. |
| `Settings.Name`, `Location`, `Contact` | Optional `SystemSettings` and `*string` fields, R/W separately per field | Close to `sysName`, `sysLocation`, `sysContact`. Distinguish absent from explicitly empty. `WritableSystemSettings()` supplies the write mask, independent of native scalar presence. GS324T native scalar reads do not qualify a typed metadata writer. |

Management IPv4/IPv6 use separate typed services. `ManagementIPv4Plan`
supports preview only through `Connection.Mutate`; it does not qualify an
apply. The IPv6 view keeps configured and effective gateway separate.

## LLDP

Sources: [`Neighbor`](../internal/switches/switch.go),
[`LLDPLocal`, `LLDPConfig`, `LLDPIntent`](../internal/switches/lldp.go) and
[`lldpMIB`](../internal/snmpadapter/topology.go); [IEEE 802.1AB / LLDP-MIB][ieee-mibs].
`LLDP`, `LLDPLocal`, `LLDPRead` and `LLDPWrite` are separate bindings.

| Shared field | Type, scope and access | Alignment and decision |
| --- | --- | --- |
| `Neighbor.LocalPort`, `RemotePort`, `ChassisID` | Strings, local interface reference plus remote TLV identifiers, R | LLDP remote table uses time mark, local port number and remote index in the classic MIB. Several neighbors can share a local port. The Go strings lack identifier subtypes, raw ID representation, and age/index data. Keep the discovery list; do not invent durable neighbor IDs or remote SNMP rows. |
| `Neighbor.SystemName`, `SystemDescription`, `ManagementAddresses` | Strings and `[]string` per remote observation, R | Preserve optional advertised labels and addresses; a management address is not necessarily the current reachable endpoint. Full SNMP projection needs explicit address subtype/representation. |
| `LLDPLocal.ChassisID`, `SystemName`, `SystemDescription`; local and remote `SupportedCapabilities`, `EnabledCapabilities` | Strings and `[]string` capability labels, device/local or remote observation, R | Keep supported and enabled separate. Present slices can be empty, but current `omitempty` projections lose the distinction with missing. The daemon projects qualified local text and recognized capability bits, not remote neighbors or chassis-ID subtype. |
| `LLDPConfig.Enabled`, `AdvertisementIntervalSeconds`, `HoldMultiplier`, `ReinitDelaySeconds`, `TransmitDelaySeconds` | Device-wide `bool`, `int` seconds, `int` unitless multiplier; R; only enabled, interval and multiplier in the typed W intent | Corresponding MIB timing knobs do not imply independent per-port TX/RX administrative control. The hold multiplier is not a duration. Global writes on exact TRENDnet stock profiles require the draft-write gate; no implied delay or per-port setter. |

## Link aggregation

Sources: [`LAG`](../internal/switches/switch.go),
[`AggregateFromLAG`](../internal/switches/automation.go),
[`LinkAggregationConfig`](../internal/switches/topology.go) and
[scoped TRENDnet topology](adr/0009-layer2-topology.md); [IEEE 802.1AX][dot1ax]
and [IEEE8023-LAG-MIB][ieee-mibs].

| Shared field | Type, scope and access | Alignment and decision |
| --- | --- | --- |
| `LAG.ID`, `Name`, `Mode`, `LogicalPort` | Strings per group, R; ID selects a configuration slot where supported | Group ID, display name and logical interface ID can differ. `Aggregate` retains ID and mode but drops name and logical interface association. Preserve that relation where qualified; the aggregate and members map through IF-MIB for LAG-MIB, not through group slot numbers. |
| `Members`, `ActiveMembers` | `[]string` of interface IDs, R; active list becomes optional `*[]string` in `Aggregate` | Keep configured vs operational membership, especially when no member is forwarding. Preserve unknown active membership separately from an observed empty list. Configured membership is not actor/partner collecting or distributing state. |
| `LAGSlot.ID`, `Mode`, `Members` | `string`, `LAGMode` (`disabled`, `static`, `lacp`), `[]string`; R, W mode/members on an eligible slot | `LAGConfigRead` includes disabled slots. `LAGConfigWrite` edits mode or membership on qualified builds; fixed slots are not evidence for arbitrary resource creation/deletion. |
| `LACPSettings.SystemPriority`, `LoadBalanceAlgorithm`; `LACPPortConfig.Port`, `Timeout` | Device-wide `int` priority (`0`–`65535`) and `string` hash policy; member port ID and `long`/`short` enum. R and separately qualified W | LACP priority and timeout have standard meanings; hash choices are a device policy. The typed timeout is not active/passive negotiation mode. Actor/partner identities, keys and protocol state need evidence before mapping. |

GS324T has previous hardware evidence for configured and active group reads,
not a LAG configuration writer. TRENDnet REST slot, LACP and timeout writes
are stock-bundle/fixture scoped and gated; RPC logical-description changes do
not edit slot membership. The daemon has no LAG MIB projection today.

## Spanning tree

Sources: [`STPStatus`, `STPPort`](../internal/switches/switch.go),
[`RSTPConfig`, `RSTPPortConfig`, `BPDUPassthroughPort`](../internal/switches/topology.go),
[`MSTP`](../internal/switches/advanced_services.go);
[BRIDGE-MIB][bridge] and [IEEE 802.1Q / IEEE8021-MSTP-MIB][ieee-mibs].

| Shared field | Type, scope and access | Alignment and decision |
| --- | --- | --- |
| `STPStatus.Enabled`, `Version`, `Priority`, `MaxAge`, `Hello`, `Forward` | Bridge-wide `bool` and diagnostic strings, R; the last three report timers in profile text | Keep operational or diagnostic text distinct from typed config. The BRIDGE-MIB distinguishes current, root-derived timers and configured bridge timers; SNMP timer units are hundredths of a second. Do not assume the provenance or unit of an arbitrary driver string. |
| `BridgeID`, `RootBridgeID`, `RootPort`, `RootPathCost` | Strings for bridge identifiers and local interface reference, `*uint32` unitless path cost, bridge-wide R | Preserve local vs designated root ID; an IEEE bridge ID includes priority/system-ID extension and an address, not just a MAC. The daemon projects a valid root identifier, mapped root port and representable cost when known. |
| `STPPort.Port`, `State`, `Role`, `PathCost`, `Priority`, `P2P`, `Edge` | Strings (interface key, state/role, cost/priority and topology flags), R | Forwarding state and topology role differ. Legacy BRIDGE-MIB port states are narrower than newer RSTP/MSTP diagnostics. Do not substitute a role, port configuration, or guessed units for the reported state. |
| `RSTPConfig.Enabled`, `Protocol`, `Priority`, `ForwardDelaySeconds`, `MaxAgeSeconds`, `TransmitHoldCount`, `HelloTimeSeconds` | Device `bool`, `string`, integer priority, three integer timers in seconds, integer transmit hold count. R/W with separate bridge/protocol gates | Preserve config independent of operational status. `RSTPConfigWrite` does not imply every timing field or mode transition (`RSTPBridgeWrite`, `RSTPProtocolWrite`). |
| `RSTPPortConfig.Port`, `Enabled`, `Priority`, `PathCost`, `Edge`, `PointToPoint` | `string`, `*bool`, two unitless `int`s, `bool`, `auto`/`yes`/`no` enum, R/W where qualified | Keep administrative edge and point-to-point settings separate from operational flags. The meaning and writability of automatic path cost need profile evidence; zero is not a universal setter. |
| `MSTP.Enabled`, `Protocol`, `Region`, `Instances` | Device `bool` and `string`; optional region name/revision (`string`/`int`); rows keyed by MST instance `int` with VID `[]int` and priority `int`, R | Region and instance configuration have separate W bindings. VLAN-to-instance assignments are not instance topology, root or per-port forwarding state. |
| `BPDUPassthroughPort.Port`, `Enabled` | Interface `string` and `bool`, R/W where qualified | Separate native feature. It is not an STP forwarding state; standalone loop detection is also separate from STP Loop Guard. |

Keep exact write guards and evidence from
[TRENDnet RSTP enablement](adr/0019-trendnet-rstp-enablement.md). Some transitions
were exercised on the exact stock switches under maintenance; broader
timer/port/region writes and reverse transitions require their own
qualification. `--verified-only` exclusions still apply.

## PoE

Sources: [`PoEConfig`, `PoEPort`, `PoEIntent`](../internal/switches/physical_services.go),
[`trendnetrest/client.go`](../internal/drivers/switching/trendnetrest/client.go)
and [`physical_services_poe.go`](../internal/drivers/switching/trendnetrest/physical_services_poe.go);
[POWER-ETHERNET-MIB][poe] and IEEE 802.3. The shared row uses a physical
interface ID; the MIB indexes by PSE group and port within group. Those are
separate index spaces.

| Shared field | Type, units and access | Alignment and decision |
| --- | --- | --- |
| `Enabled`, `OperationalEnabled`, `Status` | Configured and effective `bool`s, native detection/status `string`; R, W for `Enabled` only | `Enabled` aligns with PSE admin enable. Effective enablement does not establish power delivery. Normalize status to PSE detection values only after proving equivalence. |
| `PowerLimitMode`, `PowerLimitWatts`, `PowerDrawWatts` | Mode `string`, limit `int` watts, observed `float64` watts, R; qualified W for manual whole-watt limit | Keep measured draw distinct from configured limit and PSE group nominal power/consumption. A qualified limit edit selects manual mode; there is no shared intent to reset to auto. No group budget/consumption field is exported here. |
| `Priority`, `ScheduleProfile` | Native `int` priority, optional `string` schedule name; R, qualified W for priority only | TRENDnet uses low/medium/high/critical (`0`–`3`); RFC 3621 uses critical/high/low with different numeric assignments. Do not cast. Keep schedule as a scoped extension; preserve its assignment on unrelated edits. |

PoE services require matched stock board and layout evidence. Read paths for
TPE-3102WS and TPE-3524S/SF are distinct from the draft-gated fixture writer
on the TPE-3102WS. POWER-ETHERNET-MIB is not served by the adapter. Detection
class, fault counters, PSE group mapping and delivered power on hardware
need their own evidence. See [physical service qualification](adr/0012-trendnet-physical-services.md).

## ENTITY and RMON

- **[ENTITY-MIB][entity].** `SystemInfo.SerialNumber` and authenticated model
  and firmware are read-only chassis fields today. The adapter can project
  one chassis at its own index `1` when a valid serial is known. `Inventory`
  is VLANs, interfaces and LAGs; it does not establish `entPhysicalTable`
  containment, slots, transceiver inventory, fans, PSUs, sensors, FRU status
  or component-to-interface associations. Future reads should use stable
  device-local component identities, parent references and optional typed
  attributes backed by discovery. No component or asset metadata writer is
  qualified.
- **[RMON-MIB][rmon].** The shared counter rows represent interface
  measurements, not probe sessions or `etherStatsIndex` rows referencing
  `ifIndex`. RMON octets include bad frames and FCS but exclude framing bits;
  drop *events*, packet-size buckets, CRC/alignment counts and probe history
  are independent observations. No typed RMON service provides these or
  history, alarm/event configuration or capture. Keep RMON deferred until
  sources establish the actual measurements and observation scope.

## Replay and hardware evidence (handoff §8)

The existing [differential harness](../internal/snmpcompare) compares native
SNMP, direct typed driver reads via `switchclient`, and daemon SNMP. It maps
each agent's indices independently. On dynamic fields it checks sample
times and state; counter deltas use two samples and an enclosing driver
interval. An incomplete walk may yield usable individual GETs without
qualifying walk behavior. Idle counters, ambiguous wraps/resets and excess
sample skew are inconclusive. See [collector and reference results](snmpd.md#three-path-hardware-qualification).

| Profile | What existing data supports | Limit of that evidence |
| --- | --- | --- |
| TEG-3102WS v1.0R `v1.00.16` | Previous live native direct GETs mapped 10 ports; basic type, admin/link state and active link rates matched. Sanitized hardware replay checks port `2` admin/rate match and alias inconclusive. Synthetic replay checks port `9` `ifHighSpeed`. | Native walk timed out; direct GET recovery is partial. Native aliases can show port labels where the driver reports an empty description. |
| TEG-3284WS `1.00.003` / boot `2.00.001` | Previous live `core_observed`: 28 ports mapped, type/admin/link/alias matched. Sanitized replay retains port `11` native `ifSpeed` 1 Gbps versus 2.5 Gbps from `ifHighSpeed`, driver and daemon; `ifSpeed` is inconclusive. Synthetic replay covers VLAN 12 untagged membership and a learned FDB case. | The rate discrepancy is a field-level mismatch, not a reason to substitute configured speed. Synthetic VLAN/FDB matches do not qualify the newer projections on hardware. |
| NETGEAR GS324T `1.0.0.43` / boot `B1.0.0.5` | Previous live `core_observed`: all 26 physical ports mapped, core walks checked. Sanitized replay retains `g3` alias match and expected bridge-map difference (native ifIndex 3, daemon ifIndex 20). Synthetic replay checks `g1` alias and unsupported daemon remote LLDP. | Agent-local numbering differences are expected. A successful walk or alias replay does not qualify logical interface MIB rows, VLAN or neighbor coverage. |

[`TestReplayIndependentReferenceShapes`](../internal/snmpcompare/compare_test.go)
asserts selected outcomes for both synthetic and sanitized hardware-derived
files in [`testdata`](../internal/snmpcompare/testdata); both report
`evidence: "replay"`. Existing live runs predate the newer daemon's PVID,
static VLAN name, STP, duplex and chassis additions and do not qualify
counter deltas, current VLAN membership, VLAN-aware FDB or remote LLDP.
Driver protocol fixtures establish parser, request, plan and simulated
readback behavior for their exact capture. TP-Link JetStream emulator replay
does not establish live authentication or writes. The new process API JSON
is a fourth observation; neither the existing harness nor this audit
qualifies it on hardware.

## Actionable model gaps

1. **Preserve VLAN read presence.** Distinguish complete empty sets from
   unknown or partial member lists before coercing nil collections. Track
   configured versus effective source and forbidden membership only when
   reported. Derive the port view from the same normalized VLAN membership.
   Preserve independent PVID, admission and isolation; handle unreported
   PVID before serializing a pointer to a zero-value row. Add optional ingress
   filtering read metadata once the known native value can be carried
   through the shared type. Omit its write until separately qualified.
2. **Represent interface identity across service joins.** Preserve a common
   ID when only status or logical descriptions are available. Retain
   qualified logical LAG interface associations instead of deriving them
   from slot ID, list position, or SNMP index. Keep configured and negotiated
   rates distinct and add optional bps/duplex values only with qualified
   parsing. Use field-specific rejection where a bound interface writer
   lacks an operation; a read value is not a setter.
3. **Keep counter semantics and continuity.** Carry native width, counting
   scope and discontinuity evidence where available, including optional
   high-capacity packet counts. Use a lossless representation through the
   JSON contract for `uint64` (including values beyond exact binary64
   integer precision). Preserve observed zero separately from absent and do
   not synthesize Ethernet-specific series from generic counts.
4. **Fill topology and hardware gaps with source evidence.** Prioritize FID
   and VID-to-FID relationships for VLAN-aware FDB, LLDP identifier subtypes
   and per-port observations, and LAG actor/partner and MST instance state.
   Defer PSE group/priority normalization, component containment and RMON
   until exact sources qualify them. Existing scoped reads remain useful.

For §8, compare path responses with their typed inputs using fake or replay
backends: exact and collection identity (including encoded slashes),
omitted versus zero/false/empty and rejected null fields, consistent VLAN/port
membership with independent PVID and tagging, profile constraints, and
dry-run/no-op/conflict/verified/uncertain outcomes. Hardware comparison of
the fourth path remains unverified; separate observation-level matches,
expected differences, unsupported fields and inconclusive samples.

[q-bridge]: https://www.rfc-editor.org/rfc/rfc4363
[bridge]: https://www.rfc-editor.org/rfc/rfc4188
[dot1q]: https://www.ieee802.org/1/pages/802.1Q.html
[if-mib]: https://www.rfc-editor.org/rfc/rfc2863
[etherlike]: https://www.rfc-editor.org/rfc/rfc3635
[system]: https://www.rfc-editor.org/rfc/rfc3418
[ieee-mibs]: https://1.ieee802.org/mib-modules/
[dot1ax]: https://1.ieee802.org/tsn/802-1ax-2014/
[poe]: https://www.rfc-editor.org/rfc/rfc3621
[entity]: https://www.rfc-editor.org/rfc/rfc6933
[rmon]: https://www.rfc-editor.org/rfc/rfc2819
[openapi]: https://spec.openapis.org/oas/v3.1.0
