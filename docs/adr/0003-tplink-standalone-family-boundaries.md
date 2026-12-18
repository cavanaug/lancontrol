# ADR 0003: Split TP-Link Easy Managed and JetStream protocols

- Status: Accepted for draft development
- Date: 2026-12-15

## Decision

Use the shared stock Easy Managed HTTP forms and inventory decoders across
the corresponding TL-SG and Omada Agile hardware. Keep the legacy Easy Smart
TL-SG108E behavior qualified separately: it has similar CGI vocabulary but a
different login page and inventory layout. Keep JetStream/Omada Access
and Omada Pro data formats separate from the Easy Managed form protocol.
An Omada controller is a different interface from a switch in standalone mode.

The Easy Managed demos use a GET to a static home page to start the demo.
Stock firmware instead contains a POST to `logon.cgi`, dynamic inventory
pages, and distinct CGI actions for VLAN membership, PVID, port settings, and
management IPv4. Implement against the stock contract. The stock images below
contain the same relevant CGI names and provide authenticated build identities
for exact profile checks. Confirm field semantics and response verification
per resource instead of inheriting all functions of the web UI.

## Easy Managed and Omada Agile evidence

| Candidate | Direct emulator | Matching stock firmware |
| --- | --- | --- |
| TL-SG208E 1.0 | [Demo](https://emulator.tp-link.com/TL-SG208E_emulator/index.html) | [1.0.1 Build 20250609 Rel.75246](https://static.tp-link.com/upload/firmware/2025/202507/20250711/TL-SG208E%28UN%29_V1.0_1.0.1%20Build%2020250609.zip) |
| TL-SG216E 1.0 | [Demo](https://emulator.tp-link.com/TL-SG216E_emulator/index.html) | [1.0.1 Build 20250609 Rel.76231](https://static.tp-link.com/upload/firmware/2025/202507/20250701/TL-SG216E%28UN%29_V1.0_1.0.1%20Build%2020250609.zip) |
| TL-SG205E 1.0 | [Demo](https://emulator.tp-link.com/TL-SG205E_emulator/index.html) | [1.0.1 Build 20250609 Rel.75246](https://static.tp-link.com/upload/firmware/2025/202507/20250702/TL-SG205E%28UN%29_V1.0_1.0.1%20Build%2020250609.zip) |
| TL-SG205PE 1.0 | [Demo](https://emulator.tp-link.com/TL-SG205PE_emulator/index.html) | [1.0.1 Build 20250609 Rel.75246](https://static.tp-link.com/upload/firmware/2025/202507/20250711/TL-SG205PE%28UN%29_V1.0_1.0.1%20Build%2020250609.zip) |
| TL-SG208PE 1.0 | [Demo](https://emulator.tp-link.com/TL-SG208PE_emulator/index.html) | [1.0.0 Build 20250610 Rel.54994](https://static.tp-link.com/upload/firmware/2025/202509/20250916/TL-SG208PE%28UN%29_V1.0_1.0.0%20Build%2020250610.zip) |
| ES208G 2.0 | [Demo](https://emulator.tp-link.com/ES208G%28UN%29%202.0%20emulator/index.html) | [2.0.0 Build 20260421 Rel.25651](https://static.tp-link.com/upload/firmware/2026/202607/20260714/ES208Gv2_en_2.0.0_%5B20260421-rel25651%5D_up.bin.zip) |
| ES205G 2.0 | [Demo](https://emulator.tp-link.com/ES205G%28UN%29%202.0%20emulator/index.html) | [2.0.0 Build 20260421 Rel.25651](https://static.tp-link.com/upload/firmware/2026/202605/20260512/ES205G%28UN%29_V2.0_2.0.0%20Build%2020260421.zip) |
| ES208GP 2.0 | [Demo](https://emulator.tp-link.com/ES208GP%28UN%29%202.0%20emulator/index.html) | [2.0.0 Build 20260516 Rel.11815](https://static.tp-link.com/upload/firmware/2026/202607/20260714/ES208GPv2_en_2.0.0_%5B20260516-rel11815%5D_up.bin.zip) |

In particular, Easy Managed management pages use an `ip_ds` record for
DHCP/static mode, management VLAN, address, mask, gateway, and manual/automatic
DNS. The ES208G adds DHCP Option 12. Keep that extra field out of this project's
management IPv4 intent unless it is deliberately supported.

The eight drafts use the stock cookie login. The v2 Omada Agile profiles use
HTTPS and require a certificate trusted for the management name or address.
The stock images contain a certificate for `localhost`; a device presenting
it at its management address fails verification. The separate HTTP login
uses the browser's public-key password transform and remains unqualified.
The VLAN and port write fixtures exercise VLAN create/update/delete, PVID,
and port administrative state with 802.1Q already enabled. Management IPv4
is read-only. The older ES205G v1 demo lacks the VLAN and port status data
needed for qualification.

The audited stock branches provide global and per-port loop observations,
paged IGMP groups, global IGMP configuration, and physical mirroring.
Fixture writes change global IGMP and report suppression together, then
read back the settings. For the three v2 Agile builds, a separate field
reports per-port IGMP fast leave. Mirroring reads reject ambiguous logical
LAG references. The alternate storm-control PPS and Kbps units are not
interchangeable.
The Easy Managed IGMP bitmap uses bit *n* for physical port *n*; bit zero
is reserved. Both Easy Smart and Easy Managed report an IGMP subscription
on a trunk once under its native `LAG<n>` label.

The [TL-SG108E v4 stock firmware](https://www.tp-link.com/us/support/download/tl-sg108e/v4/)
labels `trunk_info` membership **Static LAG Setting** and splits its two
groups across ports 1–4 and 5–8. The driver uses those group identifiers
and reports static mode. Packet counters, management IPv4, IGMP and loop
prevention are qualified by stock evidence and fixtures and remain outside
`--verified-only`.

On TL-SG108E `4.0`, `1.0.0 Build 20211021 Rel.58928`, the stock 802.1Q
configuration form submits `qvlan_mode=Apply` and `qvlan_en=1` or `0` to
`/qvlanSet.cgi`. The page warns that disabling clears 802.1Q settings.
Fixtures exercise both directions on the eight-port layout and reject
disabling a customized VLAN layout. The driver rereads VLAN mode, PVIDs,
physical ports, and management configuration after Apply.

## JetStream, Omada Access, and Omada Pro evidence

| Candidate | Direct emulator | Stock firmware reference |
| --- | --- | --- |
| SG2210P v5.30 | [Demo](https://emulator.tp-link.com/SG2210P-V5.30-Emulator/index.html) | [Vendor firmware catalog](https://support.omadanetworks.com/en/download/firmware/sg2210p/), demo-matched build `5.30.0 Build 20251203 Rel.69581` |
| SG2008 v4.30 | [Demo](https://emulator.tp-link.com/SG2008-V4.30-Emulator/index.html) | [Vendor firmware catalog](https://support.omadanetworks.com/en/download/firmware/sg2008/), demo-matched build `4.30.0 Build 20251111 Rel.67974` |
| S4500-8G v1 | [Demo](https://emulator.tp-link.com/S4500-8G%28UN%29/index.html) | [Vendor firmware catalog](https://support.omadanetworks.com/en/download/firmware/s4500-8g/), demo-matched build `1.0.0 Build 20230619 Rel.62796` |
| TL-SG3428MP v6.0 | [Demo summary](https://emulator.tp-link.com/TL-SG3428MP%20V6/data/systemSummaryConfig.json) | Demo build `6.0.4 Build 20231204 Rel.54055` |
| SG3428XMPP v1.0 | [Demo summary](https://emulator.tp-link.com/SG3428XMPP_V1/data/systemSummaryConfig.json) | Demo build `1.0.0 Build 20240409 Rel.58776` |
| SG3428XPP-M2 v1.20 | [Demo summary](https://emulator.tp-link.com/SG3428XPP-M2%28UN%291.20/data/systemSummaryConfig.json) | Demo build `1.20.0 Build 20231013 Rel.67516` |
| SG3428MP v6.20 | [Demo summary](https://emulator.tp-link.com/SG3428MP%28UN%296.20---0105/mv-ac3-min/data/systemSummaryConfig.json) | Demo build `6.20.0 Build 20231019 Rel.60485` |
| TL-SG3428X-M2 v1.0 | [Demo summary](https://emulator.tp-link.com/tl-sg3428x-m2/data/systemSummaryConfig.json) | Demo build `1.0.1 Build 20230410 Rel.67448` |
| TL-SG2008 v4 | [Demo](https://emulator.tp-link.com/TL-SG2008_V4_emulator/index.html) | [Vendor firmware catalog](https://support.omadanetworks.com/en/download/firmware/tl-sg2008/), demo-matched build `4.0.6 Build 20221130 Rel.42340` |
| SG3428 v2.40 and v3 | [v2.40 demo](https://emulator.tp-link.com/SG3428%28UN%292.40_Emulator/index.html), [v3 demo](https://emulator.tp-link.com/SG3428%203.0_Emulator/mv-ac5-lite-min/index.html) | Different demo generations; compare the native protocol before sharing profiles. |

The SG2008, SG2210P, and S4500 examples are good sources for sample inventory
and forms. The browser examples return static data; a download matching a demo
version does not itself establish that the browser's demo login and write
routes are the switch's native routes.

For the eight demo builds with matched data tables, use a local replay of the
JSON stores to exercise guarded VLAN and port reads and writes. Replay runs on
captured or synthetic data in memory. The `jetstream-fixture` target loads
`systemSummaryConfig.json`, `port.json`, `swtPortCfg.json`, `vlanPortCfg.json`,
`vlanCfg.json`, `swtLagTableCfg.json`, and `interface.json` from a local directory.
It cannot authenticate to a standalone switch or change a public emulator.
Optional stores add the switch-wide frame limit, operational spanning-tree
status, configured STP/RSTP bridge settings, and global IGMP. A missing
store does not change the support of existing seven-file captures. Enabled
configuration with a placeholder-only status summary qualifies the
configuration read; contradictory reported mode or enable state is rejected.

Source: [TP-Link emulator portal](https://www.tp-link.com/us/support/emulator/).
