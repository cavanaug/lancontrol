# ADR 0002: Keep TRENDnet REST and RPC as distinct families

- Status: Accepted for draft development
- Date: 2026-12-15

## Decision

Share the existing TRENDnet REST transport, inventory parsers, and guarded
VLAN/port mutators among variants using the same REST contract. Treat the
authenticated model/revision and port layout as profile data. Qualify write
UI bundles per firmware; a digest of a vendor demo is not a native write
fingerprint. Keep the RPC family separate: it uses different authentication,
session handling, and operations.

The same firmware file can carry multiple models. It is evidence for sharing
the transport, but not for sharing port counts or treating unrelated models as
aliases. Leave services unavailable on models for which the hardware or
build does not supply the necessary data.

## REST evidence

| Candidate | Emulator or product entry | Stock firmware evidence |
| --- | --- | --- |
| TEG-3102WS v1.0R | [Emulator](https://www.trendnet.com/emulators/TEG-3102WS_v1.0R/index.html) | [v1.00.16](https://downloads.trendnet.com/TEG-3102WS/firmware/TEG-3102WS_fw_v1.00.16.zip) is already hardware-qualified for VLAN and port operations. A read on this hardware returned management IPv4 settings at `/api/system/settings/mgmtinterface`, matching the demo schema. |
| TPE-3102WS v1.0R | [Emulator](https://www.trendnet.com/emulators/TPE-3102WS_v1.0R/index.html), demo firmware `v1.00.09` | [v1.00.16](https://downloads.trendnet.com/TPE-3102WS/firmware/TPE-3102WS_fw_v1.00.16.zip) contains the same `main.3a004a2c.chunk.js` bytes as the qualified TEG-3102WS bundle. The [v1.00.09 stock archive](https://downloads.trendnet.com/TPE-3102WS/firmware/TPE-3102WS_fw_v1.00.09.zip) remains historical protocol evidence; that build is now rejected with an upgrade warning. Both layouts have eight copper ports and two SFP+ ports; the TPE adds PoE. |
| TEG-3524S, TPE-3524S, and TPE-3524SF v1.0R | [TEG-3524S](https://www.trendnet.com/emulators/TEG-3524S_v1.0R/index.html), [TPE-3524S](https://www.trendnet.com/emulators/TPE-3524S_v1.0R/index.html), [TPE-3524SF](https://www.trendnet.com/emulators/TPE-3524SF_v1.0R/index.html) | [Shared v1.00.08 image](https://downloads.trendnet.com/teg-3524s/firmware/teg-3524s_tpe-3524s_sf_fw_v1.00.08.zip) lists all three models. Each has 48 copper ports and four SFP+ ports. The native bundle is `main.1efc273b.chunk.js`, SHA-256 `ae4cbcf229557d12c8a541ab960bcd2dc95f14d19ecc4ec49a472197c5c18b2f`. |
| TEG-7124WS v2.0R | [Emulator](https://www.trendnet.com/emulators/teg-7124ws_v2.0R/index.html), demo identity `v2.00.04` / `v2.00.05` | [v2.00.12 image](https://downloads.trendnet.com/TEG-7124WS_v2/firmware/TEG-7124WS_v2.00.12.zip) identifies protocol `3.01.372` and contains `main.70882c07.chunk.js`, SHA-256 `39f56fa12e2dbf3d988c2e12238e48c8f2c34735af20ff46d7538b71e583e51a`. The product specifies eight 10G copper ports and four SFP+ ports. Confirm the stock REST hardware string on a physical unit. |
| TPE-7124SBF | [Emulator](https://www.trendnet.com/emulators/TPE-7124SBF_V1/index.html), demo identity `v2.0.0` / `v1.00.07` | Read-only draft, eight copper and four fiber ports. Stock write bundle not qualified. |

The TEG-3102WS and TEG-3524S emulators can display dashboards entirely with
browser-side responses. The REST drafts require authenticated identity and
layout for reads. Builds with stock bundle and exact protocol evidence can
also exercise guarded VLAN, membership, PVID, admission, description, and
admin-state writes against local fixtures. All write-enabled drafts require
GVRP to be disabled and agree on membership across VLAN and per-port views.
The 7124WS also preserves BPDU/EAP settings and requires VTP to be disabled.
Demo-only bundles do not enable writes. The TPE-3102WS demo advertises a
VLAN membership beyond its displayed port layout; the driver rejects
out-of-range memberships. Management IPv4 apply remains unqualified.

The matching 3102 `v1.00.16`, 3524-series `v1.00.08` (`3.01.326`), and
7124 `v2.00.12` stock bundles extend Layer 2 reads to the exact stock
profiles and enable IPv4 previews. Fixture-qualified LLDP and guarded
SSH/Telnet listener changes require the same stock match. PoE reads
require a PoE board with the known budget, including the 410 W and 740 W TPE
3524 variants. The 7124 stock profile additionally exposes BPDU
passthrough and distinguishes learned DHCP bindings from static rows.
Older demo-only builds do not inherit the stock writes.
IGMP and MLD reads preserve global settings if the firmware omits the
configured VLAN version. The VLAN view is then marked unavailable. The
elected querier's version is operational state and does not substitute
for a configured version or count as a change to the write baseline.

For TEG-3102WS and TPE-3102WS `v1.00.16`, the stock dashboard in
`main.3a004a2c.chunk.js` gets the arrow location from
`mgmtInterface.uplinkPort` in the management-interface GET response. It
matches that number to a port in the chassis drawing. The bundle does not
establish how the firmware chooses the management uplink. The console
uses the same field and accepts only a qualified physical port ID.

The stock `v1.00.16` TEG/TPE-3102WS, `v1.00.08` 3524-series, and
`v2.00.12` TEG-7124WS bundles read
`GET /api/ports/sfpinfomation/{portId}` for their SFP information pages.
The lab TEG-3102WS returned `SFPInformation.SFP.Present=false` for both
cages; the UI's sample shows a populated report with a connector code.
The driver uses [SFF-8024 connector codes](https://members.snia.org/document/dl/26423)
for present modules and leaves media unknown when the response is absent
or ambiguous. The `portMediaType` layout field identifies the cage only.

The authorized TEG-3102WS reported the RSTP root port as a string where the
stock UI sample used a number. The operational reader accepts both. The
live configured RSTP table returned ten physical ports and eight LAG slots,
without the per-port administrative `enable` field. Reads preserve the
remaining fields and omit `enabled`; per-port writes still require a
complete native baseline.

The TEG-3102WS v1.0R `v1.00.16` stock bundle
(`main.3a004a2c.chunk.js`, SHA-256
`f68d4e5ce170688cea6bd13757fb9ce47747b342c058a7395ffa1a20761156e0`)
describes native SNMP at `/api/system/settings/snmp`. The global form
PATCHes `enable` and `engineID`. The user, group, and access create forms
each POST a one-row array to `/users`, `/groups`, and `/accesses`.
The UI uses `Priv`, `SHA` (SHA-1), and `AES_CFB128`; read-only access
uses empty `writeView` and `notifyView`. Local fixtures cover those shapes,
fresh readback, and enablement order. This evidence does not establish
live SNMP credentials, packet interoperability, or persistence.

## RPC and older-web evidence

The stock TEG-3284WS `1.00.003`, boot `2.00.001`, system object ID
`1.3.6.1.4.1.28866.3.8` exposes **Network → VLAN → Dynamic** through
`chunk-2d228c38.f5184ee2.js`. The authenticated
`GET /iss/specific/dynamic_fdb_table_data.js` uses `Port=0` and one-based
`From`/`To` ranges for the whole forwarding database. The reader follows the
browser's 40-row pages and treats its quoted literals as data. It preserves
physical port numbers and the stock `poN` names for logical ports. VLAN IDs
are meaningful in independent VLAN learning mode; the shared-learning
mode omits them. The matching stock hardware returned multiple pages of
learned entries through both `show mac address-table` and `api mac_table`.
The draft TEG-3182WS shares the exact matched Dynamic UI and uses its own
18-port layout. Both matching `1.00.003` profiles expose local and
configured LLDP, multicast groups, learned DHCP entries, MSTP mappings,
and loop port status after exact UI-module matching. Fixture-qualified
frame-admission changes preserve PVID and management path; the 3284WS also
qualifies guarded global loop detection. These new setters are excluded by
`--verified-only`.
Admission changes that accept untagged frames require untagged membership
in the PVID VLAN. A loop recovery value of zero is an explicit setting on
the stock firmware and is preserved. The DHCP reader excludes native
`Learning` rows from the established binding table.

The [TEG-3284WS v1 Physical Interface UI](https://www.trendnet.com/emulators/TEG-3284WS_v1/htmlpages/static/js/chunk-28d6a172.a41f2fa6.js)
uses `phyInfSpeed` from the [physical interface table](https://www.trendnet.com/emulators/TEG-3284WS_v1/htmlpages/iss/specific/phyInfEntry.js)
as an operational rate when the link is up and `phyInfMode` is Auto. The
driver follows that rule for firmware `1.00.003`. It leaves the negotiated
rate absent for down links, forced mode, and unknown codes.

| Candidate | Emulator | Observation |
| --- | --- | --- |
| TEG-3284WS v1.0R | [Emulator](https://www.trendnet.com/emulators/TEG-3284WS_v1/htmlpages/index.html) | Hardware-qualified RPC reference. |
| TEG-3182WS v1.0R | [Emulator](https://www.trendnet.com/emulators/TEG-3182WS_v1/htmlpages/index.html) | Vendor publishes [one v1.00.003 image](https://downloads.trendnet.com/TEG-3182WS_v1/firmware/FW_TEG-3182WS_3284WS_v1%281.00.003%29.zip) for this model and TEG-3284WS. The draft requires firmware `1.00.003` and OID `1.3.6.1.4.1.28866.2.56`; the emulator reports bootloader `2.00.001`. It has 16 copper and two SFP+ ports. VLAN and port writes require the qualified stock UI and a validated model-specific startup image. |
| TEG-082WS v2.5R | [Emulator](https://www.trendnet.com/emulators/TEG-082WS_v2.5R/index.html) | Read-only draft at firmware `3.01.015`, boot `1.00.014`, OID `1.3.6.1.4.1.28866.2.13`; native write UI and startup format are unqualified. |
| TEG-204WS v1.5R | [Emulator](https://www.trendnet.com/emulators/TEG-204WS_v1.5R/index.html) | Later Web Smart login surface to compare with TEG-082WS v2.5R. |
| TEG-284WS v1.5R and TEG-524WS v1.5R | [284WS emulator](https://www.trendnet.com/emulators/TEG-284WS_v1.5R/index.html), [524WS emulator](https://www.trendnet.com/emulators/TEG-524WS_v1.5R/index.html) | Read-only siblings of the TEG-082WS draft, with one logical port per copper/fiber combo. The [284WS v1.0R demo](https://www.trendnet.com/emulators/TEG-284WS_v1.0R/iss/login.html) instead redirects to a canned page. |
| TEG-30284 v1.0R and v2.5R | [v1.0R emulator](https://www.trendnet.com/emulators/TEG-30284_v1/iss/login.html), [v2.5R emulator](https://www.trendnet.com/emulators/TEG-30284_V2/index.html) | Different public UI shapes across revisions. The v2.5R demo reports `TPE-3284WSB` over RPC; no matching profile was added. |

The `3.01.015` RPC drafts expose counters, STP, LLDP, typed global IGMP and
loop configuration, frame admission, status, and configured and active
membership when the native LAG table reports it. Their write UI and
startup image remain unqualified. The
3182WS also validates its model marker, startup slot, and checksum before
returning a native backup. The 3182WS and 3284WS qualified UI has a shared
management IPv4 reader covering static and DHCP interfaces. The 3182WS
demo provides the [IPv4 interface](https://www.trendnet.com/emulators/TEG-3182WS_v1/htmlpages/static/js/chunk-56d1f948.26d18b05.js),
[route](https://www.trendnet.com/emulators/TEG-3182WS_v1/htmlpages/static/js/chunk-2d221a06.56f21fb6.js),
and [DNS](https://www.trendnet.com/emulators/TEG-3182WS_v1/htmlpages/static/js/chunk-2d20ef88.bdd9fe9c.js)
handlers. The qualified 3284WS hardware returned static management IPv4
settings, including its configured gateway and IPv4 DNS server. DHCP readback
and the 3182WS read path still need hardware verification.

## EdgeSmart CGI

| Candidate | Emulator | Stock firmware |
| --- | --- | --- |
| TEG-S50ES v1.0R, five copper ports | [Demo](https://www.trendnet.com/emulators/TEG-S50ES_v1.0R/login.html) | [Runtime 1.01.020](https://downloads.trendnet.com/TEG-S50ES/firmware/TEG-S50ES_FW_V1.01.020.zip) |
| TEG-S80ES v1.0R, eight copper ports | [Demo](https://www.trendnet.com/emulators/TEG-S80ES_v1.0R/login.html) | [Runtime 1.01.020](https://downloads.trendnet.com/TEG-S80ES/firmware/TEG-S80ES_FW_v1.01.020.zip) |

Both archives contain the same image. The drafts require authenticated
runtime `1.01.020` and boot `1.00.003`, with the respective port layouts.
The demos report `1.01.016` and boot `1.00.004` and include inconsistent
canned port data. The stock CGI and data-script protocol is separate from
REST and RPC. Local fixtures exercise VLAN create/update/delete, port
status, PVID and administrative state, and static management IPv4 reads.
The stock IPv4 form supplies static/DHCP mode, address, mask, and gateway;
it exposes no DNS setting. PVID and administrative state changes are separate
operations.

Stock EdgeSmart CGI scripts and exact fixtures add packet counters,
operational STP, loop detection, IGMP configuration and groups, and
the physical mirror session. The paged MAC reader covers the vendor's
4K-entry table. The form and manuals establish static trunk mode. LAG
inventory, MAC entries, and IGMP groups use `po1` and `po2` for logical
trunks; these replace the earlier bare numeric EdgeSmart LAG IDs.
Management IPv4 preview validates the stock form; applying management
changes still requires recovery qualification. Global IGMP edits require
an empty group table, no enabled trunks, and at most one live link. Mirror
edits use one session and one shared source mask for RX and TX and require
affected ports to be down and outside trunks. Configured STP timers, active
LAG membership, and startup format decoding remain unqualified.
Both writes verify the retained trunk masks even while trunking is disabled.

Sources: [TRENDnet emulator catalog, page 1](https://www.trendnet.com/support/emulators.asp?page=1),
[page 2](https://www.trendnet.com/support/emulators.asp?page=2), and
[page 3](https://www.trendnet.com/support/emulators.asp?page=3).
