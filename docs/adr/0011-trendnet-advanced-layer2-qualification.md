# 0011: TRENDnet advanced Layer 2 qualification

Status: Exact stock UI evidence and local driver fixtures. Hardware writes,
forwarding, and startup persistence are unqualified.

## Global QoS and MSTP on 3102

The stock TEG-3102WS and TPE-3102WS v1.00.16 images, protocol v3.01.347,
share the bundle qualified in [ADR 0008](0008-trendnet-layer2-qualification.md).

| Resource | Stock protocol | Verified write scope |
| --- | --- | --- |
| Global QoS | `GET/PATCH /api/system/settings/qos`; GET wraps `qosConfs`, PATCH sends the configuration object. | Retain enable, scheduler, trust mode, and every WRR queue weight not changed by the intent. Strict priority sends an empty weight list. WRR uses eight queues with weights 0–128 and explicit `queueID` in the PATCH. Verify the complete global state and unchanged per-port CoS and trust. |
| MSTP region | `GET/PATCH /api/stp`; preserve enable, mode, CIST priority and timers in the native global form. | Require active MSTP mode, read both region fields (using the stock default fields when explicit settings are absent), and verify every instance, configured MST/CIST port setting, and unchanged global timing. |
| MSTP instances | `GET /api/stp/mst`, `POST /api/stp/mst` with one row, `PATCH /api/stp/mst` with one `mstInstance` row, `POST /api/stp/delete_mst` with one ID. | Accept IDs 1–4, unique assignments to existing VLANs, and priority in steps of 4096. Verify the full instance and mapping table, preserved CIST and MST configuration, and the expected scoped creation or removal of MST port rows. VLAN moves spanning instances are separate native operations and have no atomic typed operation. |

Region and instance writes can affect the MSTP region digest. They require
no LAGs and every live physical link to be a configured and operational
forwarding CIST edge. Instance writes also protect management, routed and
voice VLANs and reject active links, LAG members and inconsistent
VLAN/PVID views in the affected VLANs. Queue mappings, MST per-port edits,
STP mode transitions and redundant live topologies need separate qualification.

## Dynamic ARP Inspection on 7124

The [TEG-7124WS v2.0R stock v2.00.12 archive](https://downloads.trendnet.com/TEG-7124WS_v2/firmware/TEG-7124WS_v2.00.12.zip)
identifies protocol v3.01.372. The profile uses 12 physical ports (8 copper,
4 SFP+) and eight LAG slots. Its `/static/js/main.70882c07.chunk.js` bundle
has SHA-256 `39f56fa12e2dbf3d988c2e12238e48c8f2c34735af20ff46d7538b71e583e51a`.
The earlier v2.00.05 demo does not qualify these services.

| Resource | Native GET table | Native PATCH |
| --- | --- | --- |
| `/api/system/settings/dai/vlan` | `daiVlanConfs`, enabled `vlanID` rows | Single-element array of `vlanID` and `vlanState` |
| `/api/system/settings/dai/port` | `daiPortConfs`, every physical `portNo` and `trustEnable` | Single-element array of `portNo` and `trustEnable` |
| `/api/system/settings/dai/validation` | `daiValidConfs`, one object | Single-element array containing all three flags: `srcMacState`, `dstMacState`, `ipState` |

Each intent changes one native scope and verifies all three DAI tables.
VLAN and validation changes require affected VLANs to have no live,
LAG or protected paths. Port-trust changes require an inactive,
unprotected physical port and consistent VLAN membership. This deliberately
limits draft configuration to isolated VLANs and inactive ports; behavior
with live clients, DHCP snooping bindings and static inspection ACLs is
unqualified. DAI profile, entry, logging, and statistics endpoints are outside
this scope. The DAI `ipState` flag validates IP fields in ARP packets; the
stock evidence does not qualify IP Source Guard.

All writes require the exact stock bundle and authenticated identity, share
the existing per-device lock, and are excluded by `--verified-only`.
