# Supported devices

**lanctl** — https://github.com/cavanaug/lancontrol

| Brand | Model | Support |
| --- | --- | --- |
| [GL.iNet](#glinet) | GL-MT6000 | **Tested** |
| [Grandstream](#grandstream) | GWN7721P | **Tested** |
| [Horaco](#hrui-smart-web-drafts) | ZX-SWTG124AS | Draft |
| [Horaco](#hrui-smart-web-drafts) | ZX-SWTGW218AS | Draft |
| [NETGEAR](#netgear) | GS308T | **Tested** |
| [NETGEAR](#netgear) | GS324T | **Tested** |
| [SODOLA](#hrui-smart-web-drafts) | SL-SWTGW215AS | Draft |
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
| [TP-Link](#tp-link) | TL-SG108E | **Tested** |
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

**Tested** means the listed build was checked on hardware for documented
operations. It does not imply coverage of every feature in the vendor UI.
**Draft** means live testing is pending. Check the exact build, connection,
and features in the tables below. Missing a model? See the
[device wishlist](candidate-devices.md).

## Firmware policy

For stock switch firmware, each model and hardware revision supports the latest
build qualified for this version of `lanctl`. The
[firmware catalog](../internal/firmware/catalog.v1.json) records that build for
profiles whose authenticated identity reports the hardware revision. An older
build is rejected with an upgrade warning naming the detected and recommended
versions. Newer or unrecognized builds are also rejected; a firmware match
still requires the driver's other identity, protocol, and layout checks.
Bootloader versions are reported when available and do not affect compatibility.

NETGEAR and TRENDnet RPC profiles that do not report an authenticated hardware
revision still require their exact documented build. They do not recommend an
upgrade based on the model alone. Offline replays use their recorded firmware.
See the [manufacturer firmware audit](firmware-audit.md) for newer vendor
releases, hardware revisions, and regional differences.

OpenWrt has a separate advisory: when the running build does not match a
compatible profile, the command compares the reported release to the latest
stable version recorded in the catalog from the
[OpenWrt release index](https://downloads.openwrt.org/releases/).
The advisory does not block the connection.
On the GL-MT6000, `lanctl` allows profile-specific operations
on stable OpenWrt `25.12.x` builds when native checks pass. `--verified-only`
limits profile-specific operations to the exact lab-tested `25.12.6` and
operator-attested `25.12.7` builds.

## GL.iNet

### GL-MT6000

| Model | Tested firmware | Connection | Features |
| --- | --- | --- | --- |
| GL-MT6000 | OpenWrt `25.12.6 r33311-981c978eff` | SSH public-key authentication with a known host key | Read VLANs, membership, effective PVIDs, administrative and link state, negotiated speed and duplex, packet counters, learned MACs, spanning tree, multicast snooping status, and management IPv4 |

Tested on `glinet,gl-mt6000` (`mediatek/filogic`), bridge `br-lan`, ports `lan1`–`lan5`.
The fleet operator attested `25.12.7 r33553-be3d18fc70` for the same profile.
Select the bridge in `ssh://[USER@]HOST[:PORT][/BRIDGE]` if more than one qualifies.
The bridge must use DSA VLAN filtering with matching UCI and kernel membership
and the `ucode` `rtnl` module. Shell and `command` can detect LuCI and switch
to SSH automatically.

Inventory includes local-only VLANs and wired DSA ports. The MAC table can
include hardware-only learned entries when the kernel reports them on a
port in the selected bridge and VLAN. Packet counters are from Linux and
can omit hardware-only forwarding. The snooping status reports the Linux
bridge's common IGMP/MLD flag; groups and independent controls are unavailable.
[Management IPv4](automation.md#management-ipv4)
was tested on hardware in DHCP mode on `br-lan.1`; static reads are fixture-tested.
The matched stock profile also reports hostname, uptime, memory and the
factory label MAC when available. Its management IPv6 read uses the
interface that owns the local SSH address.
Remote syslog is fixture-tested on this exact stock build against the UCI
`system` configuration and OpenWrt's `log` service. The driver preserves
other options, commits the smallest UCI change, reloads the service, and
verifies both persisted configuration and the running remote-log instance.
Writes require a single `system` section and no uncommitted `system` changes.
This capability is excluded by `--verified-only`.
VLAN names use the first nonempty `alias` from the selected bridge's UCI
`bridge-vlan` section. Backups are unavailable.

## Grandstream

| Model | Hardware / Firmware | Connection | Features |
| --- | --- | --- | --- |
| GWN7721P | `V1.1A` / `1.0.7.129` (boot `1.0.23`; also supports `1.0.7.128`) | Web, username and password (`--allow-http` over plain HTTP) | Read system info, inventory, VLANs/PVID, port status/counters/SFP presence, DHCP/static management IPv4, fixed 1-minute web idle timeout (`show management web`), LAGs, PoE, LLDP config/neighbors, STP/RSTP/BPDU passthrough, loop detection, mirroring, IGMP/DHCP snooping, storm control, port QoS, jumbo frames, SNMP metadata, visual front panel, and native backup; live-verified system settings, port description/admin, PoE enable/priority, copper cable diagnostics, 802.1Q mode and VLAN writes, `copy client:PATH running-config` VLAN/interface change sets, port mirroring, global loop detection, static LAG config, management IPv4 preview/apply, local firmware upgrade, and normal reboot |

Hardware-tested on `GWN7721P` (`V1.1A`, qualified on `1.0.7.129`, boot
`1.0.23`; upgraded live `1.0.7.105` → `1.0.7.128` → `1.0.7.129` via
`POST /firmware/prepare` and `POST /firmware/deploy --apply`), 8 × 2.5G PoE+
copper ports (`1`–`8`) and 2 × 10G SFP+ ports (`9`–`10`). See
[ADR 0020](adr/0020-grandstream-gwn772x-family.md) for the family boundary and
safety evidence.

Out of the box the switch runs in port-based VLAN mode (`VLANs()` returns an
empty list while `PortVLANs()` reads `get_8021q_pvid`). Live hardware tests on
`GWN7721P` verified 802.1Q mode toggles, 802.1Q VLAN create/update/delete and
staged `configure session` diffs (with VLAN 1 and PVID dependency guards),
system location edits, port description and admin enable/disable (with
sole-active-link protection on the uplink port), PoE priority
(`low`/`medium`/`high`) and enable/disable, open-cable diagnostics (with
active-link and SFP+ rejections), port mirroring set/clear, global loop
detection enable/disable, static LAG create/reset (static-only — LACP returns
`unsupported`), management IPv4 preview and live static round-trip with
verified reconnect, normal reboot with MAC/serial and fresh-uptime
verification, and local firmware upgrade (`1.0.7.105` → `1.0.7.128` with
off-device backup, `GWNX` CRC32 validation, native `fwupgrade_verify`, and
post-boot verification). Native PoE `mode=3` (`FORCED_ON`) applies
unnegotiated passive 52 V output, so `poe limit W watts` returns `unsupported`.
Because `1.0.7.128` and `1.0.7.129` changed `get_cfgfile` to export running
configuration rather than only saved flash configuration, `StartupConfigRead`
and `StartupSave` are left unbound on `1.0.7.128` and `1.0.7.129`. Confirmed
`FW_Unsupported` on `1.0.7.129`: NTP, remote syslog, Dynamic ARP Inspection,
LACP, dual-image boot selection, and configurable web idle timeout (fixed at
1 minute / 60 seconds; read-only via `show management web`).

## NETGEAR

| Model | Firmware | Connection | Features |
| --- | --- | --- | --- |
| GS308T | `1.0.5.12` | Web, password only | [VLAN and port changes](automation.md#netgear-vlan-and-interface-writes), SSH/Telnet listener settings, qualified DHCP/static IPv4 transitions, saved-startup native backup (`export config PATH`), and diagnostics |
| GS324T | `1.0.0.43` | Web, password only | [VLAN and port changes](automation.md#netgear-gs324t-vlan-and-interface-writes), same-subnet static IPv4 changes, DNS reads, and diagnostics |

Web diagnostics on both models include link state, negotiated speed, counters,
MACs, LLDP, spanning tree, and IGMP snooping configuration and groups.
Stock GS308T fixtures add configured and active LAG membership, local LLDP,
bridge STP/MSTP settings, per-port fast leave, loop protection, and
protected-port isolation reads. The GS308T `1.0.5.12` stock web bundle
reads separate `name` and `descp` fields from `lag_cfg`. The web driver
shows these native values in `show port-channel dense` and
`show interfaces description`, respectively. The reads are fixture-tested.
The GS308T web table exposes only Static versus LACP. The
[NETGEAR Lite CLI reference](https://www.downloads.netgear.com/files/GDC/GS108Tv3/Smart_Switches_CLI_Manual_EN.pdf)
documents active and passive selection, and
[NETGEAR lists Lite CLI support](https://www.netgear.com/hub/business/enterprise-it/smart-switch-lite-cli/)
for the GS308T from `1.0.5.5`. Its web driver therefore leaves the role unknown.
GS324T has fixture-tested DHCP/BOOTP
readback and reports IGMP groups by multicast MAC. GS324T uses `g1`–`g24`
for copper, `g25`–`g26` for SFP, and `l1`–`l8` for logical interfaces.
Configured and active LAG member reads were verified on GS324T hardware.
On `1.0.0.43` / boot `B1.0.0.5`, incoming LACPDUs captured on both members
of `l2` verified the switch's Actor Activity bit on `g23` and `g24`.
The operator approved using EOS `mode active` for the other LACP slots on
that exact profile, including `l1`. The stock web UI reports LACP versus
static mode and configured membership, but does not display the activity
role. The export uses the native slot number; this qualifies readback only.
Tagged VLAN writes on existing, inactive LAGs and native LAG description
updates are fixture-tested. The description change uses the request observed
on the stock `1.0.0.43` UI. These LAG capabilities are currently excluded
by `--verified-only`.

On `1.0.0.43` / `B1.0.0.5`, the draft [logical LAG access VLAN move](automation.md#netgear-gs324t-vlan-and-interface-writes)
changes the LAG's matching PVID and untagged assignment. The stock write
was observed on a disconnected LACP group, and the driver write and
readback are fixture-tested. The native old-VLAN exclusion is reported
in previews. `--verified-only` excludes the move.

On the same profile, physical EtherChannel member shutdown and re-enable
are available as admin-only operations. An operator exercised both actions
through the native UI on an active LACP group; Lancontrol apply and readback
are fixture-tested. The member-port write is excluded by `--verified-only`.

The GS308T web profile reports serial number, base MAC, system object ID,
uptime, memory, and configured system name, location, and contact. Its
fixture-tested metadata writes require a locally managed switch and are
excluded by `--verified-only`. The GS324T web profile reports the chassis
serial from its authenticated system page.

GS308T remote syslog is fixture-tested against the stock `1.0.5.12` web
handlers. By default, a new IPv4 or DNS destination uses UDP 514 and the
firmware's Critical severity (2). Enable Server Log in the web UI before
adding a destination. GS324T `1.0.0.43` / boot `B1.0.0.5` reads Server Log
settings under `--verified-only`; its fixture-tested writes preserve the local
source port and default to UDP 514 and Alert (1) for a new destination. Both
writers can set an explicit UDP destination port and verify the native list
after changes. Writes and the GS308T reader are excluded by `--verified-only`.

## SODOLA

| Model | Hardware | Firmware | Connection | Features |
| --- | --- | --- | --- | --- |
| SL-SWTGW218AS | `V1.1` | `V1.9` | Web, username and password | [VLAN, PVID, and frame-admission changes](automation.md#sodola-vlan-and-interface-writes); IPv4 reads, diagnostics, and native `.bin` backup |

LLDP is `FW_Unsupported` on this exact stock profile: the complete
authenticated management menu and [model manual](https://cdn.shoplazza.com/ddc9abb500454904851d627e4939e687.pdf)
do not expose LLDP. This designation applies to the stock management interface.

Diagnostics cover link and administrative state, link aggregation, counters,
MACs, spanning tree, IGMP configuration and groups, and global and per-port
loop protection. Backups can be inspected
offline for VLANs and PVIDs. IPv4 reads cover DHCP mode and static configuration;
the IP settings page has no DNS or verified DHCP lease fields.

## HRUI Smart-Web drafts

These exact identities use web login with a username and password. They read
VLANs, PVIDs, frame admission, link and administrative state, packet counters,
and configured LAGs. The [shared VLAN and interface writer](automation.md#sodola-vlan-and-interface-writes)
supports VLAN create, rename, membership changes, delete, and physical-port PVID
and frame-admission changes. `--verified-only` excludes these profiles.

| Brand | Model | Reported hardware | Firmware | Native port layout |
| --- | --- | --- | --- | --- |
| Horaco | ZX-SWTG124AS | `V1.0` | `V1.9` | Copper `1`–`4`, SFP+ `5`–`6` |
| Horaco | ZX-SWTGW218AS | `V1.1` | `V1.9.1` | Copper `1`–`8`, SFP+ `9` |
| SODOLA | SL-SWTGW215AS | `V1.1` | `V1.3` | Copper `1`–`5`, SFP+ `6` |

The two six-port profiles use the login, authenticated system info, and native
tables observed in locally emulated stock flash images:
[ZX-SWTG124AS](https://github.com/up-n-atom/SWTG118AS/tree/cf0238eec6626efefdae82e56b8e52f35559c091/dumps/SWTG124AS-SW_V1.9-PCB_V2.0)
and [SL-SWTGW215AS](https://github.com/up-n-atom/SWTG118AS/tree/cf0238eec6626efefdae82e56b8e52f35559c091/dumps/SWTG115AS-v2.0).
Both passed CLI snapshot, counter read, and VLAN dry-run checks in emulation.
The SL-SWTGW215AS table reports static trunk membership without active member
status. For ZX-SWTGW218AS, the
[stock V1.9.1 update for V1.1](https://github.com/danieltwagner/switch-firmware/blob/4c8c6e2/horaco-zx-SWTGW218AS_0425-hw1.1-v1.9.1.bin)
supplies the native pages; a standalone update image boots with a generic
`RTL8373` identity, which the driver does not accept. The
[web manual](https://manuals.plus/m/eaca22a6a0a1d39bea9c9ccb86a0d7377de7294c2456629516e984a070e8a675)
shows the reported model and hardware revision.
The ZX-SWTGW218AS V1.9.1 login title and authenticated identity are inferred
from these sources and exercised by a synthetic fixture; a matching hardware
capture is still needed.

Writes and readback are fixture-tested; hardware apply, frame filtering on the
wire, flash persistence, and backups are unverified. The builds in the table
describe what this driver admits and are not upgrade or downgrade recommendations.
When reporting results, include the model, hardware and firmware from System
Information, the command and error, and the affected port and VLAN IDs. For an
apply, include the preview and observed readback. Remove credentials, tokens,
MAC addresses, and management addresses from reports.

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

- **TL-SG108E:** [Enable or disable 802.1Q and manage VLANs, membership, PVID, and port state](automation.md#tp-link-vlan-and-interface-writes).
  Authenticated identity, VLAN inventory, and link status on all eight ports
  were verified on the listed hardware and firmware. Writes are fixture-tested.
  System information includes the stock Device Description and base MAC.
  VLAN inventory is empty with 802.1Q disabled. Reads static LAG membership and
  link state on ports `1`–`8`. The exact stock profile returns all eight
  physical packet-counter rows under `--verified-only`; counter accuracy
  remains open. Loop prevention and IGMP diagnostics are fixture-qualified
  and excluded by `--verified-only`. Use one session per client source IP.
  Native binary backup (`export config PATH` via `/config_back.cgi`, validated
  for binary attachment headers, complete size, and `TL-SG108E` v4 header
  markers) is live-verified under `--verified-only` without saving, rebooting,
  or modifying settings; the stock UI describes this download as the current
  configuration and recommends saving before backup, while startup save and
  restore qualification remain separate.
- **Other networked models:** Read management IPv4 and change VLANs, membership,
  PVID, and port state with 802.1Q already enabled. Exact stock builds add
  system name, base MAC and serial when reported, plus
  loop prevention, IGMP groups and configuration, physical mirroring reads,
  and fixture-tested global IGMP edits. The ES v2 models also read IGMP
  fast leave and require a trusted HTTPS certificate matching the management
  address or hostname.
- **Offline replay:** [Try inventory and simulated changes from saved data](automation.md#offline-tp-link-replay).
   JetStream summaries report the captured device name and, when present,
   description and uptime. Optional captures add jumbo-frame, spanning-tree,
   and IGMP observations.

For LAG descriptions, the [SG2008 4.30 emulator](https://emulator.tp-link.com/SG2008-V4.30-Emulator/index.html)
and the other seven JetStream replays expose a description editor in
**Port Config → LAGs**, but their LAG views return physical port rows and
their LAG tables are empty. Those captures do not establish populated
logical description readback. The [ES v2 emulator port editor](https://emulator.tp-link.com/ES205G%28UN%29%202.0%20emulator/sys_portsetting.html)
instead uses a trunk-wide member port **Name** with a 16-character limit
and no dots, so it cannot store `lag.desc-`. The Easy Managed v1 and
TL-SG108E v4 port forms have no editable description.

[Firmware and emulator references](adr/0003-tplink-standalone-family-boundaries.md)

## TRENDnet

The models below use web login with a username and password.

| Model | Hardware | Firmware | Features |
| --- | --- | --- | --- |
| TEG-082WS | `v2.5R` | `3.01.015` | Read VLANs, frame admission, interface status, LAGs, and diagnostics |
| TEG-284WS | `v1.5R` | `3.01.015` | Read VLANs, frame admission, interface status, LAGs, and diagnostics |
| TEG-3102WS | `v1.0R` | `v1.00.16` (protocol `v3.01.347`) | [VLAN and port changes](automation.md#trendnet-teg-3102ws-vlan-and-interface-writes), IPv4 reads/previews, diagnostics, and native `.cfg` export |
| TEG-3182WS | `v1.0R` | `1.00.003` | VLAN and port changes¹, guarded LAG description suffixes, Layer 2 diagnostics, IPv4 reads, and native startup backup export |
| TEG-3284WS | — | `1.00.003` | [VLAN and port changes](automation.md#trendnet-write-restrictions), IPv4 reads, diagnostics, and startup backup export |
| TEG-3524S | `v1.0R` | `v1.00.08` | VLAN and port changes¹, Layer 2 diagnostics, and IPv4 read/preview |
| TEG-524WS | `v1.5R` | `3.01.015` | Read VLANs, frame admission, interface status, LAGs, and diagnostics |
| TEG-7124WS | `v2.00.04` (demo) | `v2.00.05` | Read-only |
| TEG-7124WS | `v2.0R` | `v2.00.12` | VLAN and port changes¹, Layer 2 diagnostics including DAI and BPDU passthrough, and IPv4 read/preview |
| TEG-S50ES | `v1.0R` | `1.01.020` | VLAN and port changes, IPv4 read/preview, Layer 2 diagnostics, guarded global IGMP and mirror edits |
| TEG-S80ES | `v1.0R` | `1.01.020` | VLAN and port changes, IPv4 read/preview, Layer 2 diagnostics, guarded global IGMP and mirror edits |
| TPE-3102WS | `v1.0R` | `v1.00.16` | VLAN and port changes¹, Layer 2 diagnostics including PoE, and IPv4 read/preview |
| TPE-3524S | `v1.0R` | `v1.00.08` | VLAN and port changes¹, Layer 2 and PoE diagnostics, and IPv4 read/preview |
| TPE-3524SF | `v1.0R` | `v1.00.08` | VLAN and port changes¹, Layer 2 and PoE diagnostics, and IPv4 read/preview |
| TPE-7124SBF | `v2.0.0` (demo) | `v1.00.07` | Read-only |

¹ VLANs, membership, PVID, frame admission, port description, and administrative state.

EdgeSmart diagnostics on the TEG-S50ES and TEG-S80ES include packet
counters, MAC learning, operational STP, configured static trunks,
loop detection, IGMP configuration and groups, and the physical mirror
session. These are stock-firmware, fixture-qualified draft profiles.
Remote syslog is `FW_Unsupported` on both exact EdgeSmart `1.01.020`
images: they expose SNMP trap hosts but no remote syslog collector.

TEG-3102WS and TEG-3284WS diagnostics include link state, counters, LLDP,
spanning tree, IGMP snooping, and loop protection. On the TEG-3102WS, ports
`1`–`8` are copper and `9`–`10` are SFP+. Its diagnostics include the MAC
table and IGMP groups. With the matched v1.00.16 stock bundle, it also reads
configured and active LAG members, local LLDP identity, global LLDP settings,
storm control, port isolation, switch-wide jumbo-frame limits, and per-port CoS.
The [REST family guide](https://download.trendnet.com/TEG-3102WS/UG/Multi-Gig_Web_Smart_Switch_Series_Users_Guide_060723.pdf)
and the [TEG-7124WS v2 guide](https://downloads.trendnet.com/TEG-7124WS_v2/UG/Multi-Gig_Web_Smart_Switch_Series_Users_Guide_072425.pdf)
document that their single LACP mode both sends and responds to LACPDUs.
On the matched 3102, 3524, and 7124 stock REST profiles with LAG reads,
native mode `2` exports as EOS `mode active` using the native slot number.
PoE is `FW_Unsupported` on the exact non-PoE TEG-3102WS and TEG-3284WS
profiles; their stock firmware hides those controls.
Its description view includes logical ports `t1`–`t8`. The API
[set and cleared the description on a disabled, memberless `t8`](automation.md#trendnet-teg-3102ws-vlan-and-interface-writes)
on stock hardware. Logical description writes are excluded by `--verified-only`.
LLDP, storm control, isolation,
and CoS writes are [fixture-tested](adr/0008-trendnet-layer2-qualification.md)
and excluded by `--verified-only`. The matched TEG-3284WS and draft
TEG-3182WS `1.00.003` additionally read frame admission, LAG modes and active
LACP members, the learned MAC table (`show mac address-table`), local and
configured LLDP, MSTP mappings, loop port state, IGMP and MLD groups,
and learned IPv4 DHCP bindings. The exact
[TEG-3182WS](https://downloads.trendnet.com/TEG-3182WS_v1/MIB/MIB_TEG-3182WS_v1%281.00.003%29.zip)
and [TEG-3284WS](https://downloads.trendnet.com/TEG-3284WS_v1/MIB/MIB_TEG-3284WS_v1%281.00.003%29.zip)
MIBs identify `laPortChannelMode` values `1` as active and `2` as passive.
The export preserves that role. The legacy `3.01.015` family's
[manual](https://downloads.trendnet.com/TEG-082WS_%28v2.5R%29/UG/Web_Smart_Switch_Series_User_Guide_11122020.pdf)
also lists both choices, but exact-stock role decoding remains unqualified.
Frame-admission writes and the 3284WS global
loop-detection write are fixture-qualified and excluded by `--verified-only`.
Both profiles derive logical descriptions from the unanimous `lag.desc-`
suffix of the configured member ports. Suffix updates are fixture-tested
and excluded by `--verified-only`; the driver does not change LAG membership.
The 3182WS fallback also requires the matching Physical Interface UI,
a model-specific startup backup, and the expected LAG table fields.

The [TEG-3182WS emulator](https://www.trendnet.com/emulators/TEG-3182WS_v1/htmlpages/index.html)
reports `1.00.002` with bootloader `2.00.001`. Its Physical Interface
chunk (`chunk-28d6a172.a41f2fa6.js`) has a 32-character
`phyInfportDescription` field on ports `1`–`18`. Its Trunk Settings and
Status forms and the disabled LAG rows `19`–`26` show no description.
TRENDnet's [shared stock `1.00.003` archive](https://downloads.trendnet.com/TEG-3182WS_v1/firmware/FW_TEG-3182WS_3284WS_v1%281.00.003%29.zip)
identifies both models. Local fixtures exercise the 3182WS fallback's
read, preview, set, clear, and rejection paths for that exact profile.
The stock 3182WS operation remains hardware-unverified.

[RSTP enablement](adr/0019-trendnet-rstp-enablement.md) was exercised during
maintenance on the matching TEG-3102WS stock firmware and TEG-3284WS
`1.00.003` / boot `2.00.001`. The 3102 switches between RSTP and MSTP with
spanning tree disabled, the default MSTP region, and no configured instances.
The 3284 enables or disables existing RSTP and configures BPDU passthrough
on one port or all ports. Global RSTP and LLDP enablement are
hardware-qualified under `--verified-only` for the exact 3284 profile.
Global LLDP writes preserve timers and per-port settings. The 3102
protocol switch and the separate 3284 BPDU passthrough writer are
excluded by `--verified-only`.

The stock TEG-3102WS `v1.00.16` reports chassis serial, base MAC, uptime,
CPU utilization, memory and management IPv6, including the configured
gateway when present. The exact TEG-3284WS and TEG-3182WS `1.00.003` report
the system object ID, description, base MAC, and configured system metadata.
Name, location, and contact writes are fixture-tested with the matching
stock UI and excluded by `--verified-only`.

The TEG-3102WS stock web profile also has fixture-qualified
[native SNMPv3 reads and staged provisioning](cli.md#native-snmpv3-on-trendnet-teg-3102ws).
Provisioning is excluded by `--verified-only`. The [live SNMP qualification
results](snmpd.md#reference-results) record core passes for both NETGEAR
models and the TEG-3284WS, plus the TEG-3102WS direct-GET results.

On the matching stock TRENDnet REST profiles, remote syslog reads include
whether forwarding is enabled and the configured destinations. Fixture-tested
writes on TEG-3102WS and TPE-3102WS `v1.00.16`, the 3524S/SF `v1.00.08`
profiles, and TEG-7124WS `v2.00.12` preserve global forwarding state and
accept an explicit UDP destination port. Those writes are excluded by
`--verified-only`. On TEG-3102WS `v1.00.16`, a live add and remove of a
non-default UDP port passed independent readback and restored the original
forwarding state and empty collector list. The writer uses Emergency severity;
ordinary event delivery from this profile has not been verified. The exact
TEG-3284WS RPC profile reads the configured collector and whether forwarding
is enabled. Its destination port and transport are unreported, and writes
remain open.

[Firmware and emulator references](adr/0002-trendnet-rest-and-rpc-families.md)

## Checking support on your device

Use `show capabilities` in the shell for what's available.
`show capabilities all` compares the connected profile against operations
implemented by at least one driver. See the [CLI status definitions](cli.md).
For example, the exact TL-SG108E v4 build reports NTP as **FW_Unsupported**
and QoS configuration as **Unavailable**: the stock firmware exposes QoS,
but Lancontrol has not implemented that operation for it. The SODOLA
profile above reports LLDP as **FW_Unsupported**.
For scripts, use `lanctl api get /capabilities --schema switch-v1 --host HOST`, or check `data.device`
and `data.capabilities` in `lanctl api get /snapshot --host HOST`.
`--dry-run` checks an intended change against the connected device. See the
[Automation API guide](automation.md) for `--verified-only`, write
restrictions, and response fields.

Link aggregation configuration requires a qualified write profile. The shell
and API offer separate [startup save and reboot actions](automation.md#save-startup-configuration-or-reboot)
on qualified profiles. Use native backups for the device's file format or
`lanctl api get /snapshot --host HOST` for portable inventory.

Remote syslog is `FW_Unsupported` on the examined stock TP-Link Easy
Smart/Easy Managed/Agile and HRUI profiles: their management interfaces
expose no remote collector. TP-Link JetStream replays can read collector
settings from a captured store where present.

The pfSense syslog-ng collector on UDP 5140 received messages attributed to
the owned GS324T `1.0.0.43` / `B1.0.0.5` and GS308T `1.0.5.12` /
`1.0.0.1` switches. Both switches' existing collectors were left in place.

## Port mirroring

`show monitor session` and `api get /mirror-sessions` read the switch's
configured sessions. The following exact profiles passed readback on hardware
under `--verified-only`. Disabled sessions were checked on every profile;
configured fields were also exercised in local fixtures.

| Profile | Write coverage |
| --- | --- |
| NETGEAR GS308T `1.0.5.12` / boot `1.0.0.1` | Physical source and destination edits are fixture-tested. A live test verified both source directions and restored the original empty session. |
| NETGEAR GS324T `1.0.0.43` / boot `B1.0.0.5` | A live physical-port test verified both source directions and restored the original empty session. The driver accounts for the active destination's omitted untagged PVID row and rejects unrelated or tagged membership differences. |
| SODOLA SL-SWTGW218AS `V1.1` / `V1.9` | Fixture-tested edits for one source and one destination in RX, TX, or both directions. A live test verified both directions and restored the original empty session. |
| TP-Link TL-SG108E v4 `1.0.0 Build 20211021 Rel.58928` | Global and per-source writes require native readback. A live DHCP-mode test on idle ports verified both directions and restored the original empty session. |
| TRENDnet TEG-3102WS `v1.0R` / `v1.00.16` / `v3.01.347` | A live typed change configured an unused link-down destination and an administratively disabled source in both directions. Independent readback confirmed both directions and unchanged sibling sessions. Disabling the test session restored the original empty table. The writer remains excluded by `--verified-only`. |
| TRENDnet TEG-3284WS `1.00.003` / boot `2.00.001` | Fixture-tested edits on an enabled session, activation from an empty session, and enable/disable of unchanged settings. Native disable retains configuration. The driver rejects edits that would leave mirroring disabled or activate retained settings before replacing them. Draft TEG-3182WS `1.00.003` uses the same guarded write path. |

TPE-3102WS stock `v1.00.16`, the three TRENDnet REST 3524S/SF stock
`v1.00.08` profiles, and TEG-7124WS stock `v2.00.12` have fixture-tested
mirror reads and writes, including preservation of sibling sessions. Both
EdgeSmart `1.01.020` profiles support the native shared RX/TX mask and
reject nonrepresentable settings. Fixture-tested disable verifies the retained
destination and shared mask; disabled reads report the destination without
assigning RX/TX directions to that mask. EOS clear is unavailable because
no native clear is qualified. These writes are excluded by
`--verified-only`. All eight Easy Managed/Agile stock profiles have
fixture-tested mirror writes. The three HRUI drafts have fixture-tested
single-source writes. JetStream replays read captured mirror data when
present. Older REST and legacy RPC coverage remains open.

## Copper cable diagnostics

The standalone [cable test action](automation.md#test-a-copper-cable)
is fixture-qualified for the exact GS308T `1.0.5.12` / boot `1.0.0.1`,
TL-SG108E v4, all eight TP-Link Easy Managed/Agile stock profiles, both
EdgeSmart `1.01.020` profiles, the TEG/TPE-3102WS `v1.00.16`, the three
3524S/SF `v1.00.08` profiles, and the TEG-7124WS `v2.00.12`. The driver
reports the firmware's measurements. A live test on an idle TEG-3102WS
copper port returned all four pair results. Two consecutive tests on an idle
GS308T port also completed, confirming that a prior result did not block a
new test on the exact firmware. A live test on idle port 7 of the exact
TEG-3284WS returned all four pair results. The GS324T stock firmware returned
a port-specific result on an idle copper port; that result was verified
after correcting the result parser. The draft TEG-3182WS and the three HRUI
draft profiles have fixture coverage. The action is excluded by `--verified-only`.

Legacy TRENDnet RPC and the older REST demo profiles still need exact
native-action evidence. The owned TL-SG108E v4 has Loop Prevention enabled;
the cable action stops before running in that configuration. SODOLA
SL-SWTGW218AS `V1.1` / `V1.9` is
`FW_Unsupported` for cable testing through the stock management interface.
JetStream replays lack qualified diagnostics.

## Loop detection and prevention

The typed `/loop-detection` resource covers vendor loop probes. It is separate
from STP/RSTP/MSTP and BPDU passthrough. Fixture-qualified global enable/disable
is excluded by `--verified-only`.

| Profiles | Global control and limitations |
| --- | --- |
| TP-Link TL-SG108E v4 `1.0.0 Build 20211021 Rel.58928` | Global Loop Prevention read/write. Writes require all links down and no LAGs. Stock firmware has no per-port loop controls or status. |
| NETGEAR GS308T `1.0.5.12` / boot `1.0.0.1` | Global read/write preserves timers, receive threshold, Keep Alive, and RX actions. A single live management port is allowed only in Log-only RX mode. |
| NETGEAR GS324T `1.0.0.43` / boot `B1.0.0.5` | Global and per-port Keep Alive reads and fixture-tested global writes. Edits preserve timers and RX policy. |
| Eight TP-Link Easy Managed and Agile stock profiles | Global read/write with STP disabled before enabling proprietary prevention. ES v2 readback preserves native per-port policy; per-port writes remain open. |
| TRENDnet TEG-S50ES and TEG-S80ES `1.01.020` | Global read/write. Enabling requires STP disabled. A single live management port is allowed only if excluded from loop detection. |
| TRENDnet 3102WS, 3524S/SF, and TEG-7124WS exact stock REST builds | Global read/write. The stock per-port rows report operational state. |
| TRENDnet TEG-3284WS `1.00.003` / boot `2.00.001` | Global read and fixture-tested writes. A live enable attempt returned an uncertain outcome. A fresh read showed the original disabled state and normal status on all ports. Live write qualification remains open. |
| SODOLA SL-SWTGW218AS `V1.1` / `V1.9` and three HRUI drafts | Fixture-tested explicit `disabled`, `detection`, and `prevention` modes, with STP preserved. Horaco ZX-SWTGW218AS V1.9.1 exposes Detection only. |

Per-port changes and coverage on legacy TRENDnet RPC and offline
profiles remain open unless a profile already documents a qualified binding.

## API configuration sessions

`change_set_write: true` means the selected profile supports at least one
grouped write through [`api session`](automation.md#configuration-sessions).
Network sessions below are fixture-qualified. The SODOLA change-set service
is still advertised under `--verified-only`; see the [open policy item](../TODO.md#eos-cli-and-configuration).
The other network sessions are excluded by `--verified-only`. Unsupported
combinations are rejected before writes.
VLAN requests can change tagged membership; untagged membership is
inventory-only in the public API.
Other profiles and operations remain open unless the firmware limitation
has been verified.

| Profile | Fixture-qualified change-set scope |
| --- | --- |
| OpenWrt DSA GL-MT6000 `25.12.6 r33311-981c978eff` | Create or delete a syslog destination, or replace one existing enabled destination in one guarded write. VLAN and interface changes are outside session coverage. |
| TP-Link JetStream replay | VLAN and interface changes on the local in-memory replay. |
| TP-Link TL-SG108E | VLAN changes and physical port PVID and admin state. |
| TP-Link Easy Managed and Omada Agile | VLAN changes and physical port PVID and admin state on the eight listed draft profiles. |
| TRENDnet EdgeSmart S50ES/S80ES | VLAN changes and physical port PVID and admin state. |
| TRENDnet REST | VLAN and physical interface changes on profiles with a matched stock write bundle. Exact TEG-3102WS stock firmware also supports access VLAN moves and LLDP configuration in CLI file copy; only access VLAN moves are admitted to CLI copy under `--verified-only`. Logical interface changes and force overrides are outside session coverage. |
| TRENDnet RPC TEG-3284WS `1.00.003` / boot `2.00.001` | Distinct VLAN creates, updates and deletes. Interface changes are outside session coverage. |
| NETGEAR GS308T `1.0.5.12` | VLAN creates, renames, membership changes and deletes. Startup is unverified even though the firmware saves on VLAN Apply. |
| NETGEAR GS324T `1.0.0.43` | Membership additions on existing static VLANs and standalone physical PVID changes. `B1.0.0.5` also supports draft logical LAG access VLAN moves and physical member admin changes. VLAN creation, LAG membership edits, and other membership removal are outside session coverage. |
| SODOLA SL-SWTGW218AS V1.1/V1.9 | VLAN and physical port VLAN changes. `--verified-only` excludes this batch but retains independently qualified single writes. Draft HRUI profiles remain open. |

For AP profiles see [wireless device qualification](wireless/supported-devices.md).

### EOS configuration round trips

The [local copy command](cli.md#merging-a-local-configuration-file) uses the
native change-set scope above. A qualified batch writer alone does not
establish that a profile's running configuration can be exported and restored.

| Profile | Round-trip evidence |
| --- | --- |
| TP-Link SG2008 v4.30, `4.30.0 Build 20251111 Rel.67974` / boot `1.0.0` | **Replay only.** Exported VLAN names, physical interface descriptions, port administrative state, and EOS trunk stanzas for representable physical ports. Replaced a changed allowed list with the same native VLAN, verified both added and removed tags and unrelated state, and reapplied without writes. Independently changed native-format fixtures produced the expected EOS diff. Native VLAN moves, live CLI trunk edits, and stock hardware remain unqualified. |
| OpenWrt DSA GL-MT6000 `25.12.6 r33311-981c978eff` | **Native fixture.** An explicit UDP port is checked against the preconfigured native port and bound to the preview. Destination create, running and saved readback, and no-op reapply are verified at the driver boundary. Full CLI export and restore remain open. |
| TRENDnet REST TEG-3102WS `v1.0R` / `v1.00.16` / protocol `v3.01.347` | **Native fixture:** an ordinary access VLAN move verified destination membership, PVID change, source removal, and preservation of admission settings. LLDP enable and timer edits verified native batch readback and no-op reapply. **Operator-attested:** `switchport access vlan` is admitted under `--verified-only`. **Live preview:** complete exports previewed with no changes in default and verified-only modes; fields outside batch scope were checked for equality. **Hardware ingress learning:** admission `all` learned untagged and own-VLAN-tagged probes; `untagged-only` learned only the untagged probe. Neither learned an other-VLAN-tagged probe. Original admission and membership were verified afterward. Actual forwarding and live move execution are additional hardening. |

## Boot selection qualification

Fixture-qualified selectors are excluded by `--verified-only`. A successful
apply verifies the native next-boot selector; activation after reboot remains
unqualified. Open operations return `unsupported` until a driver qualifies
them. No firmware absence is claimed for the open entries.

| Driver and profiles | Firmware images | Configuration slots |
| --- | --- | --- |
| NETGEAR web JSON — GS308T `1.0.5.12` | **Fixture-qualified.** Stock `file_dualStatus` identifies current and next image and both versions. `file_dualConf` activates the selected image while preserving its description. | **Open.** The manual documents startup configuration export and image selection; an independent configuration selector has not been established. |
| NETGEAR legacy HTML — GS324T `1.0.0.43` | **Open.** [The user manual](https://www.downloads.netgear.com/files/GDC/GS324T/GS324T_GS324TP_GS348T_UM.pdf) documents activation, separate from reboot. The stock firmware registers Dual Image Configuration and Status; the authenticated form and readback still need fixtures. | **Open.** An independent native selector has not been established. |
| TRENDnet RPC — TEG-3284WS `1.00.003` / boot `2.00.001` | **Fixture-qualified.** `sysFW` identifies current and next image, `fwInfoEntry` reports versions, and `sysFW` updates only the next image ID. | **Fixture-qualified.** `sysConfig` reads both IDs and sets only `configStartUpConfigID`. Existing native export still uses the slot from the current boot. |
| TRENDnet RPC — TEG-3182WS, TEG-082WS, TEG-284WS, TEG-524WS | **Open.** Match the image selector to each exact stock profile. | **Open.** Demo slots require exact stock qualification. |
| TRENDnet REST and EdgeSmart — all listed profiles | **Open.** | **Open.** |
| TP-Link Easy Smart, Easy Managed and Omada Agile — all listed profiles | **Open.** | **Open.** |
| TP-Link JetStream — local replays | **Replay only.** Boot-image state is not in the captures. | **Replay only.** Vendor evidence describes startup file choices; recorded selectors are not available to the replay. |
| HRUI Smart-Web — SODOLA and Horaco | **Open.** | **Open.** |
| OpenWrt DSA — GL-MT6000 | **Open.** | **Open.** |

### NTP and SNTP

| Profile | Read evidence | Configuration changes |
| --- | --- | --- |
| NETGEAR GS324T `1.0.0.43` / `B1.0.0.5` | **Hardware-tested:** clock mode, polling interval, server settings and native attempt/update status. | **Hardware-tested:** XUI removed and restored the lowest-priority DNS entry in unicast mode, preserving the other servers and global time settings. Up to three entries, with optional port, priority and version; removing the last unicast server is refused. **Fixture-qualified:** explicit unicast activation with a priority-1 peer; the live switch was already active, so only the activation no-op was checked there. |
| NETGEAR GS308T `1.0.5.12` / `1.0.0.1` | **Hardware-tested:** Local Time and unicast, peer table and native attempt/update status. | **Hardware-tested:** added IPv4 and DNS peers in Local Time, explicitly enabled unicast, verified both peers and timezone/DST, and repeated activation as a no-op. Added and removed a third peer without changing the original two. A fresh successful update was observed. |
| TRENDnet RPC TEG-3284WS `1.00.003` / `2.00.001` | **Hardware-tested:** Local Time, unicast and the server table. Actual synchronization is not reported. | **Hardware-tested:** added primary IPv4 and secondary DNS peers in Local Time, then enabled unicast; verified mode, both peers, polling and timezone/DST. Repeated activation was a no-op. Removal of a sole primary in Local Time was qualified separately. Active SNTP and Cloud Time edits remain open. |
| TRENDnet RPC TEG-3182WS `1.00.003` | **Draft:** shares the TEG-3284WS stock image and requires the same System Time asset. | **Fixture-qualified** for Local Time peer edits and activation using the matched UI; hardware testing is open. |
| TRENDnet RPC TEG-082WS, TEG-284WS and TEG-524WS `3.01.015` | **Open.** The [vendor guide](https://downloads.trendnet.com/TEG-284WS/manual/Web_Smart_Switch_Series_Users_Guide.pdf) and demo show SNTP in a different System Time build. | **Open.** Qualify the stock RPC behavior for individual server edits. |
| TRENDnet REST TEG-3102WS `v1.0R` / `v1.00.16` / protocol `v3.01.347` | **Hardware-tested:** Local Time and unicast. The clock corrected after activation; native synchronization status and polling interval are not reported. | **Hardware-tested:** one operation enabled SNTP from empty Local Time and set IPv4 and DNS peers on port 123. Running readback verified both peers, mode and timezone/DST. Reapply was a no-op. Removing and restoring the secondary peer preserved unicast and the primary. |
| TRENDnet REST other exact stock 3102, 3524 and 7124 profiles | Matched stock System Time UI. | **Fixture-qualified:** activation can include initial peers; peer-only edits require active SNTP and retain a primary peer. The 3102/3524 form accepts ports; TEG-7124WS uses its address-only form and checks preservation of ports and DST. |
| TRENDnet REST demo-only profiles | **Open.** | **Open.** Demo contents do not qualify stock writes. |
| OpenWrt DSA GL-MT6000 `25.12.6 r33311-981c978eff` and `25.12.7 r33553-be3d18fc70` | Stock `system.ntp` section and matching `sysntpd` verified on the Office, Family and Master APs. | **Fixture-qualified:** address-only peer edits and explicit UCI `system.ntp.enabled` activation, with running-service verification. Preserves DHCP source settings and serving mode. Removing the last configured peer with the client enabled and serving disabled is refused. |
| TRENDnet EdgeSmart TEG-S50ES/TEG-S80ES `1.01.020` | `FW_Unsupported`: the matched stock CGI menu and EdgeSmart guide expose no NTP/SNTP configuration. | `FW_Unsupported`. |
| TP-Link Easy Smart TL-SG108E v4 `1.0.0 Build 20211021 Rel.58928` | `FW_Unsupported`: the exact stock management UI and [v4 guide](https://www.tp-link.com/us/support/download/tl-sg108e/v4/) expose no time-client settings. | `FW_Unsupported`. |
| TP-Link Easy Managed/Omada Agile and HRUI Smart-Web | **Open.** No native NTP/SNTP service has been qualified on these profiles. | **Open.** |
| TP-Link JetStream local replays | **Replay only.** The captures do not qualify native time configuration. | **Open.** Requires a qualified network path. |

`--verified-only` admits the exact GS308T, TEG-3284WS and TEG-3102WS
profiles above. Verification here covers running configuration. No
switch-wide save was issued during these tests; save acknowledgment and
persistence were not established.

### Firmware deployment

| Driver and profiles | Firmware deployment |
| --- | --- |
| OpenWrt — GL-MT6000 | **Fixture-tested deployment.** The connected shell uses `install source client:PATH destination image: reload` or `install source image-latest: destination image: reload`. Requires a stable `25.12.x` running build, a trusted SSH host key, root key authentication, and native validation of the image. Excluded by `--verified-only`. |
| NETGEAR GS308T and GS324T | **Open.** Both manuals document firmware upload to `image1` or `image2` separately from boot selection. Qualify uploads to an inactive bank that is not already selected for next boot. |
| All other profiles | **Open.** Image deployment is not qualified. Existing boot selectors retain their separate coverage above. |

On the GL-MT6000, `show images available` checks the stable release catalog
from the client, and `show images available detail` checks packages with
Attended Sysupgrade on the appliance. These read-only checks can run on
later stable release series. Firmware deployment requires a running build
in the `25.12.x` series.

## Management IPv4 write qualification

`management_ipv4_write` covers standalone static and DHCP changes on the
exact profiles below. Fixture-only writes are excluded by `--verified-only`.
Readback does not establish persistence after a reboot.

| Driver and profiles | Management IPv4 write evidence |
| --- | --- |
| TP-Link Easy Smart — TL-SG108E `4.0` / `1.0.0 Build 20211021 Rel.58928` | **Hardware tested.** Changed DHCP to a temporary static address, read back the same switch, then restored DHCP and confirmed the lease by MAC. `ip_setting.cgi` can explicitly acknowledge a change before the replacement address is reachable. |
| HRUI — SODOLA SL-SWTGW218AS `V1.1` / `V1.9` | **Hardware tested.** Changed the static address and restored it, switched to DHCP using an existing mapping, then restored static mode and verified the original settings. A generic HTTP response does not count as an acknowledgment. Other HRUI profiles remain open. |
| NETGEAR JSON — GS308T `1.0.5.12` / `1.0.0.1` | **Hardware-tested under `--verified-only`.** Changed DHCP to a different static address within the existing subnet, authenticated to the same switch there, and restored DHCP with `--verify-address` set to the original address. The management VLAN, prefix, gateway, and DNS matched the original settings. DNS changes remain preview-only. |
| TRENDnet EdgeSmart — TEG-S50ES and TEG-S80ES `1.01.020` | **Fixture-qualified.** Native forms preserve DHCP retry settings and the driver checks the management VLAN on readback. |
| TRENDnet REST — TEG-3102WS `v1.0R` / `v1.00.16` / protocol `v3.01.347` | **Hardware-tested:** Both directions of a static address change verified on the same device after the management service and uplink readback settled. The management VLAN, prefix, gateway, and DNS were preserved. `--verified-only` allows address changes within the existing subnet. Other IPv4 changes are fixture-qualified; startup persistence remains open. |
| TRENDnet REST — other exact stock 3102, 3524, and 7124 profiles | **Fixture-qualified.** The matched stock IPv4 form preserves management VLAN and untouched options and uses the firmware's autosave endpoint. Demo-only builds remain open. |
| NETGEAR legacy HTML — GS324T `1.0.0.43` / `B1.0.0.5` | **Hardware-tested:** changed the static address within the existing subnet, reconnected by chassis serial, and restored the original address. Both directions preserved the VLAN, prefix, gateway, and DNS. DHCP, BOOTP, and other settings are outside this writer's scope. |
| TRENDnet RPC — TEG-3284WS `1.00.003` / `2.00.001` | **Hardware-tested:** changed and restored the static address within the existing subnet using the stock interface edit form. Reconnected by base MAC and verified the original interface, VLAN binding, prefix, routes, and DNS. Use the current literal IPv4 address. DHCP and other fields remain open. |
| Other TRENDnet RPC, TP-Link Easy Managed and Omada Agile, OpenWrt DSA | **Open.** Native writes are not yet qualified. |
| Grandstream GWN772x — GWN7721P `V1.1A` / `1.0.7.105` | **Hardware-tested:** changed and restored static management IPv4 within the existing subnet via `PATCH /management/ipv4 --apply`, tearing down the prior single-session token on the new address and verifying same-device MAC, serial, prefix, gateway, and DNS readback (`verification: "verified"`). |
| TP-Link JetStream | **Local replay only.** The captures do not qualify a native address change. |

## Save and reboot qualification

Each row applies to the exact firmware profiles listed above. **Open** means
evidence or implementation is incomplete. `FW_Unsupported` is reserved
for capabilities verified absent on the exact firmware and reported as
`unsupported` at runtime. No profile below has that designation for save or
reboot. Power-loss recovery remains open for all network profiles.

[`show startup-config`](cli.md#inspecting-the-saved-startup-configuration) reuses
the independently verified saved VLAN decoders on the GS308T and TEG-3284WS
profiles below. It reads a partial saved view: VLAN IDs and names on GS308T,
VLAN IDs and the next boot slot on TEG-3284WS, and warnings based on each
profile's saved physical memberships. Reading the TRENDnet requires matching
current and next configuration slots.

| Driver and profiles | Save and next-boot state | Normal reboot and fresh-boot evidence |
| --- | --- | --- |
| OpenWrt DSA — GL-MT6000 | **Open.** Stock syslog writes already commit and verify their UCI package. Startup VLAN/PVID reads still need to compare committed `/etc/config/network` on the persistent filesystem with running state. | **Open.** The [matched stock release](https://downloads.openwrt.org/releases/25.12.6/targets/mediatek/filogic/) uses `system.reboot`. Fixtures can check the trusted SSH host key, board/build and factory MAC, and a changed kernel boot ID. |
| NETGEAR web JSON — GS308T `1.0.5.12` / `1.0.0.1` | **Hardware-tested.** Explicit save independently verified VLAN names, tagged and untagged physical membership, and physical port PVIDs in the exported startup file. Other saved fields were not compared. | **Hardware-tested.** Normal reboot verified by fresh authenticated chassis serial, base MAC, and uptime. VLAN membership, PVIDs, DHCP management settings, and SNTP peers survived. |
| NETGEAR legacy HTML — GS324T `1.0.0.43` / `B1.0.0.5` | **Open for writes.** Two authenticated HTTP text exports matched running VLAN names, all 26 physical PVIDs, and native per-port VLAN memberships. The [vendor manual](https://www.downloads.netgear.com/files/GDC/GS324T/GS324T_GS324TP_GS348T_UM.pdf) documents default autosave. A stock Save form exists, but it was absent from the live menu and explicit save completion and export freshness remain unqualified. | **Hardware-tested.** Normal reboot verified by fresh authenticated chassis serial, base MAC, and uptime. VLAN membership, PVIDs, static management IPv4, and SNTP configuration survived. |
| HRUI Smart-Web — SODOLA SL-SWTGW218AS `V1.1` / `V1.9` | **Open.** Authenticated stock UI exposes a separate Save form, and the backup decoded to the running physical VLAN names, memberships, and PVIDs. The export has not been tied to the next boot or to completion of an explicit save. | **Open.** The authenticated stock UI exposes a normal reboot separate from factory reset. It reports the chassis base MAC but no independent fresh-boot marker was found. |
| HRUI Smart-Web — other SODOLA and Horaco profiles | **Open.** Stock forms checked for the 215AS and Horaco drafts distinguish Save from Backup. Next-boot readback and completion remain unqualified. | **Open.** Stock forms distinguish reboot from factory reset. Exact transactions and independent fresh-boot readback remain unqualified. |
| TRENDnet REST — TEG-3102WS `v1.0R` / `v1.00.16` / protocol `v3.01.347` | **Open.** Web backup and native `copy startup-config` both read the persisted full configuration. A pending partial save survives a full save, takes precedence at boot, and is not reported by either export. | **Hardware-tested.** Normal reboot verified by fresh authenticated MAC, chassis serial, and uptime. VLAN membership, PVIDs, management IPv4, and SNTP settings survived the reboot. A separate startup save was not part of this test. |
| TRENDnet REST — other 3102, 3524, and 7124 profiles | **Open.** Matched stock UI bundles include a separate save action. | **Open.** Matched stock bundles distinguish normal reboot from reset and continuous-PoE reboot. Exact transaction and fresh-boot readback still need qualification. |
| TRENDnet RPC — TEG-3284WS `1.00.003` / `2.00.001` | **Hardware-tested.** With current and next slots matching, a fresh save to `config1` independently verified VLAN IDs, tagged and untagged physical membership, and all 28 physical PVIDs. | **Hardware-tested.** The same chassis returned with fresh uptime after normal reboot. VLAN names and memberships, PVIDs, management IPv4, SNTP, configured RSTP and LLDP, and BPDU passthrough matched the pre-reboot state. |
| TRENDnet RPC — TEG-3182WS and other TEG-3284WS profiles | **Open.** The UI has an asynchronous save. The current export reads the slot used at boot, which may differ from the next-boot slot. See [the slot and save evidence](adr/0013-layer2-cross-driver-qualification.md). | **Open.** Exact profile transactions and fresh-boot readback remain unqualified. |
| TRENDnet legacy RPC — 082WS, 284WS, and 524WS | **Open.** Demo assets describe async save and separate current/next selectors. Match the UI and startup image format to the exact stock profiles. | **Open.** Demo assets describe normal reboot and uptime. Verify the stock transaction and fresh-boot evidence for each model. |
| TRENDnet EdgeSmart — S50ES and S80ES | **Open.** Matched stock assets distinguish save and binary backup. Save completion and next-boot image decoding remain unqualified. | **Open.** Matched stock assets distinguish normal reboot from reset; authenticated base MAC and uptime are candidates for reconnect verification. |
| TP-Link Easy Smart — TL-SG108E `4.0` / `1.0.0 Build 20211021 Rel.58928` | **Open.** The v4 release history describes autosave on Apply. This build has a separate Save form, but the documented current-configuration backup is not established as an independent read of the next-boot image. | **Open.** The stock reboot form has a separate save option. The authenticated System Info page reports the base MAC and build; the browser's local countdown does not establish a new boot. |
| TP-Link Easy Managed and Omada Agile drafts | **Open.** All eight stock builds have a separate Save action and check for startup configuration before export. Qualify export freshness and decode the settings. | **Open.** The stock normal reboot polls a readiness response with no per-attempt identifier. Match the authenticated unit and obtain independent fresh-boot evidence. |
| TP-Link JetStream family replays | **Replay only.** Vendor evidence distinguishes current, next, and fallback configuration files. There is no network opener or startup image fixture. | **Replay only.** Existing captures provide static uptime and identity, with no reboot transition. This is a transport boundary, not a firmware limitation. |
| Grandstream GWN772x — GWN7721P `V1.1A` / `1.0.7.128` | **Open on `1.0.7.128`** (previously verified on `1.0.7.105`). On `1.0.7.128`, Grandstream changed `get_cfgfile` to export running configuration rather than only saved flash configuration, so `StartupConfigRead`/`StartupSave` are left unbound until an independent startup read surface exists. | **Hardware-tested:** `POST /system/reboot --apply` verified same-device MAC/serial and fresh uptime reset (`6329 s` → `15 s`) with clean post-boot readback. |

## Terraform and Ansible

Use the [read-only examples](automation.md#read-only-ansible-and-terraform-examples)
to collect inventory through the typed API. Mutations depend on the exact
profile and operation capabilities described above.
