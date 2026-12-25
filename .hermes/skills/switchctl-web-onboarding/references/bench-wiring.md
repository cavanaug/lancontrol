# Bench wiring and physical staging by phase

Keep this guide infrastructure-neutral: never hardcode site-specific switch names, IP addresses, VLAN IDs, or port maps into the skill. Instead, survey the operator's actual upstream switch (read-only via `switchctl` where supported) and ask a few brief questions to generate a site-specific wiring plan from the neutral rules below. Keep target addresses, credentials, and chassis identifiers out of committed artifacts.

## 1. Survey the upstream network before choosing a port

Before recommending where or how to plug in a new unit, combine live read-only switch inspection with brief operator input:

1. **Inspect the candidate upstream switch read-only via `switchctl`** (if it is already a supported profile and authorized for read-only access):
   - Check `/capabilities` first, then read `/snapshot` (or CLI `show interfaces status`, `show vlan`, `show interfaces switchport`) plus `/lags` (`show port-channel dense`), `/spanning-tree` (`show spanning-tree configuration`), and `/loop-protection` (`show loop-protection configuration`) where supported.
   - Identify link-down ports and their media/speed, separate plain untagged management-VLAN access ports from tagged trunks and non-management VLAN ports, flag LAG members, and confirm whether global STP/RSTP and loop protection are enabled or disabled.
   - Treat link-down status as a candidate only, not proof that a jack is physically empty or unreserved.
2. **Ask brief questions only for what `switchctl` cannot observe:**
   - Which upstream switch or isolated bench is physically convenient, and will the new unit's front panel and reset pinhole remain reachable?
   - Are any link-down ports on that switch reserved (fallback uplink, future host, staged DAC/trunk) and off-limits?
   - Is DHCP available on the management VLAN, and does the operator prefer a dynamic lease, an upstream DHCP reservation, or an isolated static bench link?
   - What optional test gear is available for later phases (a spare PoE powered device, a compatible SFP/SFP+ module or DAC, a loose patch cable, or an STP-enabled lab peer)?
3. **Emit a site-specific wiring plan** that maps the neutral phase rules below onto the surveyed upstream port IDs, observed STP/LAG posture, and addressing mode. Record only the chosen lab dependency in local notes, not in this skill.

## 2. Before powering or mounting the unit

- Record the physical label privately before racking: exact model/SKU, hardware revision, MAC address, and any per-unit default credentials.
- Keep the front panel, spare test ports, and factory-reset pinhole physically reachable throughout qualification. Lockouts during management IPv4/VLAN tests and hardware checks (PoE, cable tests, transceivers) require local access.
- Leave the unit on stock firmware and standalone local Web GUI mode. Do not run cloud/controller adoption, firmware upgrades, or optional setup wizards before baseline capture completes.

## 3. Neutral wiring progression by onboarding phase

| Phase | Physical setup | Why |
| --- | --- | --- |
| **1–4: Intake, stock read capture, boundary decision, read-only ship** | **One single uplink cable** from a spare, plain untagged management-VLAN access port on the upstream switch to one port on the new unit. Leave spare copper and SFP+ ports unpatched. | Eliminates Layer 2 loop risk before STP/loop defaults are known, avoids premature trunk tagging, and exposes both active-link and link-down/empty-slot states cleanly. |
| **1–4: Management addressing** | Keep the device's stock addressing mode first (typically DHCP client; use an upstream DHCP reservation if you want a stable lab IP, or a direct bench link if the unit boots to a static fallback subnet only). | Lets you observe native DHCP management IPv4 readback before making any configuration changes. |
| **5: Routine config edits (VLAN, PVID, admin state, LAG, RSTP, mirroring)** | Keep the single management uplink untouched. Run reversible edits on **dedicated spare unpatched ports** on the new unit first. | Configuration translation and native readback do not require live data-plane peers; sparing the uplink prevents accidental lockout. |
| **5: Tagged VLAN transport & lifecycle** | Move the uplink to a tagged trunk port (or add tags upstream) only when testing tagged transit. Confirm a separate recovery path before testing management VLAN, management IPv4, save, reboot, or firmware actions. | Separates management reachability from trunk/VLAN experiments and keeps rollback independent. |
| **5–6: Cable diagnostics** | Plug a loose patch cable (far end disconnected) into a spare port for a safe open-circuit test, or connect a noncritical test host. | Produces real diagnostic measurements without interrupting the management uplink. |
| **5–6: PoE** | Connect one noncritical, compatible powered device to a spare PoE port; keep the management uplink off the tested port. See [PoE first live qualification](decision-examples.md#poe-first-live-qualification). | Distinguishes idle vs delivering ports safely without putting management or production gear on a toggled PoE port. |
| **5–6: SFP / SFP+ & transceiver telemetry** | Insert a compatible DAC or optic into a spare SFP+ slot first, or move the uplink to an SFP+ port only after copper read-only parity is proven. | Captures transceiver presence/DOM telemetry without complicating initial access. |
| **5–6: Multi-link LAG / LACP** | Pre-configure the LAG on both switches with the **second upstream port administratively disabled** before plugging in and enabling the second cable. | Prevents an unaggregated Layer 2 loop during bring-up, especially when the upstream switch has STP disabled. |
| **5–6: Live RSTP / loop-detection data-plane tests** | Qualify config read/write on spare ports first. Run live blocking or convergence tests only as a staged test against an STP-enabled peer or on an isolated non-management test VLAN. | Never create a parallel loop on a live production management VLAN or against an upstream switch with STP disabled. |

## 4. Gate before adding a second cable or mutating a live port

- [ ] Read-only baseline and stock identity/firmware are already captured on the single-uplink setup.
- [ ] Upstream switch STP, loop-protection, and LAG state on the target ports are verified via live readback (not assumed).
- [ ] The port under test is separate from the active management path, and a private backup/recovery procedure is ready.
- [ ] Physical access to the unit (and reset pinhole) is available if a test drops management connectivity.
