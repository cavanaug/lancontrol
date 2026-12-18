# 0008: TRENDnet 3102 Layer 2 configuration qualification

Status: Initial configuration reads confirmed on TEG-3102WS; writes passed
local fixtures. Traffic behavior and writes have not been qualified on hardware.

## Evidence

The [TEG-3102WS v1.00.16 stock archive](https://downloads.trendnet.com/TEG-3102WS/firmware/TEG-3102WS_fw_v1.00.16.zip)
identifies protocol `v3.01.347`. Its `/static/js/main.3a004a2c.chunk.js`
matches the exact lab device's public bundle and the
[TPE-3102WS v1.00.16 stock archive](https://downloads.trendnet.com/TPE-3102WS/firmware/TPE-3102WS_fw_v1.00.16.zip),
SHA-256 `f68d4e5ce170688cea6bd13757fb9ce47747b342c058a7395ffa1a20761156e0`.
The [series guide](https://download.trendnet.com/TEG-3102WS/UG/Multi-Gig_Web_Smart_Switch_Series_Users_Guide_072425.pdf)
describes the operator controls. Matching a bundle confirms what the browser
sends. It does not qualify persistence, forwarding behavior, or support for
an adjacent firmware.

## Initial read/write coverage

| Phase | Scope | Evidence and apply behavior |
| --- | --- | --- |
| 1 | Global LLDP enable, advertisement interval, hold multiplier | `GET/PATCH /api/lldp`; preserve and verify reinitialization and transmit delays. Neighbor inventory is a separate existing native read. |
| 2 | Ingress broadcast, unknown multicast, and unknown unicast storm rates | `GET/PATCH /api/ports/stormcontrol`; native rates are multiples of 16 kbps up to 10,000,000 kbps, and zero disables the limiter. Send one physical port row and verify the full rate table. |
| 3 | Physical port isolation | `GET/PATCH /api/ports`; send the native `isolation` bit. Reuse the VLAN, management uplink, physical link and LAG protections used for interface writes. |
| 4 | Per-port default CoS, with current trust state visible | `GET/PATCH /api/system/settings/qos/ports`; the GET uses `portID`, PATCH uses `portNo`. Preserve trust and verify the full CoS table. Trust mode is not editable through this resource. |

Writes require the matched stock bundle, exact model/firmware/protocol and
authenticated MAC identity. The TEG-3102WS keeps its existing verified profile
for previously qualified functions; `--verified-only` hides these new writes.
The TPE-3102WS profile remains a draft. Current tests simulate native apply
and readback. On the lab TEG-3102WS, all four configuration reads and
dry-runs succeeded with identical before/after configuration. The
verified-only snapshot advertised the reads and excluded the four new write
flags. LLDP local identity and the neighbor table also read successfully.
LAG inventory agreed with `snapshot`; simulated groups exercise configured
versus active member reporting, including a known empty active list.
The switch-wide jumbo-frame limit was also read and validated through the
JSON contract. A CoS write that unexpectedly changes the physical port
table's `802_1p` field is uncertain until the relationship is qualified.
No live configuration was changed in this increment.

## Remaining qualification

This section describes the original increment's backlog. Later exact-profile
fixture implementations are recorded in [topology](0009-layer2-topology.md),
[traffic control](0010-trendnet-traffic-control-qualification.md),
[advanced Layer 2](0011-trendnet-advanced-layer2-qualification.md), and
[physical services](0012-trendnet-physical-services.md). Those ADRs supersede
the implementation status below.

- **Topology:** LLDP per-port TX/RX and MED have no evidenced controls on this
  profile. Global STP/RSTP and standalone loop protection can change forwarding.
  Qualify separately with a redundant lab topology. The exact build offers
  RSTP and MSTP modes; it does not expose a plain STP mode selector. Native LAG
  writes replace eight fixed slots, so verify the whole table and affected
  physical/logical VLAN and PVID state. The form does not expose LACP
  active/passive modes.
- **Traffic:** Native IGMP/MLD global, VLAN, fast-leave, querier and router-port
  forms are present. Prove configuration and operational readback separately;
  the UI uses defaults for raw zero values and has inconsistent MLD group IP
  field casing. DHCP snooping exposes global enable/MAC verification, scoped
  VLAN flags, port trust, and bindings. Verify trusted-path protection and
  actual lease forwarding before qualifying changes. No DHCPv6 capability
  was established.
- **Physical:** Mirroring sends all sessions and controls destination ingress
  independently of RX/TX source lists. The jumbo-frame form is switch-wide,
  uses asynchronous completion, and can flap links. PoE needs a PoE-capable
  board and separate verification of schedules, power limits, and delivered
  power. Do not infer PoE from the shared software image.
- **Advanced:** The stock interface supports MST instances 1–4 and separate
  create/update/delete operations. Verify mapping uniqueness, existing VLANs,
  region scope and failure recovery against a complete instance table.
  Global trust, scheduler and queue mapping require distinct QoS resources.
  DAI is evidenced in the stock TEG-7124WS v2.00.12 UI; it is not evidenced on
  this build. IP Source Guard remains unproven on both builds.
