# Follow-up work

For new models or protocol families to investigate, see the
[device support wishlist](docs/candidate-devices.md).

## Management IPv4 on every supported switch

Provide the same EOS commands and JSON resource for management IPv4 across
all supported switches. Qualify reads, dry-runs, and apply per profile for
static/DHCP mode, address and prefix (netmask), default gateway, and IPv4 DNS.
Record any fields or modes the hardware does not expose.

- [ ] NETGEAR GS308T web (`1.0.5.12`, bootloader `1.0.0.1`): static and
  DHCP apply are fixture-qualified; validate transitions and recovery on
  hardware. DNS changes remain preview-only.
- [x] NETGEAR GS324T web: verify static address, prefix, gateway, and IPv4
  DNS reads on firmware `1.0.0.43`, bootloader `B1.0.0.5`.
- [ ] NETGEAR GS324T web: verify DHCP and BOOTP readback on hardware and
  qualify dry-runs and apply.
- [ ] TRENDnet REST: management IPv4 reads are implemented for TEG-3102WS
  and the draft profiles. The TEG-3102WS read matched hardware running
  `v1.00.16`. Stock IPv4 writes are fixture-qualified; verify apply and DHCP
  lease readback on hardware. Other builds remain open.
- [ ] TRENDnet TEG-3284WS web: verified a static management IPv4 read on the
  qualified UI, including address, gateway, and DNS. Qualify DHCP readback,
  dry-runs, and apply.
- [ ] TRENDnet TEG-3182WS RPC: verify draft management IPv4 reads on hardware,
  then qualify dry-runs and apply.
- [ ] TRENDnet TEG-S50ES/TEG-S80ES EdgeSmart: verify fixture-qualified
  reads, previews, and apply with recovery on hardware.
- [ ] TRENDnet TEG-082WS, TEG-284WS, and TEG-524WS RPC: qualify management
  interface selection and the DHCP, route, and DNS read formats before
  exposing management IPv4.
- [x] SODOLA SL-SWTGW218AS web: verify static address, prefix, and gateway
  reads on hardware `V1.1`, firmware `V1.9`. The web form has no DNS fields.
- [ ] SODOLA SL-SWTGW218AS web: static address change, DHCP transition,
  and restoration verified on `V1.1` / `V1.9`. Find native active lease
  fields; the management IPv4 resource still reports only DHCP mode.
- [ ] TP-Link TL-SG108E web: the DHCP server confirmed an active lease for
  the switch MAC. Static and DHCP apply and same-device readback passed on
  hardware. Qualify native active lease reporting: the management IPv4
  resource still reports only DHCP mode.
- [ ] TP-Link Easy Managed: qualify hardware reads, then add management
  IPv4 previews and apply. Confirm manual/automatic DNS and preservation of
  the management VLAN and DHCP options.
- [x] GL.iNet GL-MT6000 running OpenWrt: identify the management IPv4
  interface by the SSH server address. Verified the active DHCP prefix,
  default gateway, and IPv4 DNS on `br-lan.1`.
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

- [ ] Qualify EOS `switchport` commands against actual port membership, PVID,
  and admission behavior before replacing the current switchctl extensions.
  Keep the command and its effects consistent across the shell and one-shot
  sessions.
- [ ] Extend LAG write qualification to profiles beyond the existing REST
  implementation. Revisit timed commit only on devices that can roll back
  after the management connection is lost.
- [ ] Extend API change-set qualification across the remaining profiles and
  operation combinations in the [switch matrix](docs/supported-devices.md#api-configuration-sessions)
  and [wireless matrix](docs/wifictl/supported-devices.md). Verify native
  batch readback on authorized hardware before promoting fixture-qualified
  operations.

## Shared device inventory

- [x] Add `$XDG_CONFIG_HOME/lancontrol/config.yaml`, defaulting to
  `~/.config/lancontrol/config.yaml`, for `switchctl` and `wifictl`.
  Map device aliases to a host or explicit transport URL and an optional
  username. Resolve aliases through the existing `connect` and `--host`
  entry points, and offer them in console completion. Explicit username
  arguments take precedence; direct-host commands keep their existing behavior.
- [x] Keep web passwords inline as individually encrypted `password` fields
  using SOPS — https://github.com/getsops/sops. Listing aliases and connecting
  over SSH should work without decryption; SSH continues to use keys and
  known host keys. For a web login that needs a saved password, take the
  target and credentials from the same SOPS-verified config held in memory.
  Never write or log decrypted passwords.
- [x] Exercise alias and direct-host resolution, username precedence, and
  decryption failure with offline fixtures. Leave `switchctl-snmpd` and its
  configuration outside this work.

## Switch save and reboot qualification

- [ ] Complete [boot selection qualification](docs/supported-devices.md#boot-selection-qualification)
  across the registered switch profiles. Capture the authenticated GS324T
  Dual Image Status and activation form, qualify native firmware and
  configuration selectors independently, and verify activation after an
  authorized reboot on the fixture-qualified profiles.

- [ ] Track save, startup-state readback, software reboot, and power-loss
  recovery in the [support matrix](docs/supported-devices.md#save-and-reboot-qualification)
  for every switch driver and supported firmware profile. Implement reboot
  across all switch drivers. Distinguish explicit saves from auto-persisting
  changes. Mark verified firmware limitations `FW_Unsupported`; keep
  qualification and implementation gaps open.
- [ ] Expose `write memory`, `reboot`, and equivalent typed API actions only
  where qualified. Save verifies the relevant configuration selected for
  next boot; reboot verifies the same device returned with a fresh boot.
  A lost response or unverifiable outcome after a request is attempted
  must not trigger an automatic retry.
- [ ] Use offline fixtures in CI for save and reboot: success, stale save
  completion, wrong startup slot, unknown or mismatched startup state,
  unchanged boot evidence, wrong identity on reconnect, and timeout.
- [ ] For separately authorized lab tests, apply a reversible change, verify
  it in running and startup state, reboot, and compare configured state on
  the same device. Use the [offline snapshot comparator](docs/driver-development.md#4-verify-the-public-behavior-and-report-the-result)
  for VLAN IDs, tagged/untagged membership, and port PVIDs. Use a separate
  controlled power cycle to qualify recovery from power loss. Neither
  test runs in default CI.

## Device qualification

- [x] GL.iNet GL-MT6000 running OpenWrt: verify negotiated speed/duplex,
  Linux interface packet counters, and VLAN-aware learned MAC addresses
  from the kernel bridge table on wired DSA ports.
- [ ] OpenWrt DSA: qualify STP and IGMP on a system where each is enabled.
- [ ] NETGEAR: qualify native backup transfers and GS324T loop protection.
- [x] TRENDnet TEG-3284WS: verify the paginated learned MAC table on the
  `1.00.003` stock profile.
- [ ] TRENDnet TEG-3284WS: qualify decoding VLAN membership and PVIDs from
  the native startup image.
- [x] TP-Link TL-SG108E: verify authenticated identity and inventory on live
  hardware `4.0`, firmware `1.0.0 Build 20211021 Rel.58928`. The switch
  reported eight physical ports, one VLAN, and no configured LAGs.

See the [EOS CLI guide](docs/cli.md) and [supported devices guide](docs/supported-devices.md)
for current behavior.
