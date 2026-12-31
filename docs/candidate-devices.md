# Device support wishlist

**lanctl** — https://github.com/cavanaug/lancontrol

Help us bring consistent VLAN and port automation to affordable smart and
web-managed switches. The list below is a research backlog: a model listed
here is a lead, not a compatibility or availability claim. Check the
[support matrix](supported-devices.md) for implemented profiles and
[follow-up work](../TODO.md#draft-profile-qualification) for drafts that
need hardware validation.

## Where to start

If you already own a listed switch, start with the exact model printed on
its label. Hardware revisions sold under the same name can use different
protocols. Model and firmware identification, a public firmware link, a
command reference, or a sanitized read-only fixture are all useful
contributions on their own.

A switch is a good fit when it supports 802.1Q and its native CLI does not
cover day-to-day switch configuration. Check the exact model and revision.
Classify the CLI as **solid**, **limited**, **none documented**, or
**unknown**. Exclude a new candidate on CLI grounds only when a documented,
supported, accessible native CLI covers VLAN creation and deletion, tagged
and untagged membership, PVID, physical interface inventory and admin state,
readback, and a predictable configuration/save workflow. Consider port
descriptions and frame admission where implemented; one optional gap does
not disqualify an otherwise capable CLI. A serial connector, SSH prompt,
diagnostic shell or Lite CLI alone does not settle the question. Keep unknown
cases on the list and keep existing support.

## First research wave

Start with GS308E, DGS-1100-08V2, GS1200-8, GS1900-8, or LGS308. Include
one newer NETGEAR multigig model when comparing protocol generations.
Pick a representative firmware and confirm its behavior before expanding
to siblings. The priority reflects likely protocol reuse and useful lab
coverage, not retail sales rankings.

| Family to investigate | Start here | Related leads | Evidence that would help |
| --- | --- | --- | --- |
| NETGEAR Plus / Easy Smart | GS308E | GS105E, GS108E, GS116E | Use the [NETGEAR documentation](https://docs.enterprise.netgear.com/en/switches/easy-smart-managed-switches) to find the exact firmware and CLI reference. Compare login and read formats with the existing NETGEAR families. |
| NETGEAR Essentials and multigig Plus | GS305EP, MS308E | GS305E, GS308EP, GS316EP, MS305E, MS108EUP, XS512EM, XS724EM | Check whether the E/EP or multigig models share the GS308E protocol or need separate handling. |
| D-Link DGS-1100 V2 | DGS-1100-08V2 | -05V2, -16V2, -24V2, -08PV2, -24PV2 | Start with the [product family](https://www.dlink.com/en/products/dgs-1100-v2-series-gigabit-smart-managed-switches). Confirm exact hardware/firmware, auth, native VLAN tables and asymmetric VLAN behavior. |
| Zyxel GS1200 | GS1200-8 | GS1200-5, GS1200-5HP, GS1200-8HP | Use the [vendor catalog](https://www.zyxel.com/us/en-us/products/switch) to confirm suffixes, physical revisions, and the native web protocol. |
| Zyxel GS1900 | GS1900-8 | GS1900-8HP, GS1900-10HP, GS1900-16, GS1900-24, GS1900-24E, GS1900-48 | Find a revision-specific CLI reference and stock firmware. Verify core CLI coverage and web generation before grouping models. |
| Linksys legacy Smart Gigabit | LGS308 | LGS308P, LGS308MP, LGS318, LGS318P, LGS326, LGS326P, LGS326MP | Start with [Linksys support](https://support.linksys.com/kb/article/868-en/). Check the older web-managed generation separately from later models with CLI documentation. |

## Additional research leads

| Family to investigate | Representative candidates | Open question |
| --- | --- | --- |
| MikroTik SwOS / SwOS Lite | CSS326-24G-2S+RM, RB260GS, RB260GSP, CSS610 series | Compare the [SwOS](https://manual.mikrotik.com/docs/bridging-and-switching/swos/crs3/) and Lite protocols. Confirm the running OS on dual-boot hardware; RouterOS is a different interface. |
| D-Link DGS-1210 Web Smart | DGS-1210-10, -16, -28, -52 and PoE variants | Check the exact hardware generation and native CLI; distinguish DGS-1210/ME. |
| Zyxel GS1915 and multigig web-managed | GS1915-8EP, XGS1250-12, XGS1210-12, XMG1915-10E, XMG1915-18EP | Establish standalone management and where protocol boundaries fall. |
| HPE Aruba Instant On / OfficeConnect | 1830, 1930, 1960, 1820, 1920S | Check [local switch mode](https://arubainstanton.com/techdocs/en/content/get-started/switch-local-mode.htm), exact CLI coverage, and whether cloud access is needed. Screen 1920 and 1920S separately. |
| QNAP QSW managed / QSS | QSW-M2108-2C, QSW-M408, M2106, M1208, M2116 | Check QSS and QSS Pro separately. Assess native VLAN operations before classifying [SSH access](https://www.qnap.com/en-us/how-to/faq/article/what-are-the-additional-ports-on-the-qsw-managed-switch-series). |
| Linksys newer Smart Gigabit | LGS310C, LGS328PC | Check exact model CLI coverage. A [related CLI guide](https://downloads.linksys.com/support/assets/others/MAN_LGSLXXX_LNKPG-00878_Rev_A00.pdf) is a lead, not proof for either model. |
| Buffalo Business Smart | BS-GS2008, BS-GS2016, BS-GS2024, BS-GS2048 | Confirm local management, exact firmware and availability. |
| Grandstream Lite Managed | GWN7711, GWN7711P, GWN7710R, GWN7721, GWN7721PE | `GWN7721P` (`V1.1A` / `1.0.7.105`) is now implemented in the [Grandstream GWN772x family](supported-devices.md#grandstream). Check the [GWN771x manual](https://documentation.grandstream.com/knowledge-base/gwn771x-user-manual/) and exact hardware/firmware evidence before adding GWN771x or sibling GWN7721/GWN7721PE profiles; treat GWN78xx CLI-managed lines separately. |
| Budget multigig / OEM | NICGIGA S25-0501-M, MokerLink 2G05210GSM, XikeStor SKS3200M-4GPY2XF, Hasivo S600WP-5GT-2S+SE, YuanLey YS25-0402M, VIMIN VM-S250501M | Compare with the existing SODOLA/HRUI Smart-Web family. Establish login, session, request format, VLAN bitmaps, and native port mapping before reusing it. A familiar UI, chipset, or brand is only a hint. |

## Follow-ons for families already in the repo

- **TP-Link Easy Smart:** TL-SG105E, TL-SG116E, TL-SG1016DE, TL-SG1024DE,
  TL-SG105PE, TL-SG108PE, TL-SG1016PE, TL-SG1218MPE. Compare exact revisions
  with TL-SG108E. Keep Easy Smart separate from Easy Managed until the
  protocol matches are demonstrated.
- **TP-Link Omada Agile:** ES216G, ES224G, ES206X-M2, ES210X-M2. Check the
  authenticated profile, local login generation, and HTTPS requirements.
- **TRENDnet:** TEG-30284, TPE-TG50ES, TPE-TG82ES. Check the
  [TRENDnet ADR](adr/0002-trendnet-rest-and-rpc-families.md) before assigning
  a family; a shared model prefix does not establish compatibility.
- **NETGEAR Smart Managed Pro:** GS310TP, GS108Tv3, GS110TPv3, GS716T, GS724T,
  GS748T. Check the exact revision and native CLI first, then compare with
  the GS308T web driver.
- **SODOLA/HRUI Smart-Web:** Other builds of SL-SWTGW215AS, plus SL-SWTG124AS, SL-SWTGW2216AS,
  SL-SWTGW2224AS, SL-SWTGW2C8F and the SL902-SWTGW215AS/218AS/124AS variants.
  Compare authenticated identity, login/session semantics, VLAN payloads,
  and port layout with the [existing HRUI profiles](supported-devices.md#hrui-smart-web-drafts).
- **Other web-managed candidates:** Horaco ZX-SWTGW215AS, HC-SWTGW218AS and
  HC-SWTGW124AS, Lianguo ZX-SWTGW215AS, Ampcom WAMJHJ-8125MNG, KeepLink
  KP-9000-9XHPML-X, Goodtop ZX310S-8T2XS, and UGREEN CM933. Verify each
  device's native CLI coverage, authenticated identity, port layout, and
  statistics before assigning it to a driver family.

## Wireless candidates

- **Aruba Instant AOS-8 AP-515:** [SSH-first support specification](wireless/aruba-instant-intake.md)
  with live read evidence on `8.13.2.0 LSR` (build `95415`). The first
  milestone is radio and WLAN inventory in Standalone mode. The current
  hardware evidence is from a one-member cluster, not Standalone qualification.
  Cluster configuration stays in Aruba's native tools; Single AP requires
  separate SSH reachability and read parity before admission.

## Offer evidence or propose another device

Use the [issue tracker](https://github.com/cavanaug/lancontrol/issues) to
share evidence or coordinate work, or send a PR with a catalog improvement,
fixture, or profile. Follow the [contributor guide](../CONTRIBUTING.md)
and [driver development checklist](driver-development.md) for code changes.
Include what you can confirm:

- Exact model, hardware and firmware revision, bootloader or UI revision
  where relevant, port count and media, and standalone management mode.
- CLI classification and source. Note which core operations you found and
  which remain unknown.
- Vendor product, manual, firmware and exact emulator links where available.
  If useful, include the retail URL or ASIN and observation date; use retail
  listings to identify devices, not to establish protocol support.
- Likely driver family, what you directly observed, what was fixture-tested
  or tested on hardware, and the smallest remaining gap. Separate inventory,
  planning, apply, readback, and persistence.

Use vendor documentation and public demo assets for research. Share
sanitized response examples rather than credentials, tokens, real management
addresses, native backups, or copies of vendor firmware. A successful demo
Apply does not count as hardware evidence; leave public demos unchanged.
