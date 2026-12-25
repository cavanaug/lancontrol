# Follow-up work

For new models or protocol families to investigate, see the
[device support wishlist](docs/candidate-devices.md).

## Management IPv4 on every supported switch

Provide the same EOS commands and JSON resource for management IPv4 across
all supported switches. Qualify reads, dry-runs, and apply per profile for
static/DHCP mode, address and prefix (netmask), default gateway, and IPv4 DNS.
Record any fields or modes the hardware does not expose.

- [ ] NETGEAR GS308T web: qualify static-to-static changes, prefix and gateway
  changes, and DNS apply. DNS changes remain preview-only.
- [ ] NETGEAR GS324T web: qualify prefix, gateway, and DNS changes, and DHCP
  and BOOTP readback, previews, and apply.
- [ ] TRENDnet REST TEG-3102WS: qualify DHCP transitions and lease readback,
  prefix, gateway and DNS changes, and stock apply on the other profiles.
- [ ] TRENDnet TEG-3284WS web: qualify prefix, gateway, and DNS changes, and
  DHCP readback, previews, and apply.
- [ ] TRENDnet TEG-3182WS RPC: verify draft management IPv4 reads on hardware,
  then qualify dry-runs and apply.
- [ ] TRENDnet TEG-S50ES/TEG-S80ES EdgeSmart: verify fixture-qualified
  reads, previews, and apply with recovery on hardware.
- [ ] TRENDnet TEG-082WS, TEG-284WS, and TEG-524WS RPC: qualify management
  interface selection and the DHCP, route, and DNS read formats before
  exposing management IPv4.
- [ ] SODOLA SL-SWTGW218AS and TP-Link TL-SG108E: find and verify native
  active lease fields. The management IPv4 resource reports DHCP mode
  without the effective lease.
- [ ] TP-Link Easy Managed: qualify hardware reads, then add management
  IPv4 previews and apply. Confirm manual/automatic DNS and preservation of
  the management VLAN and DHCP options.
- [ ] GL.iNet GL-MT6000 running OpenWrt: verify static reads on hardware,
  distinguish saved configuration from active settings, and qualify
  dry-runs and apply.

Before enabling apply on a profile, test native writes with separate
authorization and a local recovery path. Verify the same device at its
new static address, and establish how to find and verify it after a DHCP
change. Treat a disconnect without verified readback as an uncertain outcome
and never replay an attempted write.

## Draft profile qualification

- [ ] TRENDnet REST: verify the exact stock login, identity, read payloads,
  and port layout on the 3524 series, TPE-3102WS, and TEG-7124WS. Test guarded
  writes and persistence on those builds. Qualify native bundles for the
  demo-only builds before enabling their writes.
- [ ] TRENDnet RPC: verify TEG-3182WS `1.00.003` writes and startup format
  on hardware. Qualify native write UI and startup validation for TEG-082WS,
  TEG-284WS, and TEG-524WS; verify media and LAG mappings on physical units.
- [ ] TRENDnet EdgeSmart: verify the `1.01.020` CGI login and exact revision
  on TEG-S50ES and TEG-S80ES. Test guarded VLAN and port writes on isolated
  hardware, including management VLAN and trunk protection.
- [ ] TP-Link Easy Managed: verify the stock login/session and exact builds,
  then test VLAN and port writes for both TL-SG and Omada Agile. Qualify
  the Agile HTTP login separately. Confirm whether hardware presents the
  embedded localhost-only certificate or a certificate valid for its
  management address.
- [ ] TP-Link JetStream/Omada: qualify standalone native authentication,
  populated LAG tables, and management IPv4 gateway and DNS before adding
  a network opener. Use the local replay for VLAN and port write tests.

The [TRENDnet ADR](docs/adr/0002-trendnet-rest-and-rpc-families.md) and
[TP-Link ADR](docs/adr/0003-tplink-standalone-family-boundaries.md) record
exact emulator URLs, firmware evidence, and unimplemented candidates.

## EOS CLI and configuration

- [ ] Qualify each writable configuration field for round trip by profile:
  export, parse, preview, apply on a different fixture baseline, verify native
  readback, and confirm a second apply is a no-op. The initial
  [`copy client:PATH running-config`](docs/cli.md#merging-a-local-configuration-file)
  uses qualified VLAN, interface, and syslog change sets. Extend native batch
  support for the other typed settings before advertising whole-file coverage.
  Include NTP mode and peer options, system and management settings, mirroring,
  topology, snooping, PoE, and QoS in the coverage review.
  For each supported Web UI field, test an independent native change against
  the EOS stanza diff. Audit existing reference-only output and replace it
  with qualified commands or omit it and record the missing mapping.
  The TEG-3102WS full export previews as a no-op. Add writable batches for
  its currently readback-only system metadata, management IPv4, NTP, spanning
  tree, snooping, and per-port QoS settings. Start with one currently
  comparison-only field and a different exact-profile fixture baseline;
  keep a same-device no-op preview separate from restore evidence.
- [ ] Complete [NTP/SNTP profile coverage](docs/supported-devices.md#ntp-and-sntp).
  Verify typed GS324T activation from a non-unicast mode and a fresh
  synchronization; its already-active no-op does not exercise activation.
  Qualify active-unicast peer edits on TEG-3284WS, and startup persistence
  separately. Verify writes on TEG-3182WS, other TRENDnet REST profiles and
  OpenWrt. Establish native support on older TRENDnet RPC and SODOLA profiles.
- [ ] Qualify EOS `switchport` configuration translation and native readback
  on the remaining switch profiles. Track access and trunk separately.
  SG2008 local replay now covers trunk export and allowed-list replacement
  with an unchanged native VLAN. Qualify native VLAN moves and direct EOS
  trunk editing separately; do not inherit replay evidence on stock devices.
  Keep the command and its effects consistent across the shell, one-shot
  commands, and configuration copy. The TEG-3102WS ordinary access move is
  fixture-qualified and operator-attested; live forwarding and move testing
  are additional hardening.
- [ ] Extend LAG write qualification to profiles beyond the existing REST
  implementation. Revisit timed commit only on devices that can roll back
  after the management connection is lost.
- [ ] Extend API change-set qualification across the remaining profiles and
  operation combinations in the [switch matrix](docs/supported-devices.md#api-configuration-sessions)
  and [wireless matrix](docs/wifictl/supported-devices.md). Start with GS308T
  and TEG-3284WS VLAN batches; GS324T existing-VLAN additions and physical
  PVIDs; and TEG-3102WS, TL-SG108E, and SODOLA VLAN plus physical-port
  changes. Verify native batch readback, partial outcomes, and persistence
  separately before promoting these operations.
- [x] Gate fixture-only SODOLA changesets under `--verified-only` without
  disabling independently qualified single writes.
- [ ] Complete management/web session inactivity timeout coverage across the
  remaining registered switch drivers (`show management web`,
  `management web idle-timeout MINUTES`, `GET`/`PATCH /management/web`).
  Live-read verified and fixture-write qualified on NETGEAR GS308T (`netgear`,
  0–60 min), NETGEAR GS324T (`netgearhtml`, 0–60 min), TRENDnet RPC
  (`TEG-3284WS`, 3–60 min), TRENDnet REST (`TEG-3102WS`, 0–10000 min), and
  OpenWrt LuCI (`GL-MT6000`, `sauth.sessiontime`, atomic UCI write); confirmed
  `FW_Unsupported` on Grandstream GWN7721P (`V1.1A` / `1.0.7.129`, fixed 1 min
  read-only via `show management web`), SODOLA (`SL-SWTGW218AS` `V1.9`), and
  TP-Link Easy Smart (`TL-SG108E`). Remaining work: live-verify writes on
  authorized hardware for GS308T, GS324T, TRENDnet RPC/REST, and OpenWrt, and
  survey TP-Link Easy Managed, TP-Link JetStream, and TRENDnet EdgeSmart when
  exact stock UI evidence is available.

## Switch diagnostics and operations

Expand these capabilities across registered switch drivers in order.
OpenWrt is outside this pass. Qualify stock and draft profiles separately,
record exact firmware limitations, and leave profiles with missing evidence open.

1. **Port mirroring.** Qualify live TRENDnet RPC writes with a verified way to
   restore the baseline. Establish whether the TEG-3284WS has a native reset that clears destination
   and sources. For TEG-S50ES/TEG-S80ES `1.01.020`, verify the existing
   disable-only behavior on hardware and qualify a separate clear only if an
   exact native operation and independent readback prove both fields are gone.
   Close the remaining legacy and offline replay gaps in the
   [port mirroring matrix](docs/supported-devices.md#port-mirroring).
2. **Cable diagnostics.** Qualify native result clearing or freshness on
   repeated tests where the firmware reuses the same result slot. Verify
   remaining exact stock and legacy RPC profiles that expose diagnostics.
3. **Remote syslog.** Establish the native destination port and removal
   behavior on the TRENDnet RPC profiles. Verify TEG-3102WS delivery at a
   severity that includes ordinary events. Qualify the remaining NETGEAR and
   TRENDnet REST write scopes and collector coverage on other profiles.
4. **Switch-loop controls.** Diagnose the TEG-3284WS live enable attempt.
   Qualify guarded global transitions on the other owned models with an
   isolated topology, and qualify the remaining legacy and replay profiles.
   Track per-port policy separately from global and operational status in the
   [loop detection matrix](docs/supported-devices.md#loop-detection-and-prevention).

## Switch save and reboot qualification

- [ ] Complete [boot selection qualification](docs/supported-devices.md#boot-selection-qualification)
  across the registered switch profiles. Capture the authenticated GS324T
  Dual Image Status and activation form. Verify GS308T firmware selection
  and TEG-3284WS firmware and configuration selection independently after
  authorized reboots. Establish native selector support on the other profiles.

- [ ] Track save, startup-state readback, software reboot, and power-loss
  recovery in the [support matrix](docs/supported-devices.md#save-and-reboot-qualification)
  for every switch driver and supported firmware profile. Implement reboot
  across all switch drivers. Distinguish explicit saves from auto-persisting
  changes. Mark verified firmware limitations `FW_Unsupported`; keep
  qualification and implementation gaps open.
- [ ] Qualify explicit GS324T Save availability, completion, and export
  freshness separately from autosave timing.
- [ ] Establish a supported way to detect the TEG-3102WS partial startup
  configuration that overrides a full save at boot. Neither full startup
  export reports the partial override.
- [ ] Tie the TL-SG108E and SODOLA Save/Backup paths to the actual next-boot
  state, and identify an independent fresh-boot signal for each.
- [ ] Extend offline fixtures for new save and reboot paths: success, stale save
  completion, wrong startup slot, unknown or mismatched startup state,
  unchanged boot evidence, wrong identity on reconnect, and timeout.
- [ ] For separately authorized lab tests, apply a reversible change, verify
  it in running and startup state, reboot, and compare configured state on
  the same device. Track IPv4, SNTP, and topology persistence separately from
  baseline reboot checks, including the fate of a known unsaved change. Use
  the [offline snapshot comparator](docs/driver-development.md#4-verify-the-public-behavior-and-report-the-result)
  for VLAN IDs, tagged/untagged membership, and port PVIDs. Use a separate
  controlled power cycle to qualify recovery from power loss. Neither
  test runs in default CI.

## Device qualification

- [ ] OpenWrt DSA: qualify STP and IGMP on a system where each is enabled.
- [ ] NETGEAR: qualify native backup transfers and GS324T loop protection.
- [ ] GS308T: qualify global IGMP writes, remote syslog, and system metadata.
  Live-check the expanded LAG, local LLDP, STP/MSTP, fast-leave, loop, and
  port isolation reads.
- [ ] GS324T: verify tagged membership changes on an existing inactive LAG
  and native logical-description set and clear. Qualify typed system
  metadata and remote syslog writes.
- [ ] TEG-3102WS: verify both RSTP/MSTP transition directions with a successful
  typed result, then bridge and port changes. Qualify the remaining stock
  LLDP, storm control, isolation, LAG/LACP, multicast, DHCP snooping,
  mirroring, QoS, MSTP, listener, and system metadata writes. Expand logical
  and forced uplink description evidence beyond the memberless `t8` case.
- [ ] TEG-3284WS: verify reverse global RSTP and LLDP toggles and the single-port
  and enable paths for BPDU passthrough. Qualify LLDP timer/port writers,
  frame admission, global loop detection, LAG member descriptions, and system
  metadata. Verify startup persistence of controlled topology changes.
- [ ] TL-SG108E: qualify standalone 802.1Q mode changes, VLAN membership,
  PVID and port admin writes, and stock diagnostics by resource.
- [ ] SODOLA: live-check STP root and per-port loop readback. Establish
  exact-stock evidence before adding other advanced setters. LLDP is absent
  on the SL-SWTGW218AS V1.1 / V1.9 stock surface; revisit only for another
  exact build or new evidence.
- [ ] Grandstream GWN7721P (`V1.1A` / `1.0.7.129`): qualify PoE delivery with
  a real powered device and populated SFP+ transceiver telemetry.

## Wireless qualification

- [ ] On the qualified `25.12.6` WLAN profile, verify native WLAN security
  edits and deletion, client disconnect and block expiry, and the stock BSS
  PPSK conversion/restoration with on-air association and DHCP. Verify
  key rotation, VLAN isolation, and reboot persistence independently.
- [ ] Qualify 2.4 GHz applies, upper-channel/DFS 5 GHz applies, country
  changes, and off-channel scanning on the qualified radio profile.
- [ ] Extend grouped WLAN configuration sessions to cover PPSK, native
  edits, repeated SSID edits, managed key replacement, and radio changes.
  The existing distinct managed WLAN batch still needs live verification.
- [ ] Qualify stock EAP773 v2 standalone authentication before adding a live
  Omada opener. Verify telemetry, disconnect, RF, native WLAN management,
  and PPSK beyond the existing local replay.

## Firmware deployment

- [ ] Hardware-qualify OpenWrt image installation: local image, Attended
  Sysupgrade, backups, keep/reset settings, and fresh-boot build and
  configuration readback after handoff.
- [ ] Verify the documented AP firmware workflow on a device without DSA.
  The standalone firmware API can connect without DSA; the connected switch
  shell requires DSA inventory. Align shell support and documentation.
- [ ] Qualify NETGEAR image upload and validation to an inactive bank that
  is not selected for the next boot. Record deployment support separately
  from boot selection, startup save, and reboot for other profiles.

## SNMP coverage

- [ ] Add independent IPv6 UDP wire tests and finish end-to-end coverage by
  driver, including opt-in OpenWrt SSH. Complete TEG-3102WS native
  walk/GETBULK verification and qualify native SNMPv3 provisioning separately.
- [ ] Complete stable logical interface and LAG mapping, effective VLAN/FID
  and VLAN-aware FDB mapping, LLDP indexing and aging, and counter width,
  scope, and continuity. Hardware-verify the projected VLAN/PVID, STP,
  LLDP, interface/chassis fields, and traffic counter deltas. Resolve the
  TEG-3102WS alias semantics and TEG-3284WS port 11 speed discrepancy.

See the [EOS CLI guide](docs/cli.md) and [supported devices guide](docs/supported-devices.md)
for current behavior.
