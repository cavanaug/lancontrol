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
| NETGEAR GS308T | Firmware `1.0.5.12`, bootloader `1.0.0.1` | Smart Managed Pro web UI, password only | Read-only |
| NETGEAR GS308T | Firmware `1.0.5.12`, bootloader `1.0.0.1` | Explicit Telnet through Remote Diagnostics, username and password | Read-only |
| SODOLA SL-SWTGW218AS | Hardware `V1.1`, firmware `V1.9` | HRUI Smart-Web, username and password | Read-only; some console writes are available |

## JSON API feature matrix

**Read** means the value is available through the normalized API.
**Read/write** means the API also supports planning and applying a guarded
change. A dash means the API does not expose the feature for that profile.

| Core capability | TRENDnet web | NETGEAR web | NETGEAR Telnet | SODOLA web |
| --- | --- | --- | --- | --- |
| Device identity | Read | Read | Read | Read |
| VLAN IDs, names, tagged and untagged membership | Read/write | Read | Read | Read |
| Port VLAN ID (PVID) | Read/write | Read | Read | Read |
| Port description | Read/write | — | — | — |
| Port administrative state | Read/write | Read | — | Read |
| Physical link state | Read | Read | — | Read |
| Frame admission | — | Read | Read | Read |
| Link aggregation groups (LAGs) and members | Read | — | — | Read |

VLAN writes include create, rename, membership updates, and delete.
TRENDnet changes require a qualified web UI revision and are subject to
[write restrictions](automation.md#trendnet-write-restrictions), including
checks on affected ports and VLAN/PVID dependencies. Optional fields are
omitted when a device does not report them. NETGEAR inventory may contain
LAG labels even though it does not expose a separate LAG inventory.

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
intended change, use `plan` to confirm the exact field and operation are
supported and pass the live-state checks. A true `interface_write`
capability does not mean every interface field is writable.

## Console features

The interactive console can offer diagnostics that Terraform and Ansible
do not consume, such as NETGEAR LLDP over the web interface and MAC-table
reads over Telnet. The SODOLA profile offers staged VLAN, PVID, and
frame-admission changes plus native backup export and offline decoding in
the console. Those SODOLA writes are not available through the JSON API.
Use `show capabilities` in a connected console to see its available
commands.
