# Supported devices

**switchctl** — https://github.com/cavanaug/switchctl

| Brand | Model | Support |
| --- | --- | --- |
| [GL.iNet](#glinet) | GL-MT6000 | **Tested** |
| [NETGEAR](#netgear) | GS308T | **Tested** |
| [NETGEAR](#netgear) | GS324T | **Tested** |
| [SODOLA](#sodola) | SL-SWTGW218AS | **Tested** |
| [TP-Link](#tp-link) | ES205G | Draft |
| [TP-Link](#tp-link) | ES208G | Draft |
| [TP-Link](#tp-link) | ES208GP | Draft |
| [TP-Link](#tp-link) | S4500-8G | Draft |
| [TP-Link](#tp-link) | SG2008 | Draft |
| [TP-Link](#tp-link) | SG2210P | Draft |
| [TP-Link](#tp-link) | SG3428MP | Draft |
| [TP-Link](#tp-link) | SG3428XMPP | Draft |
| [TP-Link](#tp-link) | SG3428XPP-M2 | Draft |
| [TP-Link](#tp-link) | TL-SG108E | Draft |
| [TP-Link](#tp-link) | TL-SG205E | Draft |
| [TP-Link](#tp-link) | TL-SG205PE | Draft |
| [TP-Link](#tp-link) | TL-SG208E | Draft |
| [TP-Link](#tp-link) | TL-SG208PE | Draft |
| [TP-Link](#tp-link) | TL-SG216E | Draft |
| [TP-Link](#tp-link) | TL-SG3428MP | Draft |
| [TP-Link](#tp-link) | TL-SG3428X-M2 | Draft |
| [TRENDnet](#trendnet) | TEG-082WS | Draft |
| [TRENDnet](#trendnet) | TEG-284WS | Draft |
| [TRENDnet](#trendnet) | TEG-3102WS | **Tested** |
| [TRENDnet](#trendnet) | TEG-3182WS | Draft |
| [TRENDnet](#trendnet) | TEG-3284WS | **Tested** |
| [TRENDnet](#trendnet) | TEG-3524S | Draft |
| [TRENDnet](#trendnet) | TEG-524WS | Draft |
| [TRENDnet](#trendnet) | TEG-7124WS | Draft |
| [TRENDnet](#trendnet) | TEG-S50ES | Draft |
| [TRENDnet](#trendnet) | TEG-S80ES | Draft |
| [TRENDnet](#trendnet) | TPE-3102WS | Draft |
| [TRENDnet](#trendnet) | TPE-3524S | Draft |
| [TRENDnet](#trendnet) | TPE-3524SF | Draft |
| [TRENDnet](#trendnet) | TPE-7124SBF | Draft |

**Tested** means the listed build was checked on hardware. **Draft** means
live testing is pending. Check the exact build, connection, and features in
the tables below. Missing a model? See the [device wishlist](candidate-devices.md).

## GL.iNet

### GL-MT6000

| Model | Tested firmware | Connection | Features |
| --- | --- | --- | --- |
| GL-MT6000 | OpenWrt `25.12.6 r33311-981c978eff` | SSH public-key authentication with a known host key | Read VLANs, membership, effective PVIDs, link speed and duplex, Linux packet counters, learned MACs, and management IPv4 |

Tested on `glinet,gl-mt6000` (`mediatek/filogic`), bridge `br-lan`, ports `lan1`–`lan5`.
Select the bridge in `ssh://[USER@]HOST[:PORT][/BRIDGE]` if more than one qualifies.
The bridge must use DSA VLAN filtering with matching UCI and kernel membership
and the `ucode` `rtnl` module. Shell and `command` can detect LuCI and switch
to SSH automatically.

Inventory includes local-only VLANs and wired DSA ports. Counters and MACs
can omit activity seen only by the switch chip. [Management IPv4](automation.md#management-ipv4)
was tested on hardware in DHCP mode on `br-lan.1`; static reads are fixture-tested.
VLAN names and backups are unavailable.

## NETGEAR

| Model | Firmware / bootloader | Connection | Features |
| --- | --- | --- | --- |
| GS308T | `1.0.5.12` / `1.0.0.1` | Web, password only | [VLAN and port changes](automation.md#netgear-vlan-and-interface-writes), SSH/Telnet listener settings, IPv4 read/preview, and diagnostics |
| GS308T | `1.0.5.12` / `1.0.0.1` | Remote Diagnostics Telnet, username and password | Read VLANs, membership, PVID, frame admission, MAC table, and spanning tree |
| GS324T | `1.0.0.43` / `B1.0.0.5` | Web, password only | [VLAN and port changes](automation.md#netgear-gs324t-vlan-and-interface-writes), IPv4 and DNS reads, and diagnostics |

Web diagnostics on both models include link state, negotiated speed, counters, MACs, LLDP,
spanning tree, and IGMP snooping. GS308T adds loop protection; GS324T shows
IGMP groups and has fixture-tested DHCP/BOOTP readback. GS324T uses `g1`–`g24`
for copper, `g25`–`g26` for SFP, and `l1`–`l8` for logical interfaces.

## SODOLA

| Model | Hardware | Firmware | Connection | Features |
| --- | --- | --- | --- | --- |
| SL-SWTGW218AS | `V1.1` | `V1.9` | Web, username and password | [VLAN, PVID, and frame-admission changes](automation.md#sodola-vlan-and-interface-writes); IPv4 reads, diagnostics, and native `.bin` backup |

Diagnostics cover link and administrative state, link aggregation, counters,
MACs, spanning tree, IGMP groups, and loop protection. Backups can be inspected
offline for VLANs and PVIDs. IPv4 reads cover DHCP mode and static configuration;
the IP settings page has no DNS or verified DHCP lease fields.

## TP-Link

| Model | Hardware | Firmware | Connection |
| --- | --- | --- | --- |
| ES205G | `2.0` | `2.0.0 Build 20260421 Rel.25651` | HTTPS |
| ES208G | `2.0` | `2.0.0 Build 20260421 Rel.25651` | HTTPS |
| ES208GP | `2.0` | `2.0.0 Build 20260516 Rel.11815` | HTTPS |
| S4500-8G | `1.0` | `1.0.0 Build 20230619 Rel.62796` | Offline replay |
| SG2008 | `4.30` | `4.30.0 Build 20251111 Rel.67974` | Offline replay |
| SG2210P | `5.30` | `5.30.0 Build 20251203 Rel.69581` | Offline replay |
| SG3428MP | `6.20` | `6.20.0 Build 20231019 Rel.60485` | Offline replay |
| SG3428XMPP | `1.0` | `1.0.0 Build 20240409 Rel.58776` | Offline replay |
| SG3428XPP-M2 | `1.20` | `1.20.0 Build 20231013 Rel.67516` | Offline replay |
| TL-SG108E | `4.0` | `1.0.0 Build 20211021 Rel.58928` | HTTP |
| TL-SG205E | `1.0` | `1.0.1 Build 20250609 Rel.75246` | Web |
| TL-SG205PE | `1.0` | `1.0.1 Build 20250609 Rel.75246` | Web |
| TL-SG208E | `1.0` | `1.0.1 Build 20250609 Rel.75246` | Web |
| TL-SG208PE | `1.0` | `1.0.0 Build 20250610 Rel.54994` | Web |
| TL-SG216E | `1.0` | `1.0.1 Build 20250609 Rel.76231` | Web |
| TL-SG3428MP | `6.0` | `6.0.4 Build 20231204 Rel.54055` | Offline replay |
| TL-SG3428X-M2 | `1.0` | `1.0.1 Build 20230410 Rel.67448` | Offline replay |

- **TL-SG108E:** [Enable 802.1Q and manage VLANs, membership, PVID, and port state](automation.md#tp-link-vlan-and-interface-writes).
  VLAN inventory is empty with 802.1Q disabled. Reads link aggregation and
  link state on ports `1`–`8`. Use one session per client source IP.
- **Other networked models:** Read management IPv4 and change VLANs, membership,
  PVID, and port state with 802.1Q already enabled. The ES models require a
  trusted HTTPS certificate matching the management address or hostname.
- **Offline replay:** [Try inventory and simulated changes from saved data](automation.md#offline-tp-link-replay).

[Firmware and emulator references](adr/0003-tplink-standalone-family-boundaries.md)

## TRENDnet

The models below use web login with a username and password.

| Model | Hardware | Firmware | Features |
| --- | --- | --- | --- |
| TEG-082WS | `v2.5R` | `3.01.015` | Read VLANs, interfaces, link aggregation, and diagnostics |
| TEG-284WS | `v1.5R` | `3.01.015` | Read VLANs, interfaces, link aggregation, and diagnostics |
| TEG-3102WS | `v1.0R` | `v1.00.16` (protocol `v3.01.347`) | [VLAN and port changes](automation.md#trendnet-teg-3102ws-vlan-and-interface-writes), IPv4 reads, diagnostics, and native `.cfg` export |
| TEG-3182WS | `v1.0R` | `1.00.003` | VLANs, membership, PVID, port description and administrative state changes; IPv4 reads; native startup backup export |
| TEG-3284WS | — | `1.00.003` | [VLAN and port changes](automation.md#trendnet-write-restrictions), IPv4 reads, diagnostics, and startup backup export |
| TEG-3524S | `v1.0R` | `v1.00.08` | VLAN and port changes¹; IPv4 reads |
| TEG-524WS | `v1.5R` | `3.01.015` | Read VLANs, interfaces, link aggregation, and diagnostics |
| TEG-7124WS | `v2.00.04` (demo) | `v2.00.05` | Read-only |
| TEG-7124WS | `v2.0R` | `v2.00.12` | VLAN and port changes¹; IPv4 reads |
| TEG-S50ES | `v1.0R` | `1.01.020` | VLANs, membership, PVID and administrative state changes; IPv4 reads |
| TEG-S80ES | `v1.0R` | `1.01.020` | VLANs, membership, PVID and administrative state changes; IPv4 reads |
| TPE-3102WS | `v1.0R` | `v1.00.09` | Read-only |
| TPE-3102WS | `v1.0R` | `v1.00.16` | VLAN and port changes¹; IPv4 reads |
| TPE-3524S | `v1.0R` | `v1.00.08` | VLAN and port changes¹; IPv4 reads |
| TPE-3524SF | `v1.0R` | `v1.00.08` | VLAN and port changes¹; IPv4 reads |
| TPE-7124SBF | `v2.0.0` (demo) | `v1.00.07` | Read-only |

¹ VLANs, membership, PVID, frame admission, port description, and administrative state.
The TEG-S50ES and TEG-S80ES require bootloader `1.00.003`; the TEG-3182WS
requires `2.00.001`.

TEG-3102WS and TEG-3284WS diagnostics include link state, counters, LLDP,
spanning tree, IGMP snooping, and loop protection. The TEG-3102WS adds the MAC
table and IGMP groups; ports `1`–`8` are copper and `9`–`10` are SFP+. It may
show link aggregation labels in VLAN membership without a separate group
inventory. The TEG-3284WS reads link aggregation and can inspect the startup
backup's model and payload checksum offline.

[Firmware and emulator references](adr/0002-trendnet-rest-and-rpc-families.md)

## Checking support on your device

Use `show capabilities` in the shell or check `data.device` and
`data.capabilities` in `switchctl api snapshot`. `--dry-run` checks an intended
change against the connected device. See the [Automation API guide](automation.md)
for `--verified-only`, write restrictions, and response fields.

The API does not configure link aggregation. The shell and API do not save
changes to flash. Use native backups for the device's file format or
`switchctl api snapshot` for portable inventory.

## Terraform and Ansible

Both integrations inherit the model's capabilities and limits. Read-only
devices can still provide inventory.

- **terraform-provider-switchctl** — https://github.com/cavanaug/terraform-provider-switchctl:
  VLAN and interface resources; device, VLAN, interface, and link aggregation data sources.
- **ansible-switchctl** — https://github.com/cavanaug/ansible-switchctl:
  Gather inventory or manage supported VLAN, port, and Layer 2 settings. Check mode previews changes.
