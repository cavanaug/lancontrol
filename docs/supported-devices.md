# Supported devices and automation

`switchctl` focuses on the switch configuration people need to manage in
Terraform or Ansible: VLANs, tagged and untagged membership, and basic port
settings such as PVID, administrative state, and description. It also reads
inventory needed to plan and verify those changes. The goal is a consistent
set of resources across affordable switches, not a copy of every vendor web
page. LAG membership can be read on some profiles; LAG configuration and
saving to flash are outside the JSON API.

## Qualified devices

Support is specific to the model, revision, firmware, and transport shown.
A matching brand or similar model number does not establish support. Web
and Telnet are separate profiles even when they connect to the same switch.

| Brand and model | Qualified revision | Management interface | JSON API configuration |
| --- | --- | --- | --- |
| TRENDnet TEG-3284WS | Firmware `1.00.003` | Web RPC, username and password | Guarded VLAN and port changes on the qualified web UI revision |
| TRENDnet TEG-3102WS | Hardware `v1.0R`, firmware `v1.00.16`, protocol `v3.01.347` | Web REST, username and password | Guarded VLAN and port changes on the qualified web UI revision |
| NETGEAR GS308T | Firmware `1.0.5.12`, bootloader `1.0.0.1` | Smart Managed Pro web UI, password only | Guarded VLAN and port changes, plus SSH/Telnet listener settings |
| NETGEAR GS308T | Firmware `1.0.5.12`, bootloader `1.0.0.1` | Explicit Telnet through Remote Diagnostics, username and password | Read-only |
| NETGEAR GS324T | Firmware `1.0.0.43`, bootloader `B1.0.0.5` | Legacy HTML web UI, password only | Guarded VLAN and physical-port changes |
| SODOLA SL-SWTGW218AS | Hardware `V1.1`, firmware `V1.9` | HRUI Smart-Web, username and password | Guarded VLAN, PVID, and frame-admission changes |
| TP-Link TL-SG108E | Hardware `4.0`, firmware `1.0.0 Build 20211021 Rel.58928` | Easy Smart web UI over HTTP, username and password | Guarded 802.1Q VLAN, PVID, and port administrative state changes |

## JSON API feature matrix

**Read** means the value is available through the normalized API.
**Read/write** means the API also supports planning and applying a guarded
change. A dash means the API does not expose the feature for that profile.

| Core capability | TEG-3284WS web | TEG-3102WS web | GS308T web | GS308T Telnet | GS324T web | SODOLA web | TL-SG108E web |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Device identity | Read | Read | Read | Read | Read | Read | Read |
| VLAN IDs, names, tagged and untagged membership | Read/write | Read/write | Read/write | Read | Read/write | Read/write | Read/write (802.1Q) |
| Enable 802.1Q VLAN mode | — | — | — | — | — | — | Guarded enable |
| Port VLAN ID (PVID) | Read/write | Read/write | Read/write | Read | Read/write | Read/write | Read/write |
| Port description | Read/write | Read/write | Read/write | — | Read/write | — | — |
| Port administrative state | Read/write | Read/write | Read/write | — | Read/write | Read | Read/write |
| Physical link state | Read | Read | Read | — | Read | Read | Read |
| Frame admission | — | Read/write | Read/write | Read | Read/write | Read/write | — |
| Link aggregation groups (LAGs) and members | Read | — | — | — | — | Read | Read |
| SSH and Telnet CLI listener settings | — | — | Read/write | — | — | — | — |

VLAN write operations vary by profile. See the
[TRENDnet TEG-3284WS](automation.md#trendnet-write-restrictions),
[TRENDnet TEG-3102WS](automation.md#trendnet-teg-3102ws-vlan-and-interface-writes),
[NETGEAR GS308T](automation.md#netgear-vlan-and-interface-writes),
[NETGEAR GS324T](automation.md#netgear-gs324t-vlan-and-interface-writes),
[SODOLA](automation.md#sodola-vlan-and-interface-writes), and
[TP-Link](automation.md#tp-link-vlan-and-interface-writes) write restrictions
for the live-state checks. Optional fields are omitted when a device does
not report them. The GS324T exposes `g1`–`g24` (copper), `g25`–`g26` (SFP),
and `l1`–`l8` (logical interfaces); port status is available for the physical
ports. The TEG-3102WS exposes physical interfaces `1`–`8` (copper) and
`9`–`10` (SFP+). VLAN membership can include native LAG labels without a
separate LAG inventory.

The TL-SG108E exposes eight gigabit copper ports (`1`–`8`). Its VLAN inventory
covers 802.1Q only; it returns an empty list while that mode is disabled. Its
PVID inventory reports the per-port values shown by the web UI. The Easy Smart
session is tied to the client's source IP, so use one session at a time per
source IP.

## Terraform and Ansible integrations

Both CLI-backed integrations use [`switchctl api` v1](automation.md) and
inherit the hardware and write limits above. A read-only profile can be
used for inventory, even when it cannot manage resources.

| Integration | How it uses the core capabilities |
| --- | --- |
| **terraform-provider-switchctl** — https://github.com/cavanaug/terraform-provider-switchctl | VLAN and interface resources; device, VLAN, interface, and LAG data sources. Use LAG inventory only where the profile exposes it. |
| **ansible-switchctl** — https://github.com/cavanaug/ansible-switchctl | `cavanaug.switchctl.vlans`, `interfaces`, and `l2_interfaces` for gathering state and managing supported VLAN, administrative, and Layer 2 settings. Check mode previews changes without writing. |

Before configuring a switch, run `switchctl api snapshot` with its host
and credentials. Check `data.device` and `data.capabilities`. For each
intended change, use `--dry-run` to confirm the exact field and operation are
supported and pass the live-state checks. A true `interface_write`
capability does not mean every interface field is writable.

## Console features and native backups

Use `show capabilities` in a connected console to see the commands for its
qualified profile. Staged edits reuse the same write restrictions as the JSON
API and reject drafts whose target settings have changed since staging.

| Capability | TEG-3284WS web | TEG-3102WS web | GS308T web | GS308T Telnet | GS324T web | SODOLA web | TL-SG108E web |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Stage VLAN and PVID edits | Yes | Yes | Yes | — | Yes | Yes | Yes, 802.1Q |
| Stage frame admission | — | Yes | Yes | — | Yes | Yes | — |
| Port counters | Read | Read | Read | — | Read | Read | — |
| MAC address table | — | Read | Read | Read | Read | Read | — |
| LLDP neighbors | Read | Read | Read | — | Read | — | — |
| Spanning tree | Read | Read | Read | Read | Read | Read | — |
| IGMP snooping | Global status | Status and groups | Global status | — | Status and groups | Status and groups | — |
| Loop protection | Read | Read | Read | — | — | Read | — |
| Native backup export | Startup slot | Native `.cfg` | — | — | — | Native `.bin` | — |
| Inspect a backup offline | Model and payload checksum | — | — | — | — | VLANs and PVIDs | — |

The console does not save running changes to flash. A native backup is a
device-format file; use `switchctl api snapshot` for portable inventory.
