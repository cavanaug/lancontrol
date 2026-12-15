# Supported devices

**switchctl** — https://github.com/cavanaug/switchctl

[GL.iNet](#glinet) · [NETGEAR](#netgear) · [SODOLA](#sodola) ·
[TP-Link](#tp-link) · [TRENDnet](#trendnet)

Find your model and check its hardware revision, firmware, and connection
method. A different revision, build, or connection method can have different
capabilities. If your model is missing, see the
[device support wishlist](candidate-devices.md).

- **Hardware-tested:** Verified on a physical device with the configuration shown.
- **Fixture-tested:** Tested with local examples of device responses. The
  TL-SG108E is an established entry awaiting a live retest. Builds marked
  **Draft** still need hardware verification.
- **Offline only:** Reads saved data and simulates changes without connecting
  to a switch.

Draft builds are enabled by default. Use `--verified-only` with the shell,
`command`, or `api` to exclude draft builds and offline replay.
The API marks drafts with `draft: true` in the device information; the shell
marks them in `show version`.

## GL.iNet

### GL-MT6000

**Hardware-tested:** OpenWrt `25.12.6 r33311-981c978eff` on `glinet,gl-mt6000`
(`mediatek/filogic`), with `br-lan` and ports `lan1`–`lan5`.

- **Connect:** Use `ssh://[USER@]HOST[:PORT][/BRIDGE]` with a known host key
  and SSH public-key credentials. The shell and `command` can also detect a
  public LuCI landing page on a bare host and switch to SSH.
- **Read-only:** VLAN IDs, tagged and untagged membership, and effective PVIDs.
  The console shows link state, negotiated speed and duplex, Linux interface
  packet counters, and VLAN-aware learned MAC addresses from the kernel
  bridge table on wired DSA ports. The counters and MAC table may omit
  traffic and entries visible only to the switch chip. Local-only VLANs
  are included; non-DSA ports such as Wi-Fi interfaces are excluded.
  VLAN names and backups are unavailable.
- **Management IPv4:** Read the [running management settings](automation.md#management-ipv4)
  for the IPv4 address used by SSH. DHCP was verified on `br-lan.1`; static
  status was tested with fixtures. Preview and apply are unavailable.

OpenWrt support is checked on the running device. It requires a VLAN-filtering
DSA bridge, matching UCI and kernel membership, and the `ucode` `rtnl` module.
Select the bridge explicitly if more than one qualifies. A session stays on
the bridge selected at login. The tested build above does not qualify the
entire OpenWrt `25.12` release series.

## NETGEAR

### GS308T

**Hardware-tested:** Firmware `1.0.5.12`, bootloader `1.0.0.1`.

- **Web (password only):** Read and
  [change VLANs, membership, PVID, port description, administrative state,
  and frame admission](automation.md#netgear-vlan-and-interface-writes).
  Read physical link state. The API can also change SSH and Telnet listener
  settings. The API and console can read and preview management IPv4 changes.
- **Web diagnostics:** Port counters, MAC address table, LLDP neighbors,
  spanning tree, global IGMP snooping status, and loop protection.
- **Remote Diagnostics Telnet (username and password):** Read-only. Use an
  explicit `telnet://HOST[:PORT]` target. Reads VLANs, membership, PVID,
  frame admission, the MAC address table, and spanning tree.

### GS324T

**Hardware-tested:** Firmware `1.0.0.43`, bootloader `B1.0.0.5`.

- **Connect:** Web login with a password only.
- **Configure:** Read and
  [change VLANs, membership, PVID, port description, administrative state,
  and frame admission](automation.md#netgear-gs324t-vlan-and-interface-writes).
- **Read:** Physical link state, port counters, MAC address table, LLDP
  neighbors, spanning tree, and IGMP snooping status and groups.
- **Management IPv4:** Read the management VLAN, static address, prefix,
  gateway, and IPv4 DNS settings. DHCP and BOOTP readback are fixture-tested.

Port IDs are `g1`–`g24` for copper, `g25`–`g26` for SFP, and `l1`–`l8`
for logical interfaces. Link state and port status cover the physical ports.

## SODOLA

### SL-SWTGW218AS

**Hardware-tested:** Hardware `V1.1`, firmware `V1.9`.

- **Connect:** Web login with a username and password.
- **Configure:** Read and
  [change VLANs, membership, PVID, and frame admission](automation.md#sodola-vlan-and-interface-writes).
  Port administrative state is read-only.
- **Read:** Physical link state, link aggregation groups and members, port
  counters, MAC address table, spanning tree, IGMP snooping status and groups,
  and loop protection.
- **Management IPv4:** Read DHCP mode or the configured static address,
  prefix, and gateway. The switch's IP settings page has no DNS or verified
  DHCP lease fields.
- **Backups:** Export the native `.bin` file and inspect its VLANs and PVIDs
  offline.

## TP-Link

### TL-SG108E

**Fixture-tested; live retest pending:** Hardware `4.0`, firmware
`1.0.0 Build 20211021 Rel.58928`.

- **Connect:** HTTP web login with a username and password. The session is tied
  to the client's source IP; use one session at a time per source IP.
- **Configure:** Read and
  [change 802.1Q VLANs, membership, PVID, and administrative state](automation.md#tp-link-vlan-and-interface-writes).
  The API can enable 802.1Q mode. VLAN inventory is empty while that mode
  is disabled; PVIDs still reflect the values shown in the web UI.
- **Read:** Link state on the eight gigabit copper ports (`1`–`8`) and link
  aggregation groups and members.

### Other TP-Link models — draft web support

Each build below reads management IPv4 and supports fixture-tested changes
to 802.1Q VLANs, membership, PVID, and port administrative state. Enable
802.1Q on the switch before using these changes. The ES205G, ES208G, and
ES208GP require HTTPS with a trusted certificate matching the management
address or hostname.

| Model | Hardware | Firmware |
| --- | --- | --- |
| **ES205G** | `2.0` | `2.0.0 Build 20260421 Rel.25651` |
| **ES208G** | `2.0` | `2.0.0 Build 20260421 Rel.25651` |
| **ES208GP** | `2.0` | `2.0.0 Build 20260516 Rel.11815` |
| **TL-SG205E** | `1.0` | `1.0.1 Build 20250609 Rel.75246` |
| **TL-SG205PE** | `1.0` | `1.0.1 Build 20250609 Rel.75246` |
| **TL-SG208E** | `1.0` | `1.0.1 Build 20250609 Rel.75246` |
| **TL-SG208PE** | `1.0` | `1.0.0 Build 20250610 Rel.54994` |
| **TL-SG216E** | `1.0` | `1.0.1 Build 20250609 Rel.76231` |

### TP-Link models available for offline replay

These demo builds support inventory and simulated VLAN and port changes:

| Model | Hardware | Demo firmware |
| --- | --- | --- |
| **S4500-8G** | `1.0` | `1.0.0 Build 20230619 Rel.62796` |
| **SG2008** | `4.30` | `4.30.0 Build 20251111 Rel.67974` |
| **SG2210P** | `5.30` | `5.30.0 Build 20251203 Rel.69581` |
| **SG3428MP** | `6.20` | `6.20.0 Build 20231019 Rel.60485` |
| **SG3428XMPP** | `1.0` | `1.0.0 Build 20240409 Rel.58776` |
| **SG3428XPP-M2** | `1.20` | `1.20.0 Build 20231013 Rel.67516` |
| **TL-SG3428MP** | `6.0` | `6.0.4 Build 20231204 Rel.54055` |
| **TL-SG3428X-M2** | `1.0` | `1.0.1 Build 20230410 Rel.67448` |

Try the bundled **SG2008** example from a source checkout:

```sh
fixture="jetstream-fixture://$PWD/internal/tplinkjetstream/testdata/sg2008"
switchctl api snapshot --host "$fixture"
switchctl command --host "$fixture" --dry-run interface 1/0/7 switchport pvid 30
```

The shell, `command`, and `api` read seven saved JSON tables. The simulation
checks for stale changes and reads back the result. To see a change after
`commit`, stay in the same shell connection: a new connection reloads the
original files. No credentials or network connection are needed. Replay
does not verify device login, firmware behavior, or persistence.

[TP-Link firmware and emulator references](adr/0003-tplink-standalone-family-boundaries.md)

## TRENDnet

TRENDnet models listed here use a web login with a username and password.

### TEG-3102WS

**Hardware-tested:** Hardware `v1.0R`, firmware `v1.00.16`, protocol `v3.01.347`.

- **Configure:** Read and
  [change VLANs, membership, PVID, port description, administrative state,
  and frame admission](automation.md#trendnet-teg-3102ws-vlan-and-interface-writes).
- **Read:** Management IPv4 via the API, plus link state, port counters, MAC
  address table, LLDP neighbors, spanning tree, IGMP snooping status and
  groups, and loop protection.
- **Backups:** Export the native `.cfg` file.

Physical ports `1`–`8` are copper and `9`–`10` are SFP+. VLAN membership may
include link aggregation group labels; there is no separate group inventory.

### TEG-3284WS

**Hardware-tested:** Firmware `1.00.003`.

- **Configure:** Read and
  [change VLANs, membership, PVID, port description, and administrative state](automation.md#trendnet-write-restrictions).
- **Read:** Management IPv4 via the API, plus link state, link aggregation
  groups and members, port counters, LLDP neighbors, spanning tree, global
  IGMP snooping status, and loop protection.
- **Backups:** Export the startup slot and inspect the backup's model and
  payload checksum offline.

### Other TRENDnet models — draft web support

| Model | Hardware | Firmware | Available operations |
| --- | --- | --- | --- |
| **TEG-082WS** | `v2.5R` | `3.01.015` | VLAN, interface, link aggregation, and diagnostics reads |
| **TEG-284WS** | `v1.5R` | `3.01.015` | VLAN, interface, link aggregation, and diagnostics reads |
| **TEG-3182WS** | `v1.0R` | `1.00.003` | VLANs, membership, PVID, port description and administrative state changes; IPv4 read; validated native startup backup export |
| **TEG-3524S** | `v1.0R` | `v1.00.08` | VLAN and port changes†; IPv4 read |
| **TEG-524WS** | `v1.5R` | `3.01.015` | VLAN, interface, link aggregation, and diagnostics reads |
| **TEG-7124WS** | `v2.00.04` (demo) | `v2.00.05` | Read-only |
| **TEG-7124WS** | `v2.0R` | `v2.00.12` | VLAN and port changes†; IPv4 read |
| **TEG-S50ES** | `v1.0R` | `1.01.020` | VLANs, membership, PVID and administrative state changes; IPv4 read |
| **TEG-S80ES** | `v1.0R` | `1.01.020` | VLANs, membership, PVID and administrative state changes; IPv4 read |
| **TPE-3102WS** | `v1.0R` | `v1.00.09` | Read-only |
| **TPE-3102WS** | `v1.0R` | `v1.00.16` | VLAN and port changes†; IPv4 read |
| **TPE-3524S** | `v1.0R` | `v1.00.08` | VLAN and port changes†; IPv4 read |
| **TPE-3524SF** | `v1.0R` | `v1.00.08` | VLAN and port changes†; IPv4 read |
| **TPE-7124SBF** | `v2.0.0` (demo) | `v1.00.07` | Read-only |

† VLANs and membership, PVID, frame admission, port description, and port
administrative state. Draft changes are fixture-tested and still check live
state before applying. The TEG-S50ES and TEG-S80ES require bootloader
`1.00.003`; the TEG-3182WS requires `2.00.001`.

[TRENDnet firmware and emulator references](adr/0002-trendnet-rest-and-rpc-families.md)

## Checking support on your device

In the shell, use `show capabilities` to see the commands available on the
connected switch. The shell can stage supported VLAN and PVID edits, plus
frame-admission edits where listed. `commit --dry-run` checks them without
applying them; commit rejects edits if the relevant device settings changed
after staging.

For [Automation API v1](automation.md), start with `switchctl api snapshot`
and check `data.device` and `data.capabilities`. Use `--dry-run` to check
each intended change. A true `interface_write` capability does not mean
every interface field is writable. Optional fields are omitted when the
device does not report them.

The API does not configure link aggregation or save changes to flash. The
shell also does not save changes to flash. Use a native backup for the
device's own file format or `switchctl api snapshot` for portable inventory.

## Terraform and Ansible

Both integrations use [Automation API v1](automation.md) and inherit the
capabilities and limits listed for each model. Read-only devices can still
be used for inventory.

- **terraform-provider-switchctl** — https://github.com/cavanaug/terraform-provider-switchctl:
  VLAN and interface resources; device, VLAN, interface, and link aggregation
  data sources.
- **ansible-switchctl** — https://github.com/cavanaug/ansible-switchctl:
  `cavanaug.switchctl.vlans`, `interfaces`, and `l2_interfaces` for gathering
  state and managing supported VLAN, administrative, and Layer 2 settings.
  Check mode previews changes.
