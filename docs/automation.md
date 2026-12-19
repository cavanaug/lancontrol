# Automation API v1

Use `switchctl api` from scripts, agents, and other integrations. It discovers
a supported profile and exchanges vendor-neutral JSON. Use the typed API for
every read and change; the API does not execute arbitrary native commands.
Go integrations also invoke `switchctl api` as a subprocess.

The [OpenAPI definition](../schemas/switchctl/v1/openapi.json) references
the [mutation](../schemas/switchctl/v1/mutation.json),
[response](../schemas/switchctl/v1/response.json), and
[resource](../schemas/switchctl/v1/resources.json) JSON Schemas. These
describe the subprocess contract: `components.schemas` defines the payloads,
and `x-cli` maps CLI arguments to stdin and stdout schemas.

## Invocation

Run the executable from `PATH`, or use `./switchctl` for a local build.
Examples use documentation addresses. Substitute only a management target
you are authorized to read or change.

```text
switchctl api OPERATION --host HOST [--username USER] [--allow-http] [--verified-only]
switchctl api RESOURCE --host HOST -X METHOD --input - --dry-run < mutation.json
switchctl api RESOURCE --host HOST -X METHOD --input - --apply < mutation.json
```

- Reads default to `GET`. For a mutation, use `POST` to create, `PATCH` to
  update or enable, and `DELETE` to delete. `-X` is short for `--method`.
  The resource and method must agree with the typed JSON. `--input -`
  reads that JSON from stdin.
- The earlier body-only and `api plan`/`api apply` forms are still accepted.
  In the body-only form, `--dry-run` is required to prevent a write.

| Mutation resource in JSON | Resource argument | Methods |
| --- | --- | --- |
| `vlan` | `vlans` | `POST`, `PATCH`, `DELETE` |
| `interface` | `interfaces` | `PATCH` |
| `syslog` | `syslog` | `POST`, `DELETE` |
| `vlan_mode`, `telnet_cli`, `ssh_cli`, `management_ipv4`, `lldp`, `storm_control`, `qos_ports` | Same as JSON | `PATCH` |

- Whether a write is available depends on the profile. `management_ipv4`
  is preview-only.
- For password-authenticated profiles, inject `SWITCHCTL_PASSWORD` into the
  child environment from a secret store. There are no API prompts. Supply
  `--username` for profiles that require it. Never put the password in flags,
  URLs, JSON, or logs.
- A web target is a bare hostname or IP address, optionally with a port, or
  an HTTP(S) origin with no credentials, path beyond `/`, query, or fragment.
  Bracket IPv6 addresses in origins and when specifying a port. Bare hosts
  try HTTPS first and retry over HTTP if the TCP connection is refused,
  times out, or the endpoint responds in plain HTTP. The retry happens before
  authentication and does not apply to TLS certificate errors. Use an
  explicit `http://` or `https://` origin to force the scheme.
  `--allow-http` still forces HTTP for bare hosts for compatibility.
- OpenWrt DSA uses `ssh://[USER@]HOST[:PORT][/BRIDGE]`. The local `ssh` executable
  must be able to log in with a key and verify the server against a known host
  key. The user defaults to `root`; `--username` can also set it. Bridge
  selection is required when more than one VLAN-filtering DSA bridge qualifies.
  Use `snapshot`, `device`, `vlans`, or `interfaces` for [OpenWrt DSA inventory](supported-devices.md#gl-mt6000).
  OpenWrt release advisories go to stderr. A rejected stock switch build
  returns `unsupported` with the recommended firmware when the authenticated
  hardware revision and older build are known. See the
  [firmware policy](supported-devices.md#firmware-policy).
- For [offline TP-Link replay](#offline-tp-link-replay), use
  `jetstream-fixture:///absolute/directory`.
- Use `--verified-only` to exclude draft profiles and local replay.
  The established TL-SG108E profile is still included while it awaits a
  live retest.

## Offline TP-Link replay

Models marked **Offline replay** in the [TP-Link table](supported-devices.md#tp-link)
use saved data, without credentials or a network connection. Try the bundled
SG2008 fixture from a source checkout:

```sh
fixture="jetstream-fixture://$PWD/internal/drivers/switching/tplinkjetstream/testdata/sg2008"
switchctl api snapshot --host "$fixture"
switchctl command --host "$fixture" --dry-run interface 1/0/7 switchport pvid 30
```

Use a single shell session to inspect simulated changes after `commit`.
Reopening the fixture restores the original data.
Optional demo captures add read-only diagnostics: `swtPortCfgModel.json`
for the jumbo-frame limit, `stpCfg.json` and `stpCfgPara.json` together for
bridge settings, `stpSummary.json` for operational spanning tree, and
`igmpGlobalCfg.json` for global IGMP configuration.

## Parse the response

Collect stdout, stderr, and the exit status separately. For a completed API
invocation, parse stdout as one JSON object with `api_version: 1` and exactly
one of `data` or `error`. Treat exit zero with valid `data` for the operation
as success. For a nonzero exit and a valid `error`, branch on `error.code`;
`error.message` is for display. Treat version mismatches, malformed or missing
output, and exit statuses that disagree with the envelope as invocation
failures. Never infer success from an exit status or log line alone.

VLAN membership and physical interface changes can proceed on live ports.
Description-only edits do not trigger the live-traffic advisory.
Previews and applies can include an optional top-level `warnings` array:

```json
{
  "api_version": 1,
  "data": {"changed": true, "before": null, "after": {"vlan_id": 30, "name": "Lab", "tagged_ports": ["9"], "untagged_ports": []}},
  "warnings": [
    {"code":"live_port_change","message":"This change may interrupt traffic on live ports.","ports":["9"]}
  ]
}
```

The advisory uses link state sampled before the operation. A missing warning
does not establish that the port is down. Warnings do not change the result
or require acknowledgement and can accompany `apply_uncertain`.

| Operation | Value of `data` on success |
| --- | --- |
| `device` | `{brand, model, hardware?, firmware, boot?, draft?}` |
| `system_info` | Device identity plus reported chassis identifiers, uptime in seconds, memory in bytes, CPU percentage, and `settings` (`name`, `location`, `contact`) where available. |
| `syslog` | `{enabled?, destinations: [{host, port, transport, severity?, enabled?}]}`; includes all configured remote destinations. |
| `snapshot` | `{device, capabilities, vlans, interfaces, lags}` |
| `vlans` | Array of `{vlan_id, name, tagged_ports, untagged_ports}` |
| `interfaces` | Array of `{port, pvid?, description?, enabled?, link_up?, admission?, isolated?}` |
| `lags` | Array of `{lag_id, members, mode?, active_members?}` |
| `management_ipv4` | `{interface, mode, configured?, effective?, name_servers, dns_enabled}` |
| `management_ipv6` | `{addresses: [{interface, address, origin?}], configured_gateway?, effective_gateway?}`. Addresses use CIDR; a configured gateway is not proof of an effective route. |
| `lldp_neighbors` | Array of neighbors with local port, optional peer IDs, system name and description, management addresses, and supported/enabled capabilities |
| `lldp` | `{enabled, advertisement_interval_seconds, hold_multiplier, reinit_delay_seconds, transmit_delay_seconds}` |
| `lldp_local` | `{chassis_id, system_name?, system_description?, supported_capabilities?, enabled_capabilities?}` |
| `spanning_tree` | `{enabled, protocol?, priority?, max_age?, hello_time?, forward_delay?, ports}` |
| `igmp_snooping` | `{enabled, groups, groups_unavailable?}`; each row is an address, port and optional VLAN ID |
| `loop_protection` | `{mode, detection_interval?, recovery_interval?}` |
| `jumbo_frames` | `{frame_size_bytes}`; switch-wide Ethernet frame limit |
| `mac_table` | Array of `{address, port, vlan_id?, type?}` |
| `interface_status` | Per-port administrative and link state, speed and duplex, flow control, and SFP module media where reported; `sfp_module: "empty"` indicates a confirmed empty cage |
| `interface_counters` | Array of `{port, link?, tx_good, tx_bad, rx_good, rx_bad, traffic?}`. Legacy totals are packets. Optional `traffic.in` and `traffic.out` contain qualified counters: `octets` (32-bit), `hc_octets` (64-bit), `unicast_packets`, `non_unicast_packets`, `multicast_packets`, `broadcast_packets`, `discards`, and `errors`. Missing fields are unreported; zero is a measurement. |
| `storm_control` | Array of `{port, broadcast_kbps, unknown_multicast_kbps, unknown_unicast_kbps}` |
| `qos_ports` | Array of `{port, cos, trust_enabled}` |
| `rstp`, `rstp_ports` | Configured bridge and interface settings, separate from operational `spanning_tree` |
| `bpdu_passthrough` | Array of `{port, enabled}`; vendor-specific and independent of RSTP |
| `lag_config` | Fixed group slots, LACP system settings, and per-port timeouts |
| `loop_detection`, `loop_ports` | Standalone loop-detection configuration and per-port observations |
| `igmp_config`, `mld_config` | Global and per-VLAN settings; `vlans_unavailable` distinguishes unreported VLAN configuration |
| `igmp_groups`, `mld_groups` | Observed multicast groups; IP families remain independent |
| `igmp_fast_leave`, `mld_fast_leave` | Per-port multicast fast-leave configuration |
| `dhcp_snooping`, `dhcp_bindings` | IPv4 snooping policy and a separate learned binding table |
| `mirror_sessions` | Session slots, destination and separate RX and TX source lists |
| `poe_ports` | Configured per-port power policy and measured running state |
| `qos` | Global trust mode, scheduler, and WRR weights |
| `mstp` | Global protocol state, MST region, and instance/VLAN mappings |
| `arp_inspection` | Enabled VLANs, port trust, and ARP validation flags |
| Mutation | `{changed, before, after}` for the requested resource; CLI access uses `{enabled}` for both rows |

`?` denotes an optional field; a missing field is unknown or not reported.
Preserve meaningful values such as `enabled: false` and `description: ""`.
`enabled` is administrative state; `link_up` is reported physical link
state. When reported, `admission` is `all`, `tagged-only`, or `untagged-only`.
An RSTP port row may omit `enabled` when the firmware does not report its
administrative setting. The port's forwarding role does not supply that value.
VLAN IDs and PVIDs are integers. Port and LAG identifiers are strings: reuse
their exact inventory values. Lists are arrays, including empty results and
empty membership sets. `before` and `after` use the read row shapes, with
JSON `null` for a nonexistent row.

The `snapshot` capability keys are `vlans`, `interfaces`, `lags`, `vlan_write`,
`vlan_mode_write`, `interface_write`, `telnet_cli_write`, `ssh_cli_write`,
`management_ipv4`, `management_ipv4_plan`, and `management_ipv4_write`, plus
read flags named for the direct Layer 2 resources in the table. Remote syslog
advertises `syslog` and `syslog_write` when available.
The additional Layer 2 capability keys are omitted when unavailable.
A false VLAN, interface, or LAG capability results in `[]` in `snapshot`
and `unsupported` from the corresponding direct read. An empty array with a
true capability means the read found no rows. There is no per-field write
capability for most interface fields; `port_isolation_write` specifically
indicates the `isolated` setting. Use `--dry-run` to validate a request.

### Remote syslog

Use `api syslog` to read the switch's remote destinations. `severity` is the
native syslog level (0–7), when reported. `enabled` at the top level is the
global forwarding setting, and `enabled` on a destination is its configured
forwarding state where available. Neither field proves collector delivery.

```sh
switchctl api syslog --host 192.0.2.2
switchctl api syslog --host 192.0.2.2 -X POST --input - --dry-run <<'JSON'
{"api_version":1,"resource":"syslog","action":"create","syslog":{"host":"collector.example"}}
JSON
```

Use `--apply` to change the switch and verify native readback. Removal uses
`-X DELETE` with `"action":"delete"` and the matching host. `before` and `after`
contain the full `syslog` resource. Creating the same host preserves its
settings; deleting an absent host is a no-op. A different existing host
must be removed explicitly. Configurations with multiple destinations can
be read but cannot be changed through this resource.

On the GS308T, enable Server Log in the web UI before creating a destination.
The switch sends the logs directly. The supported profiles use native
severity behavior; there is no API field for changing the severity filter.
See [profile coverage](supported-devices.md) for verification status.

### Layer 2 writes

The matched stock TRENDnet profiles expose fixture-tested Layer 2 writes.
The NETGEAR GS308T also exposes a fixture-tested global IGMP enable write.
The exact draft EdgeSmart profiles also preview management IPv4 changes and
support guarded global IGMP and single-session mirroring edits. The mirror
session shares its source mask between RX and TX. EdgeSmart logical trunk
IDs are `po1` and `po2` in LAG, MAC, and IGMP reads. The matched TP-Link
Easy Managed and Agile profiles support guarded global IGMP enable and
report suppression edits.
Write flags track each resource independently; for example, `lldp_write`,
`port_isolation_write` and `igmp_config_write`. `--verified-only` excludes
the fixture-tested writes. Omitted fields are preserved; use
explicit `false` to disable LLDP or isolation and `0` to remove a storm limit.

| Route | Example JSON body |
| --- | --- |
| `lldp -X PATCH` | `{"api_version":1,"resource":"lldp","action":"update","lldp":{"advertisement_interval_seconds":30,"hold_multiplier":4}}` |
| `rstp -X PATCH` | `{"api_version":1,"resource":"rstp","action":"update","rstp":{"enabled":true,"protocol":"rstp"}}` |
| `storm_control -X PATCH` | `{"api_version":1,"resource":"storm_control","action":"update","storm_control":{"port":"4","broadcast_kbps":320}}` |
| `interfaces -X PATCH` | `{"api_version":1,"resource":"interface","action":"update","interface":{"port":"4","isolated":true}}` |
| `qos_ports -X PATCH` | `{"api_version":1,"resource":"qos_ports","action":"update","qos_ports":{"port":"4","cos":5}}` |
| `igmp_config -X PATCH` | `{"api_version":1,"resource":"igmp_config","action":"update","igmp_config":{"global":{"enabled":true}}}` |
| `mirror_sessions -X PATCH` | `{"api_version":1,"resource":"mirror_sessions","action":"update","mirror_sessions":{"session_id":1,"enabled":true,"destination_port":"5","rx_source_ports":["4"]}}` |
| `poe_ports -X PATCH` | `{"api_version":1,"resource":"poe_ports","action":"update","poe_ports":{"port":"4","power_limit_watts":15}}` |
| `mstp_instances -X POST` | `{"api_version":1,"resource":"mstp_instances","action":"create","mstp_instances":{"id":1,"vlans":[42],"priority":32768}}` |

Pass the body on stdin with `--input - --dry-run` for a preview, or
`--input - --apply` to change running configuration. A per-port CoS change
preserves trust unless `trust_enabled` is explicitly supplied. See
[qualification evidence and limits](adr/0008-trendnet-layer2-qualification.md).
For `rstp`, `rstp_write` indicates global enable/disable in RSTP mode;
`rstp_bridge_write` adds bridge priority and timers. `rstp_protocol_write`
indicates support for [selecting either RSTP or MSTP](adr/0019-trendnet-rstp-enablement.md)
and enabling or disabling MSTP. To change protocols, disable spanning tree
first, then request the desired `protocol` (`"rstp"` or `"mstp"`) with
`"enabled": true`. The transition requires the default MSTP region and no
configured instances.

On the exact TRENDnet profiles in [the RSTP qualification record](adr/0019-trendnet-rstp-enablement.md),
`expected_live_ports` permits spanning-tree and BPDU passthrough changes
in a maintenance window with a local recovery path. Use a
nonempty list of exact physical IDs from `interfaces`. Every reported
live link must match that list; omit it to require every link down. This
does not allow configured LAGs or bypass the other profile guards. Preview
with the same request before applying. On TEG-3284WS, `bpdu_passthrough`
accepts `{"enabled":true}` or `{"enabled":false}`. Include `"port":"7"`
to target a single physical port; omit `port` to target all ports.
Spanning tree must be disabled to change BPDU passthrough.

`mstp_instances` uses POST/PATCH/DELETE for create, update, and delete. An
MSTP VLAN already assigned to another instance cannot be moved atomically.
See the [cross-driver qualification record](adr/0013-layer2-cross-driver-qualification.md)
and the OpenAPI `x-cli` contract for the complete route list.

Layer 2 diagnostics besides LAGs are direct reads, independent of `snapshot`.
An omitted `active_members` means the switch did not report active LAG
membership; `[]` means it reported none. A true `groups_unavailable` means an
empty `groups` array cannot establish that no multicast memberships exist.
On the qualified GL-MT6000, `igmp_snooping.enabled` is the bridge's shared
IGMP/MLD flag, and `mac_table` includes reports from Linux and unambiguous
chip-only learned entries when present.
Spanning-tree and loop-protection status text, including timers and port
roles, is presented as reported by the driver. Do not infer guard settings
from operational status.

Connections using draft profiles report
`draft: true` in `device` and `snapshot.device`. This marks profiles that still
need hardware qualification. A false write capability means the operation
is unavailable for the connection.

| `error.code` | Meaning and caller action |
| --- | --- |
| `invalid_request` | Check invocation, input types and fields, or the profile's input limits. |
| `not_found` | The requested resource does not exist. Refresh inventory before choosing a new action. |
| `unsupported` | The profile, operation, or requested field is unavailable. Stop rather than falling back to native commands. |
| `conflict` | Running state, a safety guard, or a competing apply prevented the change. Reread and resolve the underlying conflict before trying again. |
| `unavailable` | Connection, authentication, or a required device read/probe failed. Diagnose the failure before continuing. |
| `apply_uncertain` | At least one native write was attempted. Stop dependent changes and reconcile running state before deciding what to do. |

For example, a nonzero exit after unverified writes may return:

```json
{"api_version":1,"error":{"code":"apply_uncertain","message":"A switch write was attempted. Reread running state before retrying."}}
```

## Mutation requests

A dry run and execution take the same request. Send one JSON object (up to 64 KiB)
with `api_version: 1`, `resource`, `action`, and exactly one matching
resource object. Unknown or duplicate object keys, `null` field
values, and trailing JSON values are rejected.

| `resource` | `action` | Input object |
| --- | --- | --- |
| `vlan` | `create` | `vlan_id` (integer 1–4094), `name` (nonempty string); optional `tagged_ports`, `untagged_ports` (arrays of port strings). Fails with `conflict` if the VLAN exists. |
| `vlan` | `update` | `vlan_id`; optionally `name`, `tagged_ports`, `untagged_ports`. The VLAN must exist. |
| `vlan` | `delete` | `vlan_id`. Deleting an absent, deletable VLAN is a no-op. |
| `vlan_mode` | `update` | `mode: "802.1q"` enables switch-wide 802.1Q; `mode: "none"` disables it. The legacy `enable` action still accepts `"802.1q"`. |
| `interface` | `update` | `port` (string); optionally `pvid` (integer 1–4094), `description` (string), `enabled` (boolean), and `admission` (`all`, `tagged-only`, or `untagged-only`). Writable fields depend on the profile. |
| `telnet_cli` | `update` | `enabled` (boolean). Enables or disables the switch's plaintext Telnet CLI listener. |
| `ssh_cli` | `update` | `enabled` (boolean). Enables or disables the switch's SSH CLI listener. |
| `management_ipv4` | `update` | At least one of `mode`, `address`, `gateway`, or `name_servers`. Preview only. |
| `system_settings` | `update` | At least one of `name`, `location`, or `contact`. Fields omitted from the intent are preserved; an empty string requests a clear where supported. |

For system metadata, check `system_info` for the current settings and the
`system_name_write`, `system_location_write`, and `system_contact_write`
capabilities in `snapshot`. For example:

```sh
switchctl api system_settings -X PATCH --host switch.example --input - --dry-run <<'JSON'
{"api_version":1,"resource":"system_settings","action":"update","system_settings":{"location":"Rack 12"}}
JSON
```

On update, omit a mutable field to preserve its live value. A supplied
membership array replaces the entire corresponding set; `[]` requests that
the set be cleared, subject to profile guards. On interface updates,
`enabled: false` disables the port, and `description: ""` clears a writable
description. Do not pass inventory-only fields such as `link_up` back as intent.

## Read, preview, execute, verify

1. **Read.** Run `snapshot`, confirm the device identity matches the intended
   target, and check the capability for the requested resource. Record the
   affected VLANs, interfaces, PVIDs, link state, and LAG membership for
   review. A missing required field is not a reason to assume a safe value.
2. **Preview.** Send one resource intent with `--dry-run` to check the change
   against current running state with no configuration writes. Inspect
   `data.changed`, `data.before`, and `data.after`, including the impact on
   affected ports. If `changed` is false, skip execution. A dry run has no token
   and does not reserve the state.
3. **Execute.** Only after the specific change is authorized, send the same
   request without `--dry-run`. The API rereads, revalidates, and
   recomputes against live state. Serialize writes to a device across your
   integrations; use one request per change. If the approved baseline has
   changed, reread and review a fresh preview before applying.
4. **Verify.** Require a valid success envelope. `data.changed` is false for
   a verified no-op; for a changed resource, `data.after` represents the
   verified running result (or `null` after deletion). Compare the result
   with the approved intent, then reread affected inventory, including other
   VLANs or interfaces implicated by a membership change. The result only
   describes the requested row. Changes are to running configuration; the
   API does not save to flash.

Example: preview removing the tagged members from VLAN 42 on a qualified
TRENDnet switch. In this example port `7` is the only tagged member and
must pass the affected-port checks.

```sh
switchctl api snapshot --host 192.0.2.10 --username admin
cat > vlan-intent.json <<'JSON'
{"api_version":1,"resource":"vlan","action":"update","vlan":{"vlan_id":42,"tagged_ports":[]}}
JSON
switchctl api vlans --host 192.0.2.10 --username admin -X PATCH --input - --dry-run < vlan-intent.json
```

A successful dry run for the example state parses as:

```json
{
  "api_version": 1,
  "data": {
    "changed": true,
    "before": {"vlan_id": 42, "name": "Lab", "tagged_ports": ["7"], "untagged_ports": []},
    "after": {"vlan_id": 42, "name": "Lab", "tagged_ports": [], "untagged_ports": []}
  }
}
```

Here `data.changed` is `true`; the planned operation clears port `7` from
`data.after.tagged_ports` and preserves the VLAN name and untagged membership.
After review and authorization, apply and verify with:

```sh
switchctl api vlans --host 192.0.2.10 --username admin -X PATCH --input - --apply < vlan-intent.json
switchctl api snapshot --host 192.0.2.10 --username admin
```

Issue the second command after checking the apply result.

## Management IPv4

Use `switchctl api management_ipv4 --host HOST` on profiles with the
`management_ipv4` capability. The GS308T web connection also supports previews
of the `management_ipv4` resource. `configured` and `effective`
use the shape `{address, gateway?}`, where `address` is an IPv4 CIDR string.
On DHCP, `configured` is absent and `effective` reports active address
settings when available. `name_servers` lists the configured IPv4 DNS servers;
`dns_enabled` reports whether the switch's DNS client is enabled.

The GS324T reports the management VLAN and IPv4 DNS settings. The
SL-SWTGW218AS reports the mode and static configuration; its IP settings
page has no IPv4 DNS fields or verified active DHCP lease data.

On OpenWrt, the read uses the active interface that owns the local IPv4
address of the SSH session. It reports the `effective` address, an
applicable default gateway in the main routing table when present, and
the interface's active IPv4 `name_servers`. On OpenWrt, `dns_enabled`
indicates whether that interface provides any IPv4 DNS servers. The read
does not report saved settings or system-wide resolver configuration.
Use an IPv4 SSH target; preview and apply are unavailable.

For a static preview, use `mode: "static"` and an IPv4 host address with a
prefix length. The optional `gateway` must be on the management subnet;
use `""` to clear it. For DHCP, use `mode: "dhcp"` and omit `address` and
`gateway`. A supplied `name_servers` array is the proposed IPv4 DNS list;
`[]` clears it. Omitted DNS settings are preserved. After a proposed address,
mode, or gateway change, `after.effective` is absent because the switch has
not been changed.

```sh
switchctl api management_ipv4 --host 192.0.2.10 -X PATCH --input - --dry-run <<'JSON'
{"api_version":1,"resource":"management_ipv4","action":"update","management_ipv4":{"mode":"static","address":"192.0.2.20/24","gateway":"192.0.2.1","name_servers":["192.0.2.53"]}}
JSON
```

Check `management_ipv4_plan` for preview support. `management_ipv4_write`
is false; an apply request returns `unsupported` without changing the switch.

## Recover after an uncertain or partial apply

Treat `apply_uncertain`, or an apply without a trustworthy result (for
example, a timeout or lost stdout), as a possible partial change. Do not
replay the request, assume rollback, or continue a dependent change. Read
`snapshot` or the available direct reads, compare affected resources with the
original inventory and desired state, and surface the differences for
review. If the desired state is already confirmed, record it without
rewriting. If it is safe to proceed, prepare a new intent and plan for the
remaining delta, then obtain authorization before applying it.

Some TRENDnet operations need multiple device writes. A combined interface
update can change the PVID before failing to change the description or
administrative state. On the TEG-3284WS, an interrupted VLAN create can leave a
reserved ID that is not visible in VLAN inventory. In that case, or if reads
cannot establish the state, have an operator reconcile the switch before
submitting another write. There is no atomic batch or automatic rollback.

## Supported profiles

See [Supported devices and automation](supported-devices.md) for the
qualified device revisions and the read/write matrix. Use `snapshot` to
check the capabilities of the connected device.

### TRENDnet write restrictions

- An unrecognized web UI revision leaves inventory available with both write
  capabilities `false`. A failed UI probe makes `snapshot` and mutations
  return `unavailable`; `device` and the direct inventory reads can
  still succeed. Direct reads do not establish write support.
- Both previews and writes require a literal management IP. A write uses a
  local TRENDnet lock keyed by address, shared by cooperating tools using
  the same home directory. It does not coordinate across controllers.
- VLAN/PVID IDs are `1`–`4094`. Membership accepts only unique physical port
  strings `"1"` through `"28"`, with no tagged and untagged overlap. Names are
  1–32 printable ASCII characters; interface descriptions are 0–32.
  LAG configuration and frame-admission writes are unsupported.
- Changed operations validate the startup image and fresh running state.
  Affected ports must have a known link state and cannot be any of the
  protected ports `1`, `24`, `25`, `26`, or `28`. Direct physical-port
  writes also exclude LAG members.
- VLAN 1 cannot be renamed or deleted. A VLAN cannot be deleted while in
  use as a PVID or bound to an IP interface. You cannot remove a port's
  untagged membership in its current PVID VLAN. To set a PVID, the target
  VLAN must already exist and contain the port as an untagged member.
- Adding an untagged member may also move the port's PVID to that VLAN
  and remove its earlier untagged membership. Review the impact before
  applying and reread the affected interface and VLAN rows afterward.

On the exact TEG-3284WS and draft TEG-3182WS `1.00.003` profiles,
`show interfaces description` lists `po1`–`po8` when the suffix fallback is
available. A physical description can end with a `lag.desc-` field,
for example `uplink lag.desc-NAS backup`. The value is everything after the
hyphen through the end of the description. A LAG has a description only
when all configured members, including members that are not forwarding,
have the same nonempty value. The ordinary physical description still
shows the full text.

A description-only `interface` update targeting a logical ID such as
`"po1"` sets that suffix on every member of a configured, nonempty LAG.
An empty description removes the suffix. The rest of each port description
is preserved and each resulting string must fit the native 32-character
limit. Mutation previews include the full per-port text in
`before.member_descriptions` and `after.member_descriptions`. The driver
verifies every write; it does not change LAG membership. These writes are
fixture-tested and excluded by `--verified-only`.

On TEG-3182WS, the driver requires the matching stock Physical Interface
UI and a valid model-specific startup backup. It checks the LAG table at
discovery, before applying, and on readback. An unrecognized LAG row field,
such as a native alias or description, makes the suffix fallback unavailable.
Only LAGs composed of eligible copper ports `2`–`16` can be edited.

### TRENDnet TEG-3102WS VLAN and interface writes

The qualified web UI on hardware `v1.0R`, firmware `v1.00.16`, and protocol
`v3.01.347` supports static VLAN create, rename, membership updates and
delete, plus physical-port PVID, frame admission, administrative state
and description. VLAN IDs are `1`–`4094`. VLAN names are 1–32 ASCII letters
or digits. Port descriptions are up to 127 characters and also accept spaces,
hyphens and underscores. Write qualification checks the served web UI
bundle's digest. An unrecognized bundle leaves the read services available.

VLAN 1 and VLANs used for management, routing, or voice service are
protected. Membership changes and port writes require standalone physical
ports and exclude the management uplink. A new PVID requires existing
untagged membership; a VLAN in use as a PVID cannot be deleted. The driver locks
applies by switch MAC and rereads the VLAN and port configuration after each
native write. Creating a VLAN with members, or updating Layer 2 and
physical port settings together, uses two steps. A failure after the first
step can return `apply_uncertain`.

For a description-only edit on the standalone management uplink, send
`"force": true` inside the `interface` object. Both preview and apply
require it independently and report `management_uplink_override` in
`warnings` when the override is used. Force does not apply to changes to
PVID, frame admission, isolation, or administrative state. This override is
fixture-tested and excluded by `--verified-only`.

On this exact stock profile, `show interfaces description` also lists logical
ports `t1`–`t8`. A description-only `interface` update can set or clear the
description of a disabled LAG slot with no members. The driver excludes
management uplinks and checks native port, VLAN, and LAG state after the
write. On stock hardware, `api interfaces -X PATCH --apply` set and cleared
the description on disabled, memberless `t8`. `show interfaces description`
confirmed both changes. After the clear, physical interface, VLAN, and LAG
configuration matched the baseline. These updates are excluded by
`--verified-only`.

For example, preview a port description change:

```sh
switchctl command --dry-run --host 192.0.2.10 --username admin \
  interface 4 description Lab
```

### NETGEAR CLI access settings

The qualified GS308T web profile maps `telnet_cli` to **Maintenance →
Troubleshooting → Remote Diagnostics** and `ssh_cli` to **Security → Access →
SSH Configuration**. These settings are independent. The SSH update
preserves the configured port, session timeout, and session limit. Disabling
a listener can disconnect active sessions. VLAN and interface operations
never change these settings as a side effect.

For example, preview disabling Telnet using the authenticated web management
origin and this mutation input:

```json
{"api_version":1,"resource":"telnet_cli","action":"update","telnet_cli":{"enabled":false}}
```

### NETGEAR VLAN and interface writes

On the qualified GS308T web profile, VLAN IDs for writes are `1`–`4093`.
VLAN 1, the management, voice, and video VLANs, and other non-static VLANs
are protected. Names are 1–32 printable ASCII characters without surrounding
spaces. VLANs in use as a PVID cannot be deleted. Change a port's PVID
before removing its untagged membership in that VLAN.

Membership changes and interface writes require affected physical ports
`g1`–`g8` to have a known link state and be outside any LAG. VLANs with dynamic or
forbidden members cannot be deleted or have their membership rewritten.
Interface writes support PVID, frame admission, administrative state, and
descriptions of up to 64 printable ASCII characters without surrounding
spaces. A new PVID requires existing untagged
membership in the destination VLAN. PVID and frame-admission writes
preserve other configured port VLAN settings.

An operation can require more than one native request. For example, the
driver creates a VLAN before adding its requested members. If a later
step fails, `apply_uncertain` means earlier steps may have taken effect.

### NETGEAR GS324T VLAN and interface writes

The qualified GS324T web profile supports static VLAN create, rename,
tagged and untagged membership changes, and delete. VLAN IDs for writes
are `2`–`4093`, except `4089` and the active management VLAN. Names are
1–32 ASCII letters, digits, or spaces, with no surrounding spaces.
A VLAN with dynamic or forbidden members cannot have its membership
rewritten or be deleted. A VLAN in use as a PVID cannot be deleted.

Affected physical ports (`g1`–`g26`) must be standalone with a known link state.
Interface writes support PVID, frame admission, administrative state, and
descriptions of up to 64 printable ASCII characters with no surrounding
spaces. Set untagged membership in the destination VLAN before changing a
PVID. Move the PVID before removing the port's untagged membership in its
old VLAN.

A membership-only update to an existing static VLAN can add or remove a
tagged logical interface `l1`–`l8`. The LAG must already have at least two
configured physical members with known link states.
Use `show port-channel dense` or `api lags` to read the configured and active members. This
fixture-tested support is excluded by `--verified-only`. LAG membership
configuration and logical-interface untagged or PVID writes are not supported.

A description-only interface update can set or clear the native description
of `l1`–`l8`. The same 64-character description constraint applies. The
writer verifies the LAG configuration and target membership after the native
write. The request shape was observed on the stock UI and applies are
fixture-tested; `--verified-only` excludes these writes.

Applies use a local lock keyed by switch serial number and verify each step
against running inventory. A VLAN create with members or a combined Layer 2
and physical-port change can take multiple writes; `apply_uncertain` means
one or more native writes may already have taken effect.

### SODOLA VLAN and interface writes

The qualified SL-SWTGW218AS and the [draft HRUI Smart-Web profiles](supported-devices.md#hrui-smart-web-drafts)
share this writer. VLAN names are 1–16 printable ASCII characters without
surrounding spaces. Membership and interface changes use the physical ports
listed for each model. Interface writes support PVID and frame admission.

Affected ports must have a known link state, and the switch must have no
configured link aggregates when changing physical ports. A VLAN containing
aggregate members cannot be rewritten. VLAN 1 and VLANs in use as a PVID
cannot be deleted. Move a port's PVID before removing its untagged membership
in that VLAN. A new PVID requires existing untagged membership in the target
VLAN.

### TP-Link VLAN and interface writes

The qualified TL-SG108E supports 802.1Q VLAN create, rename, membership
updates, and delete, plus per-port PVID and administrative state. The web UI
must have 802.1Q enabled for VLAN or PVID changes; changing port
administrative state does not require it.

Use `vlan dot1q enable` or `vlan dot1q disable`. A request for the current
mode is a no-op. Enabling allows a flat default port-based configuration.
Disabling requires the default VLAN 1, untagged on every port, with no
additional VLANs; the native operation clears 802.1Q settings. Both
transitions require default PVIDs and management VLAN, no LAG or MTU VLAN
configuration, and at most one active physical link with all link states
known. Preview the mode, VLAN 1 membership, and PVIDs before applying:

```sh
switchctl command --dry-run --host 192.0.2.10 --username admin vlan dot1q disable
```

The corresponding JSON API mutation is:

```json
{"api_version":1,"resource":"vlan_mode","action":"update","vlan_mode":{"mode":"none"}}
```

- VLAN names are 1–10 ASCII letters, digits, hyphens, or underscores. A
  new VLAN must include at least one tagged or untagged physical port
  (`1`–`8`). To supply both sets in a single create, use the typed JSON API.
- Ports affected by a membership or interface change must have a known link
  state and must not belong to a LAG. VLAN 1 cannot be deleted. Move a port's
  PVID before deleting that VLAN, removing the port from it, or changing
  its membership there from untagged to tagged. The destination PVID must
  already include the port untagged.
- A local session lock prevents cooperating commands from logging each
  other out on the same web endpoint. An apply also locks by switch MAC
  address and revalidates the running configuration under that lock.
- The driver rereads VLAN and port settings after each write. A combined PVID
  and administrative state change can return `apply_uncertain` if stopped
  after the PVID change.

Preview creating VLAN 42 with an untagged member:

```sh
switchctl command --dry-run --host 192.0.2.10 --username admin \
  vlan create 42 Lab with untagged ports 2
```
