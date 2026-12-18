# 0009: Scoped TRENDnet Layer 2 topology configuration

Status: Exact stock UI evidence and local protocol fixtures. Running
configuration, forwarding behavior, and persistence remain unverified on
hardware for these changes.

The original global RSTP scope below is extended by
[ADR 0019](0019-trendnet-rstp-enablement.md), which covers an explicit
transition from disabled MSTP and enablement on the stock TEG-3284WS.

## Evidence and scope

[ADR 0008](0008-trendnet-layer2-qualification.md) identifies the identical
stock UI bundle in the official TEG-3102WS and TPE-3102WS v1.00.16 archives.
The topology driver requires the stock UI match, hardware `v1.0R`, protocol
`v3.01.347`, ten physical ports (two SFP), and eight fixed logical slots.
Draft writes require the qualified session and are excluded by
`--verified-only`.

| Resource | GET and PATCH | Native configuration fields |
| --- | --- | --- |
| Global RSTP | `/api/stp` | `enable`, `protocol`, `globalStpSettings` with `priority` (0–61440 in steps of 4096), `forwardDelay` (4–30 s), `maximumAge` (6–40 s), `helloTime` (1–2 s), and `txHoldCount` (1–10). The GET distinguishes `rstp` and `mstp`. Writes are scoped to the existing RSTP mode and enforce timer relationships. |
| RSTP port | `/api/stp/rstp` | Read all physical and logical rows. PATCH one physical row: `portID`, `enable`, `priority` (0–240 in steps of 16), `pathCost`, `edgePortConf` (`Yes`/`No`), `p2PMacConf` (`Auto`/`Yes`/`No`), and `migrationStart: false`. Writes require a positive path cost up to 200,000,000; the browser's handling of automatic path cost is ambiguous. |
| Loop detection | `/api/lbd` | PATCH `{ "enable": ... }`. The per-port `status` table is operational; the stock form has no per-port setting and does not configure STP Loop Guard. |
| LAG slots | `/api/lag` | PATCH `{ "portTrunkings": [...] }` with all eight slots; each row contains `lagID`, `mode` (`0` disabled, `1` static, `2` LACP), and `memberPorts`. Disabled slots have no members; enabled slots have two to eight unique physical members. Configured members and active members are parsed independently. |
| LACP settings and port timeout | `/api/lag` | Separate PATCH bodies for `systemPriority` (0–65535) and `loadBalanceAlgorithm`, or a one-row `portTimeout` array containing `portNo` and `timeout` (`long`/`short`). Hash algorithms: `src-mac`, `dest-mac`, `src-dest-mac`, `src-ip`, `dest-ip`, `src-dest-ip`, `dest-l4-port`, `src-l4-port`. |

Stock UI evidence does not establish LLDP per-port transmit/receive controls,
per-port LACP active/passive mode, or a plain STP selector. Existing LLDP
global settings and neighbor discovery are separate services.

## Apply protections

Global RSTP, loop detection, and LACP setting changes require all physical
links down and no configured LAG members. RSTP port and LACP timeout
changes are limited to down, unaggregated physical ports outside the
management uplink. This permits setting a port timeout before assigning
the port to a LAG.

The LAG membership form resends every slot, so any active slot or
up/protected member blocks a change. An edited slot and its old and new
members must be outside the management uplink and mirror sessions and
must have consistent default-only VLAN and PVID state. The logical slot
must not be referenced by any VLAN. These restrictions leave operations
that implicitly migrate VLAN or PVID state unqualified. An occupied
slot is disabled by explicitly supplying disabled mode and an empty
member list in the same intent.

Preview sends no PATCH. Apply rechecks the authenticated identity and
layout under the per-device lock, compares configuration and protection
state against fresh reads, and verifies the intended configuration and
affected native tables. A failed native write acknowledgement or a
divergent readback is an uncertain outcome.
