# 0018: NETGEAR stock IGMP and spanning-tree evidence

Status: Accepted for fixture qualification.

## Profiles and evidence

| Switch | Exact authenticated identity | Stock source |
| --- | --- | --- |
| GS308T | Firmware `1.0.5.12`, bootloader `1.0.0.1`, 8 copper ports and 8 logical LAG slots | [NETGEAR release](https://kb.netgear.com/000065851/GS308T-GS310TP-Firmware-Version-1-0-5-12), ZIP SHA-256 `fc0994c9ccbab2e8115512587c6911f24067918537fb75b0df9841c4ef2ce368` |
| GS324T | Firmware `1.0.0.43`, bootloader `B1.0.0.5`, 24 copper ports, 2 SFP slots and 8 logical LAG slots | [NETGEAR release](https://kb.netgear.com/000065117/GS324T-GS324TP-Firmware-Version-1-0-0-43), ZIP SHA-256 `7d6e02773967c6ea7bbd9d62719c9fc953335f062245b9574abd713b7d318764` |

The profiles match the model and firmware. The web identities report the
bootloader for inventory but do not report a separate hardware revision.
The stock archives were inspected offline. The model-specific loopback tests
use synthetic device state.

## GS308T global IGMP

The GS308T image's `switch_mcast_igsGlobal.html` and `js/url.js` establish
GET and POST for `mcast_igsGlobal`, with the radio values `igsState` and
`vlaidIgmpState` (stock spelling). The bundled CGI confirms both fields in
GET and the setter. The VLAN dependency table `mcast_igsVlan` explicitly
returns `{"igsVlans":null}` when it has no rows.

`igmp_config` provides the configured global mode and IPv4
header validation. Its global `enabled` intent changes only the global
enable setting and preserves IPv4 header validation in the native form.
Plan and apply reject an enabled snooping interface, a snooping or querier
VLAN, an enabled global querier, and incomplete or active multicast-router
policy. Native `mcast_igsRtIntf` and `mcast_igsRtVlan` cover that router policy
separately for the physical ports and logical LAG slots. The apply shares the
GS308T's serial-based lock and authenticated identity checks, rejects a stale baseline, and checks
the configuration and policy dependencies again on readback. The writer
is excluded by `--verified-only`. It is fixture-qualified and has no verified
hardware apply. Per-VLAN policy, report suppression and independent IPv4 header
validation writes are not exposed on this profile.

The GS308T LLDP properties form `lldp_prop` establishes timers and fast-start
count but has no global enable field. It does not establish the common global
LLDP configuration contract. A GS324T IGMP form route and the release notes
establish available UI settings, but the complete stock submission and safe
readback were not established for that profile.

## GS308T firmware image selection

The GS308T stock `maintain_file_dualStatus.html` and `file_dualStatus` GET
handler report `curAct` and `nextAct` as `image1` or `image2`. The handler
omits the version field for a bank whose firmware header is unavailable.
The `file_dualConf` form uses `imgName` values `0` and `1` and activates a
bank with the `imgActive` checkbox. The stock setter also writes
`imgDescriptor`, so the driver reads and preserves that field and omits
`imgDelete`. Post-apply reads check the new next-boot bank, the still-running
bank, both versions, and the preserved description.

The GS324T `1.0.0.43` stock XUI templates expose separate Dual Image Status
and Configuration pages. The Status template identifies the two bank versions
as `v_4_2_2` and `v_4_2_3`, and the current and next-boot image as `v_4_2_4`
and `v_4_2_5`. The [reduced status fixture](../../internal/drivers/switching/netgearhtml/testdata/gs324t-boot-status.html)
uses those stock fields with synthetic values.

The Configuration template distinguishes Image Name (`v_4_1_1`), Image
Description (`v_4_2_1`), Activate Image (`v_4_3_1`), a hidden write-only
activation field (`v_4_3_2`), and Delete Image (`v_4_4_1`). Authenticated
status and configuration captures still need to establish populated options
and empty-bank representation. The exact activation submission and native
readback remain open; the JSON transaction applies only to the GS308T.

## Operational STP

The GS308T JSON `stp_conf` stock template and GET handler identify `bridgeId`,
`desgRootBridgeId`, `desgRootPort` and `desgRootCost`. The GS324T XUI
`stpConfiguration.html` status fields follow the field order in
[NETGEAR's user manual, table 33](https://www.downloads.netgear.com/files/GDC/GS324T/GS324T_GS324TP_GS348T_UM.pdf):
the bridge ID, designated root ID, root path cost and root port are in
status rows 1, 5, 6 and 7. These are CST root fields, separate from the
regional root fields later on the same page.

Both drivers add topology to their existing web STP reader without a new
request. They preserve a reported root cost of zero and only report the root
port when it matches a managed physical or logical interface. Root-election
fields are omitted when STP is disabled.

## Coverage audit

The GS308T stock web forms and fixtures establish configured versus active
LAG membership, local LLDP identity, configured spanning tree and MST
settings, joined IGMP groups and per-port fast leave, loop detection and
protected-port isolation reads. The GS324T XUI reader now exposes global
IGMP configuration and observed groups by multicast MAC. Both models keep
protected-port isolation read and write qualification independent.

The former GS308T Remote Diagnostics Telnet profile used its own command responses
for port status, configured and active LAG membership, LLDP identity and
neighbors, and spanning tree. It accepted the documented disabled-STP status
with its BPDU suffix and parsed LLDP rows using the stock columns, since
system names can contain pipes. Web management now covers these operations.
The web profile's SSH listener setting does not qualify NETGEAR SSH login
or diagnostics. GS324T loop settings still need exact XUI fixtures.

## GS324T LAG inventory and tagged VLAN membership

The GS324T `1.0.0.43` stock archive's `lagConfiguration.html` XUI table
separates the logical ID, Static/LACP mode, and active ports. Its browser
code opens `/switching/lag/trunk_cfg.html?p=N` for the selected LAG. The
membership view's `hiddenPortMem` supplies the configured members shown by
Current Members, independent of the active list.

The existing VLAN Membership form includes eight logical slots after the
26 physical ports. The NETGEAR manual's **Configure VLAN Membership**
section documents tagging and removing entries on LAG interfaces. For an
existing static VLAN, the driver can change only the tagged membership of
an existing LAG, checking the configured members against physical port
status. It requires both an empty active list and down links on all members.
The write uses the existing serial-number lock, preserves unrelated bitmap
slots, and verifies the VLAN, LAG membership, and raw member VLAN/PVID
readback. These additions are fixture-tested and excluded by
`--verified-only`; no hardware apply or save was verified.
