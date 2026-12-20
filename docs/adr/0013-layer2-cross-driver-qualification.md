# 0013: Layer 2 coverage across switch profiles

Status: Accepted for implementation.

## Decision

Use the same typed resource and shell semantics wherever a driver can
implement them. Advertise features individually on exact profiles. Profile
selection, a similar model name, or a shared menu label is insufficient
evidence that a feature behaves the same way.

Bind reads and writes independently. Read-only operational information,
including tables discovered on legacy or diagnostic interfaces, can be
useful without write support. Use separate capabilities when protocol,
scope, units, or lifecycle cannot be made equivalent. For example:

- An OpenWrt DSA Linux bridge can expose its kernel STP state without
  identifying which protocol a userspace STP daemon implements. Its common
  multicast-snooping enable bit does not establish independently writable
  IGMP and MLD services.
- Fixed LAG slots with static and dynamic modes do not establish native
  active/passive LACP per member.
- A switch-wide Ethernet frame limit, a physical L2 MTU and a routed
  interface MTU are different resources.
- DHCP bindings and ARP checks do not establish that an IP Source Guard
  implementation enforces IPv4 ingress bindings.

When bringing a capability to another driver, preserve the profile's native
identity, operating mode, management-path protection, locking, and readback.
Do not broaden an existing write handler to accept a field if that driver
cannot implement it; reject before any native mutation. Evidence from a
stock bundle can support exact-profile fixture work, but the resulting write
must remain excluded by `--verified-only` until qualified on hardware. Local
replay stays separate from network discovery.

## Implemented cross-driver evidence

The OpenWrt DSA reader uses the Linux
[bridge](https://github.com/torvalds/linux/blob/master/net/bridge/br_sysfs_br.c)
and [bridge-port](https://github.com/torvalds/linux/blob/master/net/bridge/br_sysfs_if.c)
attributes for the selected VLAN-filtering bridge. Kernel STP mode can report
its root ID, root path cost and a root interface when the port is a managed
DSA port. Userspace mode only establishes that the bridge reports STP
enabled. Per-port forwarding state is reported separately from role, and no
role is inferred from a forwarding state. A local SSH fixture covers a
physical root port; a read-only GL-MT6000 check returned the local bridge ID
and the five DSA ports.
The exact GL-MT6000 profile also reports the running `brport/isolated` flag.
Its MT7531 switchdev path updates peer forwarding masks, but the kernel flag
cannot verify that those ASIC writes succeeded. That hardware profile keeps
isolation read-only.

The GL-MT6000 audit checked the stock OpenWrt `25.12.6 r33311-981c978eff`
image against Linux `6.12.112` and the bundled rtnetlink decoder. Fixtures
cover netdevice `IFF_UP` independently of carrier, the effective timers for
kernel STP, and the shared bridge snooping flag. The image lacks a qualifying
MDB decoder, so the status marks multicast group membership unavailable.
For the MT7531 FDB supplement, a chip-only entry must be learned, unicast,
and present on a current DSA member of the selected bridge and VLAN. A
Linux bridge observation takes precedence over a chip-only sighting, and
conflicting chip-only locations are omitted. A read-only lab run returned
all five port statuses, the disabled bridge snooping flag, and learned MACs.

The exact TEG-3102WS read-only lab session confirmed the expanded Layer 2
resource shapes, including both fast-leave tables. The global QoS endpoint
omits `wrrWeight` in strict-priority mode, so the normalized read reports
an empty weight list. Live previews of IGMP and MLD fast leave and of a
staged mirror session preserved the running configuration.

The capability audit also exposed the existing typed interface-status
read as `api interface_status`. This preserves a profile's known link
states, negotiated speed and duplex, flow-control text, and SFP media without
substituting a value for unknown fields. Read-only calls returned 28 rows
on the matched TEG-3284WS and 10 on the matched TEG-3102WS. The shell's
BPDU passthrough display and staged configuration use the separate native service
qualified in [ADR 0019](0019-trendnet-rstp-enablement.md).

The read-only audit exercised 14 advertised diagnostics on the TEG-3284WS
and 20 on the TEG-3102WS. The learned MAC tables returned 71 and 27 rows,
respectively. The TEG-3284WS reported frame admission on all 28 physical
ports. The same run showed the live RSTP uplink on ports 24 and 8. New
mutations were tested against fixtures.

Flash save is a separate operation from running-state commit. The matched
TEG-3284WS stock UI starts an asynchronous `sysConfig` save and polls
`configOperStatus`. The quick-save UI targets `configCurrStartUpConfigID`,
the slot used for the current boot. The
[configuration UI](https://www.trendnet.com/emulators/TEG-3284WS_v1/htmlpages/static/js/chunk-5ffc870e.e1ff26fc.js)
reports `configStartUpConfigID` separately as the slot selected for the next
boot. The existing startup export reads the current-boot slot and verifies
the image's model marker and checksum. It does not establish which slot will
boot next or whether that slot contains the intended running configuration.
Qualifying `write memory` requires reading both selectors and verifying
the intended settings in the next-boot image. A mismatch between selectors
must block a save until that case is qualified.

For the TEG-3284WS `1.00.003` / boot `2.00.001`, the same configuration
view confirms a `CommonSet` on `sysConfig` with only
`configStartUpConfigID`. The separate
[firmware view](https://www.trendnet.com/emulators/TEG-3284WS_v1/htmlpages/static/js/chunk-8e7df472.cf5c2a28.js)
reads `fwActualBootImageId` and `fwNextBootImageId` from `sysFW`, reports
versions from `fwInfoEntry`, and sets `fwNextBootImageId` on `sysFW`.
The matching `TEG-3284WS_MIB_V1.00.003` identifies `fwInfoImageID` as the
table index and describes which transfer states indicate active maintenance.
Synthetic fixtures verify that each selector changes independently of the
currently booted slot or image. This qualifies the native request and
readback, not activation after reboot.

The matched TRENDnet UI also has a separate
[Reboot view](https://www.trendnet.com/emulators/TEG-3284WS_v1/htmlpages/static/js/chunk-2d0dea3e.565bb96d.js).
Its Normal option sends `sysReboot` with `rebRestart` set to `"1"`; the same
view has two distinct factory-reset options. This is UI evidence only. A
reboot capability still needs to establish that the same unit returned
after a fresh boot and that the intended configuration survived.

## Family coverage and gaps

This table describes evidence boundaries, not a claim that a device lacks
everything in the last column. Refer to the [support matrix](../supported-devices.md)
for exact hardware and firmware identifiers.

| Family or transport | Established Layer 2 evidence | Qualification still needed |
| --- | --- | --- |
| TRENDnet REST | Stock-qualified Layer 2 reads on the 3102, 3524, and selected 7124 builds; management previews and fixture writes per exact profile | Management IPv4 apply and recovery, jumbo completion, querier/router configuration readback, and distinct PoE/DAI qualification. |
| TRENDnet RPC | Matched 3284/3182 FDB, LAG, STP/MSTP, LLDP, loop, multicast and learned DHCP; fixture-tested frame admission and 3284 loop writes; legacy status, LAG, admission and global IGMP/loop reads | Legacy advanced UI qualification, fuller LACP and STP fields, storm-control units, and qualified LLDP/multicast/DHCP write contracts. |
| TRENDnet EdgeSmart | Packet counters, learned MACs, STP, loop detection, IGMP configuration and groups, static trunks, mirroring and IPv4 preview; guarded global IGMP and mirror edits | Configured STP timers, active trunk members, startup decode, and independent RX/TX source masks. |
| NETGEAR web JSON | Configured and active LAG members, LLDP neighbor/local reads, STP/MSTP, loop detection, IGMP/groups/fast leave, isolation, MACs and counters; fixture-tested global IGMP enable writes | Full LACP configuration, per-VLAN IGMP versions and adjacent setter contracts. |
| NETGEAR legacy HTML | LLDP neighbors, STP, MACs and counters, global IGMP settings and groups by multicast MAC | Exact LAG membership, local LLDP and loop settings. |
| NETGEAR Remote Diagnostics Telnet (historical) | VLAN/interface reads, port status, STP, MACs, configured and active LAG members, and LLDP local/neighbors | The Telnet client was removed after web management covered the same operations. |
| HRUI/SODOLA | STP, IGMP configuration and groups, loop configuration and per-port status, and configured versus active LAG membership | Native mutation contracts, LLDP and the remaining advanced services. |
| TP-Link Easy Smart | Static LAG membership, VLAN and interface state, packet counters, IPv4, loop prevention, and IGMP configuration and groups | Operational LAG membership, effective DHCP lease and DNS, and writes beyond existing VLAN/interface controls. |
| TP-Link Easy Managed / Omada Agile | LAG membership, interface state, loop observations, IGMP configuration and groups, physical mirroring, and fixture-tested global IGMP edits; Agile v2 also reads fast leave | Native PoE and other per-port setters, logical mirror destinations, and a separate model for mixed PPS/Kbps storm limits. |
| TP-Link JetStream replay | Standalone captures and simulated VLAN/interface edits; optional stores add frame limit, STP, and global IGMP reads | A populated LAG capture, management IPv4, and standalone live authentication. |
| OpenWrt DSA | Kernel STP and effective timers, Linux counters, VLAN and admin/link state, augmented MT7531 FDB, and shared bridge multicast snooping flag | MDB decoding, independent IGMP/MLD controls, LLDP daemon qualification, and hardware write/readback verification. |
