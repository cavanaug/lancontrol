# 0010: TRENDnet IGMP, MLD, and DHCP snooping configuration

Status: Stock UI source and loopback fixtures; no hardware apply or
forwarding qualification.

## Exact profile

The [stock archives and bundle digest in ADR 0008](0008-trendnet-layer2-qualification.md)
cover the TEG-3102WS and TPE-3102WS v1.0R, firmware v1.00.16,
protocol v3.01.347. The driver requires the matched stock bundle and the
existing exact profile. Writes are draft, require a known authenticated
MAC, and are excluded by `--verified-only`. Neither model names alone nor
an adjacent firmware with similar screens qualify other profiles.

## Native operations

| Resource | GET and PATCH evidence |
| --- | --- |
| IGMP | `/api/igmp`, `igmpConfs`. The global form sends `enable` and `reportSuppression` (0–25). The VLAN form sends one `vlan` row with `vlanID`, `enable`, and `versionID` (1–3). |
| MLD | `/api/mld`, `mldConfs`. The global form also sends the existing `mode`. The VLAN form sends one row and accepts version 1 or 2. |
| Multicast groups | The `groupList` from each protocol's own response. In IP mode the parser validates the address family; MLD has two evidenced spellings of `groupIpAddr`. MAC mode reports a multicast MAC. IGMP's stock example puts the MAC in `groupIpAddr`. |
| Multicast fast leave | Each protocol's `port` table contains one numeric `portID` and explicit `fastLeave` bit per physical port. The stock Port Settings form sends `{"port":[{"portID":4,"fastLeave":false}]}` for a single IPv4 or IPv6 port update, through that protocol's PATCH endpoint. The read reports configuration independently of group inventory. |
| DHCPv4 snooping | `/api/system/settings/dhcpsnp`, `dhcpsnpConfs`. The global form sends `enable` and `macVerify`. The VLAN form sends those two existing global bits with one `vlan` row. |
| DHCP trust | `/api/system/settings/dhcpsnp/trustports`, `portStatus`. Update one physical port with `portID` and `State` (`trusted` or `untrusted`). Logical `tN` rows are visible in configuration. |
| DHCP bindings | `GET /api/system/settings/dhcpsnp/bindingList`, `dhcpsnpBindingList`, with `vlanID`, numeric physical `portNo`, `macAddr` and IPv4 `ipAddr`. No binding data is sent by the driver. |

The parsers require native booleans and explicit supported VLAN versions;
they do not substitute UI defaults for missing data. IGMP and MLD group
tables are independent of the configuration readers. Learned groups and
DHCP bindings can change as traffic flows and are not write baselines.
No DHCPv6, binding mutation, logical-port trust write, mode change,
VLAN fast leave, querier, or router-port write is qualified by this increment.

## Apply protection

Preview and apply check the selected scope and staged baseline. Under the
per-device lock, apply verifies identity and rereads the complete policy
and affected VLAN, membership, PVID, link, and LAG state before the
single native PATCH. Protected or non-static VLANs and affected active
links are refused. Enabling DHCP snooping requires a configured trusted
physical member in each affected active snooping VLAN; a trust change
cannot remove the last such member. This is a configuration check, not
proof of DHCP server reachability or forwarding. A PATCH error or
unexpected readback after a PATCH is an uncertain outcome. The driver
does not save the running configuration to flash.

Fast-leave writes verify the physical port and all of its configured
snooping VLAN memberships, including when the global bit is off. The
series guide also describes VLAN-level fast-leave controls, which the
stock Port Settings form does not write. The driver preserves those
fields and verifies the full protocol configuration on readback. The
fixtures do not qualify forwarding behavior when multiple receivers
share a physical port.

## Querier evidence still needed

The IGMP form sends `vlanID`, `querierState` and `queryInterval` (60–600),
plus `responseInterval` (0–25), `startupQueryCounter` (2–5), and
`startupQueryInterval` (15–150). The MLD form sends only `vlanID`,
`querierState` and `queryInterval` (60–600). Neither form writes the
displayed `querierStatus`; IGMP also displays `querierVer` and has a
native `querierIP` value.

The stock bundle substitutes a 125-second interval when the raw
`queryInterval` is zero. For IGMP that same condition substitutes other
fields together (response interval 10, startup count 2, startup interval
31, querier version 3), even though a zero response interval is a valid
form input. The fixture and UI do not establish which raw zeros mean
unset, effective defaults, or deliberately configured values, or whether
the device retains explicit default-valued patches when inactive.
An exact-build readback before and after an authorized change is needed
to distinguish configured timers from operational version, elected
querier, and active router state. A topology with another querier is also
needed to verify the forwarding and election behavior.
