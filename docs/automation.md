# Automation API v1

Use `lanctl api` from scripts, agents, and other integrations. It discovers
a supported profile and exchanges vendor-neutral JSON with one device per
invocation. The method and resource path select a typed operation. There is
no HTTP listener, and the API does not execute arbitrary native commands.
This guide covers `switch-v1`; see the [wireless API](wireless/api-v1.md)
for `wireless-v1`.

Export the self-contained OpenAPI 3.1 contract offline, without a target,
credentials, or network access:

```sh
lanctl api openapi --schema switch-v1 > switch-openapi.json
```

The document lists all methods, paths, and schemas.
`x-lanctl-transport` describes executable arguments, input sources,
output and exit status. OpenAPI response keys are logical status labels;
callers use the process exit status and JSON result. The document's paths
are not network endpoints. See the [Layer 2 model and MIB audit](api-mib-alignment.md)
for field semantics, units, and evidence limits.

## v0.4.11 compatibility note

VLAN create and update requests no longer accept `untagged_ports`, including
requests staged in an API session. This is an intentional breaking change
within API v1. VLAN read responses still report the field. Remove it from
requests that only edit names or tagged membership. If a workflow depends on
changing untagged membership, do not drop the field and assume the result is
equivalent: API v1 has no drop-in replacement. Check for a qualified
[EOS access VLAN move](cli.md#editing-running-configuration-directly) on the
target profile before migrating that workflow.

## Invocation

Run the executable from `PATH`, or use `./lanctl` for a local build.
Examples use documentation addresses. Substitute only a management target
you are authorized to read or change.

```text
lanctl api get /RESOURCE [--schema switch-v1] TARGET
lanctl api {post|patch} /RESOURCE [--schema switch-v1] TARGET MODE [BODY]
lanctl api delete /RESOURCE/ID [--schema switch-v1] TARGET MODE

TARGET  --host HOST [--username USER] [--allow-http] [--verified-only]
MODE    --dry-run | --apply
BODY    -d JSON | --data JSON | --data-file FILE
```

Put the method and path after `lanctl api`. Include `--schema switch-v1`
immediately after `/device` or `/capabilities` to select the switch
response shape. Unique method/path pairs select their contract automatically.
Put the remaining request options after the path and optional schema. See `lanctl --help`
for program and shell options, or `lanctl command --help` for one-shot
command options. Each one-shot write targets one resource. Use an
[API session](#configuration-sessions) to stage multiple resources on
a qualified profile.

- Use explicit `get` for reads, `post` to create, `patch` to change
  supplied settings, and `delete` to remove the resource selected by the path.
  **Target and connection** options work with every method; `--host` is
  required.
- **Mutation controls** apply to writes. Use exactly one of `--dry-run` or `--apply`;
  [management IPv4](#management-ipv4) is preview-only. `get` accepts neither
  mutation flags nor data.
- For routes that take a **request body**, send one JSON object
  (UTF-8, up to 64 KiB).
  `-d` and `--data` take it as one argument; `--data-file FILE` reads a file
  and `--data-file -` reads stdin. Supply exactly one data option.
  For bodyless routes such as VLAN deletion, startup save, or reboot, omit
  all data options; check the exported operation contract.
- For password-authenticated profiles, inject `LANCONTROL_PASSWORD` into the
  child environment from a secret store. There are no API prompts. Supply
  `--username` or set `LANCONTROL_USERNAME` for profiles that require a
  username. `--username` overrides the environment. Keep passwords, session
  tokens, and credential-bearing data out of argv, URLs, request JSON and logs.
  API errors report sanitized messages rather than raw device failures.
- A web target is a bare hostname or IP address, optionally with a port, or
  an HTTP(S) origin with no credentials, path beyond `/`, query, or fragment.
  Bracket IPv6 addresses in origins and when specifying a port. Bare hosts
  try HTTPS first and retry over HTTP if the TCP connection is refused,
  times out, or the endpoint responds in plain HTTP. The retry happens before
  authentication and does not apply to TLS certificate errors. Use an
  explicit `http://` or `https://` origin to force the scheme.
  `--allow-http` forces HTTP for bare hosts.
- OpenWrt DSA uses `ssh://[USER@]HOST[:PORT][/BRIDGE]`. The local `ssh` executable
  must be able to log in with a key and verify the server against a known host
  key. A URL username or `--username` takes precedence over `LANCONTROL_USERNAME`.
  If no username is supplied, the SSH login defaults to `root`. Bridge
  selection is required when more than one VLAN-filtering DSA bridge qualifies.
  Use `get /snapshot`, `get /device --schema switch-v1`, `get /vlans`, or `get /interfaces` for
  [OpenWrt DSA inventory](supported-devices.md#gl-mt6000).
  OpenWrt release advisories go to stderr. A rejected stock switch build
  returns `unsupported` with the recommended firmware when the authenticated
  hardware revision and older build are known. See the
  [firmware policy](supported-devices.md#firmware-policy).
- For [offline TP-Link replay](#offline-tp-link-replay), use
  `jetstream-fixture:///absolute/directory`.
- Use `--verified-only` to exclude draft profiles and local replay.
  The TL-SG108E v4.0 profile has hardware-verified inventory; some
  fixture-qualified diagnostics are still excluded.

Use device-local identifiers exactly as returned in inventory. To form a
path, percent-encode each identifier as one UTF-8 segment, leaving the
literal route and its separators intact. The API splits at literal `/`
and decodes each segment exactly once. Interface `1/0/7` is
`/interfaces/1%2F0%2F7`; encode a literal `%` as `%25`. Integer IDs use
positive decimal digits without signs or leading zeros. Do not append
queries, fragments, trailing slashes, empty segments, or dot segments.

Automation should pass an argument array (for example,
`["lanctl", "api", "get", "/interfaces/1%2F0%2F7", "--host", "192.0.2.10"]`).
Do not build a shell command string from inputs. Check stdout, stderr and
the process exit separately. For human usage help, `lanctl api --help`
prints text. `lanctl api openapi` lists the schemas offline; select one
with `--schema` to export its contract rather than a resource envelope.

## Configuration sessions

`lanctl api session --schema switch-v1 --host HOST` opens a JSON Lines session for one
target. Send one request ending in a newline and read its response before
sending the next. The offline OpenAPI export describes session framing,
messages, and limits under `x-lanctl-transport.session`.

`stage` takes the same typed method, path, and body as a one-shot
VLAN, interface, or syslog mutation and returns a step number.
`unstage` removes a step. `preview`
checks the combined draft without writing. Use `commit` directly, or
pass the `preview_id` returned by `preview` to require its baseline to
still match. A successful commit clears the draft and keeps the session
open. `exit` or EOF discards only pending changes; it does not undo writes.
For a guarded apply, read `data.preview_id` from a successful `preview`
reply and send it in `{"op":"commit","preview_id":ID}` only after review.

Try creating a VLAN and then adding a tagged member in one local session:

```sh
fixture="jetstream-fixture://$PWD/internal/drivers/switching/tplinkjetstream/testdata/sg2008"
lanctl api session --schema switch-v1 --host "$fixture" <<'JSONL'
{"op":"stage","method":"post","path":"/vlans","body":{"vlan_id":42,"name":"Guest"}}
{"op":"stage","method":"patch","path":"/vlans/42","body":{"tagged_ports":["1/0/7"]}}
{"op":"commit"}
{"op":"exit"}
JSONL
```

Callers should check each response even when the process exits successfully.
If a write was attempted and the commit stops, the response reports earlier
verified steps, uncertain steps, and untouched steps. The session then accepts
`exit`; reread live state before starting another session. A commit can use
multiple native writes and can partially apply. On attempted steps,
`persistence.save_mode` describes firmware behavior: `automatic`,
`separate_save`, or `unknown`. A verified step confirms the running change.

## Updating an existing caller

Use the method-first form and put instance identifiers in the path. Send
only the fields defined by the operation's request body, not a mutation
operation envelope. For example, preview a rename for VLAN 42:

```sh
lanctl api patch /vlans/42 --host HOST -d '{"name":"Guest"}' --dry-run
```

## Offline TP-Link replay

Models marked **Offline replay** in the [TP-Link table](supported-devices.md#tp-link)
use saved data, without credentials or a network connection. Try the bundled
SG2008 fixture from a source checkout:

```sh
fixture="jetstream-fixture://$PWD/internal/drivers/switching/tplinkjetstream/testdata/sg2008"
lanctl api get /snapshot --host "$fixture"
lanctl api get /interfaces/1%2F0%2F7 --host "$fixture"
lanctl api patch /interfaces/1%2F0%2F7 --host "$fixture" -d '{"pvid":30}' --dry-run
lanctl command --host "$fixture" --dry-run 'configure session
interface 1/0/7
 switchport pvid 30
exit
commit'
```

Use a single shell session to inspect simulated changes after `commit`.
Reopening the fixture restores the original data.
Optional demo captures add read-only diagnostics: `swtPortCfgModel.json`
for the jumbo-frame limit, `stpCfg.json` and `stpCfgPara.json` together for
bridge settings, `stpSummary.json` for operational spanning tree, and
`igmpGlobalCfg.json` for global IGMP configuration.

## Parse the response

Collect stdout, stderr, and the exit status separately. For a completed API
resource invocation, parse stdout as one JSON object with `api_version: 1`
and exactly one of `data` or `error`. Exit `0` means a successful read,
preview, verified apply, or no-op. Exit `1` means a reported failure;
branch on `error.code` and use `error.message` for display. Stderr is for
diagnostics. Process launch failures, interruption, or stdout failures
may produce no complete JSON. Treat version mismatches, malformed or missing
output, and exit statuses that disagree with the envelope as invocation
failures.

Successful mutations return `changed`, `dry_run`, `before`, and `after`
inside `data`. A preview always sets `dry_run: true` and `changed: false`;
`would_change` is present only on previews and tells whether applying the
plan would change state. `after` is proposed on previews and verified on
applies. An apply sets `dry_run: false`, with `changed: false` for a no-op.
`before` and `after` are typed values for the operation; JSON `null`
represents an absent resource, such as after deletion.

VLAN membership and physical interface changes can proceed on live ports.
Description-only edits do not trigger the live-traffic advisory.
Previews and applies can include an optional top-level `warnings` array:

```json
{
  "api_version": 1,
  "data": {"changed": false, "dry_run": true, "would_change": true, "before": null, "after": {"vlan_id": 30, "name": "Lab", "tagged_ports": ["9"], "untagged_ports": []}},
  "warnings": [
    {"code":"live_port_change","message":"This change may interrupt traffic on live ports.","ports":["9"]}
  ]
}
```

The advisory uses link state sampled before the operation. A missing warning
does not establish that the port is down. Warnings do not change the result
or require acknowledgement and can accompany `apply_uncertain`.

| `error.code` | Meaning and caller action |
| --- | --- |
| `invalid_request` | Check the invocation, path syntax, input types and fields, or the profile's input limits. |
| `not_found` | The path is unregistered or the requested instance does not exist. Refresh inventory before choosing an action. |
| `method_not_allowed` | The registered path has no operation for that method. Check the contract. |
| `fw_unsupported` | The exact stock firmware was confirmed not to support this operation. This is `FW_Unsupported` in the CLI and support matrix. |
| `unavailable` | Lancontrol has not implemented the operation for this profile. It could be added later; this is not a firmware limitation. |
| `unsupported` | The requested profile, mode, field, or options are outside the admitted scope. This includes qualification policy and is not evidence that the firmware lacks the feature. |
| `conflict` | Running state, a safety guard, or a competing apply prevented the change. Reread and resolve the conflict. |
| `authentication_failed` | The device rejected authentication, when the driver can distinguish it. Check the credentials. |
| `operation_failed` | This attempt could not connect or complete a required operation, read, or capability probe. Investigate the failure; it says nothing about feature support. |
| `apply_uncertain` | At least one native write was attempted. `error.outcome` is `"unknown"`. Reread running state before proceeding. |

The error code describes the requested operation, not the whole device.
For example, the qualified TL-SG108E v4 build reports `fw_unsupported` for
`GET /ntp` but `unavailable` for `GET /qos`: its firmware exposes QoS and
Lancontrol does not implement that read. A false or omitted capability flag
alone is not evidence for either classification. Older binaries used
`unavailable` for runtime failures; use the executable's `api openapi`
contract when supporting multiple builds.

One-shot `conflict` responses can include a machine-readable `reason`,
`affected_resources`, and `suggested_readback`. For example, `vlan_in_use_as_pvid`
can identify both the VLAN and a dependent interface. `state_conflict` means
the driver did not identify a more specific cause. Use `GET` on the suggested
paths on the same switch before trying another write.

For example:

```json
{"api_version":1,"error":{"code":"apply_uncertain","outcome":"unknown","message":"A switch write was attempted. Reread running state before retrying."}}
```

## Paths and capabilities

The API describes possible operations; each connected profile decides
which are available. `{id}` is a VLAN or MSTP instance integer, a mirror
session integer, or a device-local identifier for the other paths.
Exact reads return one row, with the same fields as in the corresponding
collection. The OpenAPI export is the reference for field-level schemas.

| Area | GET paths | Write methods and paths |
| --- | --- | --- |
| System and inventory | `/device`, `/system`, `/capabilities`, `/snapshot` | `PATCH /system` |
| Next boot | `/boot/firmware`, `/boot/configuration` | `PATCH /boot/firmware`, `PATCH /boot/configuration` |
| VLANs | `/vlans`, `/vlans/{id}` | `POST /vlans`; `PATCH` and `DELETE /vlans/{id}`; `PATCH /vlans/mode` |
| Interfaces | `/interfaces`, `/interfaces/{id}`, `/interfaces/{id}/vlan` | `PATCH /interfaces/{id}` |
| Status and counters | `/interface-status`, `/interface-counters`, `/interfaces/{id}/status`, `/interfaces/{id}/counters` | — |
| PoE | `/poe/ports`, `/interfaces/{id}/poe` | `PATCH /interfaces/{id}/poe` |
| Aggregation | `/lags`, `/lags/{id}`, `/lag-config` | `PATCH /lag-config/{id}`, `/lacp`, `/lacp/ports/{id}` |
| Management | `/management/ipv4`, `/management/ipv6` | `PATCH /management/ipv4` (apply where supported), `/management/telnet-cli`, `/management/ssh-cli` |
| Switch lifecycle | — | `POST /startup-config/save`, `POST /system/reboot` (standalone `--apply`) |
| Copper cable test | — | `POST /interfaces/{id}/cable-test` (standalone `--apply`) |
| Remote syslog | `/syslog` | `POST /syslog`; `DELETE /syslog/{id}` (`{id}` is the host) |
| Time synchronization | `/ntp` | `PATCH /ntp` |
| LLDP | `/lldp/config`, `/lldp/local`, `/lldp/neighbors` | `PATCH /lldp/config` |
| STP and RSTP | `/spanning-tree`, `/spanning-tree/rstp`, `/spanning-tree/rstp/ports`, `/spanning-tree/bpdu-passthrough` | `PATCH /spanning-tree/rstp`, `/spanning-tree/rstp/ports/{id}`, `/spanning-tree/bpdu-passthrough` |
| MSTP | `/spanning-tree/mstp` | `PATCH /spanning-tree/mstp/region`; `POST /spanning-tree/mstp/instances`; `PATCH` and `DELETE /spanning-tree/mstp/instances/{id}` |
| Loop diagnostics | `/loop-detection`, `/loop-detection/ports`, `/loop-protection` | `PATCH /loop-detection` |
| IGMP | `/igmp-snooping`, `/igmp-snooping/config`, `/igmp-snooping/groups`, `/igmp-snooping/fast-leave` | `PATCH /igmp-snooping/config`, `/igmp-snooping/fast-leave/{id}` |
| MLD | `/mld-snooping/config`, `/mld-snooping/groups`, `/mld-snooping/fast-leave` | `PATCH /mld-snooping/config`, `/mld-snooping/fast-leave/{id}` |
| DHCP and ARP | `/dhcp-snooping`, `/dhcp-snooping/bindings`, `/arp-inspection` | `PATCH /dhcp-snooping`, `/arp-inspection` |
| Mirroring | `/mirror-sessions` | `PATCH /mirror-sessions/{id}` |
| QoS and storm control | `/qos`, `/qos/ports`, `/storm-control` | `PATCH /qos`, `/qos/ports/{id}`, `/storm-control/{id}` |
| Frame limit and forwarding table | `/jumbo-frames`, `/bridge/fdb` | — |

`GET /snapshot` returns `device`, `capabilities`, `vlans`, `interfaces`, and
`lags`. `GET /system` returns `device` plus reported chassis identifiers,
uptime in seconds, memory in bytes, CPU percentage, and settings where
available. A profile without extended system information still reports its
device identity. `GET /capabilities` returns capability flags directly:
`vlans`, `interfaces`, `lags`, `vlan_write`,
`vlan_mode_write`, `interface_write`, `telnet_cli_write`, `ssh_cli_write`,
`management_ipv4`, `management_ipv4_plan`, `management_ipv4_write`, and
additional feature flags such as `interface_status`, `interface_counters`,
`syslog`, and `syslog_write` when present. Capability keys are not URL paths.
Unbound optional capabilities are omitted; a failed write-capability
probe returns `operation_failed` from `/capabilities` or `/snapshot` while direct
inventory reads may still work.
A false VLAN, interface, or LAG capability results in `[]` in `/snapshot`.
A direct read without an implementation reports `unavailable`, or a
qualification boundary reports `unsupported`. An empty array with a
true capability means the read found no rows. There is no per-field write
capability for most interface fields; `port_isolation_write` specifically
indicates the `isolated` setting. Use `--dry-run` to validate a request.

`/vlans` reports `vlan_id`, `name`, `tagged_ports`, and `untagged_ports`.
`GET /vlan-definitions` (`vlan_definitions` capability) reports running
`vlan_id` and `name` without a membership claim. On Aruba Instant it lists
explicit single-ID name mappings, not unnamed datapath VLANs or VLAN pools.
On devices with a VLAN membership reader it projects the same IDs and names
as `/vlans`. It does not enable VLAN changes or imply membership support.
`/interfaces/{id}/vlan` derives `tagged_vlans` and `untagged_vlans` from
reported VLAN membership and includes the interface's independent `pvid`
when available. VLAN IDs and PVIDs are integers. Port and LAG labels are
strings. On interface rows, `enabled` is administrative state, `link_up`
is reported link state, and `admission` is `all`, `tagged-only`, or
`untagged-only` when known. The RSTP port read may omit administrative
`enabled`; a forwarding role does not supply it.
The status routes report configured and negotiated settings where known;
`sfp_module: "empty"` means a confirmed empty cage.

Interface counters include the device's native good/bad packet totals.
Optional `traffic.in` and `traffic.out` contain qualified measurements:
`octets` (32-bit), `hc_octets` (64-bit), unicast, non-unicast, multicast and
broadcast packet counts, discards and errors. Missing fields are unreported;
zero is a measurement. Keep full 64-bit integer precision when decoding.
`/jumbo-frames` describes the switch-wide limit in bytes. IPv6 management
addresses use CIDR; a configured gateway does not establish an effective
route. Global IGMP and MLD configuration keep their IP families independent;
`vlans_unavailable` distinguishes unreported per-VLAN configuration.

### Next-boot selection

`GET /boot/firmware` reports the device's two firmware slots,
their image versions (omitted for empty slots), the current `image1` or `image2`,
and `next_boot`. `GET /boot/configuration` reports native configuration
slots as `config1` and `config2`, with separate `current` and `next_boot`
selections. `current` is the slot used at boot.
The API uses bare slot IDs; the connected shell spells storage names with
a trailing colon, such as `image2:` or `config2:`.

```sh
lanctl api get /boot/firmware --host HOST
lanctl api patch /boot/firmware --host HOST -d '{"next_boot":"image2"}' --dry-run
lanctl api get /boot/configuration --host HOST
lanctl api patch /boot/configuration --host HOST -d '{"next_boot":"config2"}' --dry-run
```

Use `--apply` to update and verify a selection. Applying an already selected
target is a no-op. These standalone changes take effect at the next boot.
They do not reboot the switch, install firmware, save running configuration,
or copy configuration between slots. A config-slot selection does not
verify the contents of that slot. These operations are outside `api session`.
The normal firmware profile checks still apply after the switch boots.
On `apply_uncertain`, read the corresponding resource before deciding
whether to retry.

See [boot selection qualification](supported-devices.md#boot-selection-qualification).
`GET /capabilities` reports `boot_firmware`, `boot_firmware_write`,
`boot_configuration`, and `boot_configuration_write` when available.

### Firmware maintenance

The standalone firmware routes use local paths on the controller and cannot
be staged in JSON Lines configuration sessions. Check `firmware_upgrade`
in `/capabilities` on a supported switch profile.

| Route | Request | Authorization |
| --- | --- | --- |
| `POST /firmware/prepare` | `directory`, exactly one of `image` (local path) or `latest: true`, optional `keep_settings` (default `true`) | None; may transfer and validate an image, with no flash write |
| `POST /firmware/deploy` | `directory` from prepare | `--apply` |
| `POST /firmware/upgrade` | New `directory`, optional `keep_settings` | `--apply`; prepare and deploy using Attended Sysupgrade |

Prepare returns the exact build and image checksum in `plan`, with
`status: "prepared"`. An attended request can return `up_to_date`.
Deployment saves a native backup in the prepared directory. A successful
OpenWrt handoff returns `submitted`. An unconfirmed handoff reports
`apply_uncertain`; the prepared directory and backup remain available.

### Time synchronization

`GET /ntp` reports the configured clock mode, a known polling interval in
seconds, and the configured servers. `servers` is an array, even when empty.
Server role, port, priority, and version are reported only where the profile
supplies them. The optional `status` contains observed update and attempt
details when available; it does not assert synchronization. See the `ntp`
capability and the [profile coverage](supported-devices.md#ntp-and-sntp).

On profiles with `ntp_write`, use standalone `PATCH /ntp` with one operation:
`add`, `remove`, or `mode: "unicast"` to enable the time client. To add, supply
a bare IP address or DNS name as `host`.
Depending on the device, `add` optionally accepts `role` (`primary` or
`secondary`), `port`, `priority` (1–3), or `version` (1–4). To remove, supply
the configured host as a string. Adding a matching entry or removing a
missing entry is a no-op. Adding the same host with different options is a
conflict. Peer-only requests preserve the current clock mode.

```sh
lanctl api patch /ntp --host 192.0.2.2 --dry-run -d '{"add":{"host":"time.example"}}'
lanctl api patch /ntp --host 192.0.2.2 --dry-run -d '{"remove":"time.example"}'
lanctl api patch /ntp --host 192.0.2.2 --dry-run -d '{"mode":"unicast"}'
```

The GS308T and TEG-3284WS accept peer additions while in Local Time. Add the
primary and then the secondary before enabling SNTP. On NETGEAR these are
priorities `1` and `2`; an existing third peer is retained. On TRENDnet RPC use
`role` instead of priority. The GS308T omits unicast poll settings in Local
Time; in that case activation uses its documented defaults (64-second interval,
5-second timeout, one retry). TRENDnet REST needs active SNTP for peer edits, so
from Local Time send mode and the initial peers in the same request:

```sh
lanctl api patch /ntp --host 192.0.2.2 --dry-run \
  -d '{"mode":"unicast","servers":[{"host":"192.0.2.10","role":"primary","port":123},{"host":"time.example","role":"secondary","port":123}]}'
```

The optional `servers` array is for profiles that enable SNTP and set peers in
one native operation. It adds the listed peers without replacing omitted peers.
On OpenWrt, add addresses first; activation sets UCI `system.ntp.enabled`.

Use `--apply` to send the edit and verify native running readback. `before` and
`after` show mode and peers, including in dry-run. These requests do not invoke
a separate switch-wide save; where the native UI requires one, save separately.
OpenWrt applies through its persistent UCI configuration. `GET /ntp` reports
operational status where available. A successful apply or previous time update
does not establish current synchronization. This patch is not a JSON Lines
configuration-session step.

Clients can distinguish `ntp_writer_unqualified` (unsupported under the current
profile or connection policy), `ntp_clock_mode_required`, `ntp_native_prerequisite`,
and `ntp_primary_required` in the error's `reason`.

### Remote syslog

Use `api get /syslog` to read the switch's remote destinations. `severity` is the
native syslog level (0–7), when reported. `enabled` at the top level is the
global forwarding setting, and `enabled` on a destination is its configured
forwarding state where available. `port` and `transport` are omitted if the
native read cannot establish them. Neither enable flag proves collector delivery.

```sh
lanctl api get /syslog --host 192.0.2.2
lanctl api post /syslog --host 192.0.2.2 -d '{"host":"collector.example","port":5140}' --dry-run
lanctl api delete /syslog/collector.example --host 192.0.2.2 --dry-run
```

Use `--apply` in place of `--dry-run` to change the switch and verify native
readback. Removal selects the host in the path and takes no JSON. `before` and `after`
contain the full `syslog` resource. Omit `port` to use the profile's default
for a new destination. Profiles that allow an explicit port accept a UDP
destination port from 1 through 65535 subject to their native bounds. Creating
the same host preserves its settings; requesting a different port conflicts.
Deleting an absent host is a no-op. A different existing host must be removed
explicitly. Configurations with multiple destinations can be read but cannot
be changed through this resource.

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
On the TRENDnet TEG-3284WS `1.00.003` / boot `2.00.001`, the LLDP writer
accepts `{"enabled":true}` or `{"enabled":false}` and verifies that the
existing timers and all physical-port settings are retained.

On profiles advertising `loop_detection_mode_write`, send
`{"mode":"disabled"}`, `{"mode":"detection"}`, or `{"mode":"prevention"}`
to `PATCH /loop-detection`, subject to the native profile's available modes.
Detection reports loops; Prevention may block a port. Supply either `mode`
or the existing `enabled` field. A mode-aware profile requires an explicit
mode to enable loop protection.

`mirror_sessions_toggle: true` means disabling a session retains its
destination and source lists. On the matching TRENDnet RPC profiles,
`PATCH /mirror-sessions/1` with `{"enabled":false}` disables the session
without clearing it. Source and destination edits are supported through the
API and shell; the EOS `no monitor session` clear is unsupported. The
fixture-qualified writes are excluded by `--verified-only`.

| Route | Example JSON body |
| --- | --- |
| `patch /lldp/config` | `{"advertisement_interval_seconds":30,"hold_multiplier":4}` |
| `patch /spanning-tree/rstp` | `{"enabled":true,"protocol":"rstp"}` |
| `patch /storm-control/4` | `{"broadcast_kbps":320}` |
| `patch /interfaces/4` | `{"isolated":true}` |
| `patch /qos/ports/4` | `{"cos":5}` |
| `patch /igmp-snooping/config` | `{"global":{"enabled":true}}` |
| `patch /mirror-sessions/1` | `{"enabled":true,"destination_port":"5","rx_source_ports":["4"]}` |
| `patch /interfaces/4/poe` | `{"power_limit_watts":15}` |
| `post /spanning-tree/mstp/instances` | `{"id":1,"vlans":[42],"priority":32768}` |

Pass the body on stdin with `--data-file - --dry-run` for a preview, or
`--data-file - --apply` to change running configuration. A per-port CoS change
preserves trust unless `trust_enabled` is explicitly supplied. See
[qualification evidence and limits](adr/0008-trendnet-layer2-qualification.md).
For `/spanning-tree/rstp`, `rstp_write` indicates global enable/disable in RSTP mode;
`rstp_bridge_write` adds bridge priority and timers. `rstp_protocol_write`
indicates support for [selecting either RSTP or MSTP](adr/0019-trendnet-rstp-enablement.md)
and enabling or disabling MSTP. To change protocols, disable spanning tree
first, then request the desired `protocol` (`"rstp"` or `"mstp"`) with
`"enabled": true`. The transition requires the default MSTP region and no
configured instances.

On the exact TRENDnet profiles in [the RSTP qualification record](adr/0019-trendnet-rstp-enablement.md),
`expected_live_ports` permits spanning-tree and BPDU passthrough changes
in a maintenance window with a local recovery path. Use a
nonempty list of exact physical IDs from `/interfaces`. Every reported
live link must match that list; omit it to require every link down. This
does not allow configured LAGs or bypass the other profile guards. Preview
with the same request before applying. On TEG-3284WS, `/spanning-tree/bpdu-passthrough`
accepts `{"enabled":true}` or `{"enabled":false}`. Include `"port":"7"`
to target a single physical port; omit `port` to target all ports.
Spanning tree must be disabled to change BPDU passthrough.
On the exact TEG-3284WS profile above, global RSTP enablement and global
LLDP writes are available under `--verified-only`. In the TRENDnet RPC driver,
`writer_missing` means the profile has no implementation, while
`writer_unqualified` means an implementation exists but the connected
profile or options do not qualify it. RSTP prerequisites report `conflict`
with a specific reason, such as `rstp_topology_prerequisite` or
`rstp_bpdu_passthrough_enabled`.

An MSTP VLAN already assigned to another instance cannot be moved atomically.
See the [cross-driver qualification record](adr/0013-layer2-cross-driver-qualification.md)
and the OpenAPI contract for supported request fields.

Layer 2 diagnostics besides LAGs are direct reads, independent of `/snapshot`.
An omitted `active_members` means the switch did not report active LAG
membership; `[]` means it reported none. A true `groups_unavailable` means an
empty `groups` array cannot establish that no multicast memberships exist.
On the qualified GL-MT6000, `/igmp-snooping` reports the bridge's shared
IGMP/MLD `enabled` flag, and `/bridge/fdb` includes entries from Linux and unambiguous
chip-only learned entries when present.
Spanning-tree and loop-protection status text, including timers and port
roles, is presented as reported by the driver. Do not infer guard settings
from operational status.

Connections using draft profiles report `draft: true` in `/device` and in
the `device` object in `/snapshot` and `/system`. This marks profiles that
still need hardware qualification.

## Mutation requests

A preview and apply take the same method, path, and body. Use a typed
resource object for `post` and `patch`, with at least one field. Fields at
the top level describe the resource directly. The method and path supply
the action and any path ID; do not repeat that ID in the body. For a
collection create, include the new object's key when its schema requires
one. `api_version` is a response field. Unknown or duplicate keys, `null`
values, and trailing JSON values are rejected.

| Method and path | Input object |
| --- | --- |
| `POST /vlans` | `vlan_id` (integer 1–4094), `name` (nonempty string); optional `tagged_ports` (array of port strings). |
| `PATCH /vlans/{id}` | One or more of `name`, `tagged_ports`. |
| `DELETE /vlans/{id}` | No body. The VID in the path selects the row. |
| `PATCH /vlans/mode` | `mode: "802.1q"` enables switch-wide 802.1Q; `mode: "none"` disables it. |
| `PATCH /interfaces/{id}` | One or more of `pvid` (integer 1–4094), `description` (string), `enabled` (Boolean), `admission` (`all`, `tagged-only`, or `untagged-only`), and `isolated` (Boolean). Applicable fields depend on the profile. `force: true` is a qualified description-only override, not an interface setting. |
| `PATCH /management/telnet-cli`, `/management/ssh-cli` | `enabled` (Boolean). Changes the corresponding switch CLI listener. |
| `PATCH /management/ipv4` | At least one of `mode`, `address`, `gateway`, or `name_servers`. Apply support depends on the exact profile and requested fields. |
| `PATCH /system` | At least one of `name`, `location`, or `contact`. An empty string requests a clear where supported. |
| `PATCH /boot/firmware` | `next_boot: "image1"` or `"image2"`. The selected bank must contain firmware. |
| `PATCH /boot/configuration` | `next_boot: "config1"` or `"config2"`. The identifier selects an existing device slot. |

For system metadata, use `get /system` for current settings and
`get /capabilities` to check `system_name_write`, `system_location_write`,
and `system_contact_write`. For example:

```sh
lanctl api patch /system --host switch.example --data-file - --dry-run <<'JSON'
{"location":"Rack 12"}
JSON
```

PATCH preserves omitted fields. Explicit `false`, `0`, `""`, and `[]`
request values where accepted: for example, `enabled: false` disables a
writable port, `broadcast_kbps: 0` removes a qualified storm limit, and
`description: ""` clears a writable description. A supplied `tagged_ports`
array replaces that entire set; `[]` requests clearing it, subject to profile
guards. `untagged_ports` is read-only and is rejected in create and update
requests, including staged requests. Do not pass inventory-only fields such
as `link_up` as intent.

To converge on a desired state, read current state and submit only the
needed change. On qualified profiles, a VLAN create for an existing ID
returns `conflict`; patching a missing VLAN returns `not_found`; deleting an
already absent, deletable VLAN is a no-op. Repeating a PATCH that already
matches running state is a no-op if the request is otherwise eligible.
MSTP instance create with identical settings and deleting an absent MSTP
instance are no-ops on the qualified writer; an existing instance
with different settings conflicts. See [remote syslog](#remote-syslog) for
destination-specific rules. Protection or capability checks can still
reject an operation before it becomes a no-op.

For example, preview a VLAN deletion without sending a body:

```sh
lanctl api delete /vlans/42 --host 192.0.2.10 --username admin --dry-run
```

## Read, preview, execute, verify

1. **Read.** Run `get /snapshot`, confirm the device identity matches the intended
   target, and check the capability for the requested resource. Record the
   affected VLANs, interfaces, PVIDs, link state, and LAG membership for
   review. A missing required field is not a reason to assume a safe value.
2. **Preview.** Send one resource intent with `--dry-run` to check the change
   against current running state with no configuration writes. Inspect
   `data.would_change`, `data.before`, and `data.after`, including the impact on
   affected ports. If `would_change` is false, skip execution. A dry run
   has no token and does not reserve the state.
3. **Execute.** Only after the specific change is authorized, send the same
   request with `--apply` in place of `--dry-run`. The API rereads,
   revalidates, and recomputes against live state. Serialize writes across your
   integrations; use one request per change. If the approved baseline has
   changed, reread and review a fresh preview before applying.
4. **Verify.** Require a valid success envelope. `data.changed` is false for
   a verified no-op; for a changed resource, `data.after` represents the
   verified running result (or `null` after deletion). Compare the result
   with the approved intent, then reread affected inventory, including other
   VLANs or interfaces implicated by a membership change. The result only
   describes the requested row. Some firmware saves automatically on apply.
   API success verifies running state and does not confirm that the changes
   will survive a reboot. See [save and reboot qualification](supported-devices.md#save-and-reboot-qualification)
   for profile-specific evidence.

Example: preview removing the tagged members from VLAN 42 on a qualified
TRENDnet switch. In this example port `7` is the only tagged member and
must pass the affected-port checks.

```sh
lanctl api get /snapshot --host 192.0.2.10 --username admin
cat > vlan-intent.json <<'JSON'
{"tagged_ports":[]}
JSON
lanctl api patch /vlans/42 --host 192.0.2.10 --username admin --data-file vlan-intent.json --dry-run
```

A successful dry run for the example state parses as:

```json
{
  "api_version": 1,
  "data": {
    "changed": false,
    "dry_run": true,
    "would_change": true,
    "before": {"vlan_id": 42, "name": "Lab", "tagged_ports": ["7"], "untagged_ports": []},
    "after": {"vlan_id": 42, "name": "Lab", "tagged_ports": [], "untagged_ports": []}
  }
}
```

Here `data.would_change` is `true`; the planned operation clears port `7` from
`data.after.tagged_ports` and preserves the VLAN name and untagged membership.
After review and authorization, apply and verify with:

```sh
lanctl api patch /vlans/42 --host 192.0.2.10 --username admin --data-file vlan-intent.json --apply
lanctl api get /snapshot --host 192.0.2.10 --username admin
```

Issue the second command after checking the apply result.

## Management IPv4

Use `lanctl api get /management/ipv4 --host HOST` on profiles with the
`management_ipv4` capability. Use `patch /management/ipv4 --apply` on
profiles with `management_ipv4_write`; `management_ipv4_plan` indicates
whether the same operation supports an optional `--dry-run`. `configured` and `effective`
use the shape `{address, gateway?}`, where `address` is an IPv4 CIDR string.
On DHCP, `configured` is absent and `effective` reports active address
settings when available. `name_servers` lists the configured IPv4 DNS servers;
`dns_enabled` reports whether the switch's DNS client is enabled.

The hardware-qualified TEG-3102WS and GS324T allow static address changes
within the current subnet under `--verified-only`. Both require fresh
same-device readback after the management service returns. The TEG-3102WS
also verifies the original uplink. See the
[per-profile qualification](supported-devices.md#management-ipv4-write-qualification)
for other IPv4 fields and modes.

The GS324T reports the management VLAN and IPv4 DNS settings. The
SL-SWTGW218AS reports the mode and static configuration; its IP settings
page has no IPv4 DNS fields or verified active DHCP lease data.
The TL-SG108E v4.0 reports DHCP mode without an effective lease when the
settings page cannot distinguish the active lease from fallback values.
Both profiles support static and DHCP changes. See the
[per-profile qualification](supported-devices.md#management-ipv4-write-qualification)
for their hardware and fixture coverage.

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
lanctl api patch /management/ipv4 --host 192.0.2.10 --data-file - --dry-run <<'JSON'
{"mode":"static","address":"192.0.2.20/24","gateway":"192.0.2.1","name_servers":["192.0.2.53"]}
JSON
```

For DHCP apply, `--verify-address ADDRESS` can name a known lease address
for same-device readback. It is a CLI option, separate from the JSON body.
Static apply uses the requested address for readback. For a changed apply,
`verification: "verified"` means the driver confirmed the resulting settings
on the same device. `verification: "acknowledged"` means the device explicitly
accepted the request but readback is unavailable (`after: null`).
A disconnect without either a qualified acknowledgment or matching readback,
or contradictory readback, returns `apply_uncertain`. Find the switch and
read its state before deciding whether to try another write. DHCP can assign
a different IPv4 address; use the lease table and the original device MAC to
locate it. This operation is not accepted in JSON Lines configuration sessions.
An address-changing preview or apply includes a `management_ipv4_reconnect`
advisory naming the new static address or explaining how to find the DHCP lease.

## Save startup configuration or reboot

Check `/capabilities` for `startup_config_save` and `reboot`.
These actions require an explicit `--apply` and accept no request body.
They are separate from boot image selection and cannot be staged in a
JSON Lines configuration session.

```sh
lanctl api post /startup-config/save --host HOST --apply
lanctl api post /system/reboot --host HOST --apply
```

A successful save reports `verified_resources` and the selected `slot`
when the switch exposes named slots. A successful reboot reports
`uptime_before_seconds` and `uptime_after_seconds` from the same switch.
Reboot does not implicitly save running settings. An unverified outcome
after either action is attempted returns `apply_uncertain`.

## Test a copper cable

Check `/capabilities` for `cable_test`. Use the interface ID reported by the
switch; the action accepts one enabled, idle physical copper port per request.
The driver checks available management, aggregation, and loop-protection
state before transmitting the test. A cable test can disrupt the tested link.

```sh
lanctl api post /interfaces/7/cable-test --host HOST --apply
lanctl command --host HOST test l1 cable base-t interfaces 7 --apply
```

The action takes no request body and cannot be staged, previewed, or forced.
The result contains the firmware's reported status and any available cable
lengths, fault distances, or pair measurements in meters. If the test may
have started but its result cannot be verified, the API reports
`apply_uncertain`. The action does not repeat the test automatically.

## Recover after an uncertain or partial apply

Treat `apply_uncertain`, or an apply without a trustworthy result (for
example, a timeout or lost stdout), as a possible partial change. Do not
replay the request, assume rollback, or continue a dependent change. Use
`get /snapshot` or the available direct reads to compare affected resources
with the original inventory and desired state. Surface the differences for
review. If the desired state is already confirmed, record it without
rewriting. If it is safe to proceed, prepare a new intent and plan for the
remaining delta, then obtain authorization before applying it.

Some TRENDnet operations need multiple device writes. A combined interface
update can change the PVID before failing to change the description or
administrative state. On the TEG-3284WS, an interrupted VLAN create can leave a
reserved ID that is not visible in VLAN inventory. In that case, or if reads
cannot establish the state, have an operator reconcile the switch before
submitting another write. There is no atomic batch or automatic rollback.

## Read-only Ansible and Terraform examples

Install `lanctl` on the automation runner and inject `LANCONTROL_PASSWORD`
into the runner environment for a password-authenticated device. These
examples only collect inventory. For mutations, check the integration
against the current executable's emitted contract and preview the change
on the exact target profile.

In Ansible, use `ansible.builtin.command` with `argv` on the controller.
Set `switch_host` in your inventory. Add `--username` and the username as
separate entries if the profile requires them.

```yaml
- name: Read switch VLAN inventory
  delegate_to: localhost
  check_mode: false
  ansible.builtin.command:
    argv: [lanctl, api, get, /vlans, --host, "{{ switch_host }}"]
    expand_argument_vars: false
  register: switch_vlans
  changed_when: false
  no_log: true

- name: Check the API response contract
  ansible.builtin.assert:
    that:
      - envelope.api_version == 1
      - envelope.data is defined
      - envelope.error is not defined
  vars:
    envelope: "{{ switch_vlans.stdout | from_json }}"
  no_log: true
```

After the check, use `(switch_vlans.stdout | from_json).data` for the VLAN
array. The command task already fails on a nonzero exit.

Terraform's [external data source](https://registry.terraform.io/providers/hashicorp/external/latest/docs/data-sources/external)
expects a string map, so a read-only adapter can wrap the VLAN array as a
JSON string. Save the example as `read_switch.py` beside your Terraform
configuration:

```python
import json
import subprocess
import sys

query = json.load(sys.stdin)
args = ["lanctl", "api", "get", "/vlans", "--host", query["host"]]
if query.get("username"):
    args.extend(["--username", query["username"]])
result = subprocess.run(args, capture_output=True, text=True, timeout=30)
if result.returncode != 0:
    sys.exit("lanctl VLAN read failed")
envelope = json.loads(result.stdout)
if (
    envelope.get("api_version") != 1
    or "error" in envelope
    or not isinstance(envelope.get("data"), list)
):
    sys.exit("unexpected lanctl response")
print(json.dumps({"vlans_json": json.dumps(envelope["data"])}))
```

```hcl
terraform {
  required_providers {
    external = { source = "hashicorp/external" }
  }
}

data "external" "switch_vlans" {
  program = ["python3", "${path.module}/read_switch.py"]
  query   = { host = "192.0.2.10" }
}

locals {
  switch_vlans = jsondecode(data.external.switch_vlans.result.vlans_json)
}
```

Keep credentials out of the Terraform query, result, and state. The
external data source is for reads; it can run during planning or refresh.

## Supported profiles

See [Supported devices and automation](supported-devices.md) for the
qualified device revisions and the read/write matrix. Use `get /capabilities`
or `get /snapshot` to check what the connected device exposes.

### TRENDnet write restrictions

- An unrecognized web UI revision leaves inventory available with both write
  capabilities `false`. A failed UI probe makes `/snapshot` and mutations
  return `operation_failed`; `/device` and the direct inventory reads can
  still succeed. Direct reads do not establish write support.
- Both previews and writes require a literal management IP. A write uses a
  local TRENDnet lock keyed by address, shared by cooperating tools using
  the same home directory. It does not coordinate across controllers.
- VLAN/PVID IDs are `1`–`4094`. Membership accepts only unique physical port
  strings `"1"` through `"28"`, with no tagged and untagged overlap. Names are
  1–32 printable ASCII characters; interface descriptions are 0–32.
  LAG configuration and frame-admission writes are unsupported.
- Changed operations validate the startup image and fresh running state.
  Affected ports must have a known link state. The stock TEG-3284WS profile
  treats ports `1`, `24`, `25`, `26`, and `28` as potentially carrying
  management traffic. Adding tagged membership on a port that isn't already
  a member of that VLAN raises `protected_port_change` and can proceed.
  Other changes on these ports require `--force` on each preview or apply
  and raise `protected_port_override`. The profile advertises
  `port_protection_force` in `get /capabilities`.
  The override covers the port list only; it does not bypass LAG, live-state,
  management VLAN binding, or PVID checks. If a write cuts off readback,
  the result is `apply_uncertain`.
- VLAN 1 cannot be renamed or deleted. A VLAN cannot be deleted while in
  use as a PVID or bound to an IP interface. You cannot remove a port's
  untagged membership in its current PVID VLAN. To set a PVID, the target
  VLAN must already exist and contain the port as an untagged member.

On the exact TEG-3284WS and draft TEG-3182WS `1.00.003` profiles,
`show interfaces description` lists `po1`–`po8` when the suffix fallback is
available. A physical description can end with a `lag.desc-` field,
for example `uplink lag.desc-NAS backup`. The value is everything after the
hyphen through the end of the description. A LAG has a description only
when all configured members, including members that are not forwarding,
have the same nonempty value. The ordinary physical description still
shows the full text.

A description-only patch of a logical interface, such as `/interfaces/po1`,
sets that suffix on every member of a configured, nonempty LAG.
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
`"force": true` alongside `description` in the `patch /interfaces/{id}` body.
Both preview and apply require it independently and report `management_uplink_override` in
`warnings` when the override is used. Force does not apply to changes to
PVID, frame admission, isolation, or administrative state. This override is
fixture-tested and excluded by `--verified-only`.

On this exact stock profile, `show interfaces description` also lists logical
ports `t1`–`t8`. A description-only `patch /interfaces/{id}` can set or clear the
description of a disabled LAG slot with no members. The driver excludes
management uplinks and checks native port, VLAN, and LAG state after the
write. A previous hardware check of the shared writer set and cleared the
description on disabled, memberless `t8`. `show interfaces description`
confirmed both changes. After the clear, physical interface, VLAN, and LAG
configuration matched the baseline. These updates are excluded by
`--verified-only`.

For example, preview a port description change:

```sh
lanctl api patch /interfaces/4 --host 192.0.2.10 --username admin \
  --dry-run -d '{"description":"Lab"}'
```

### NETGEAR CLI access settings

The qualified GS308T web profile maps `/management/telnet-cli` to **Maintenance →
Troubleshooting → Remote Diagnostics** and `/management/ssh-cli` to **Security → Access →
SSH Configuration**. These settings are independent. The SSH update
preserves the configured port, session timeout, and session limit. Disabling
a listener can disconnect active sessions. VLAN and interface operations
never change these settings as a side effect.

For example, preview disabling Telnet using the authenticated web management
origin:

```sh
lanctl api patch /management/telnet-cli --host 192.0.2.10 -d '{"enabled":false}' --dry-run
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
tagged membership changes, and delete. VLAN IDs for writes
are `2`–`4093`, except `4089` and the active management VLAN. Names are
1–32 ASCII letters, digits, or spaces, with no surrounding spaces.
A VLAN with dynamic or forbidden members cannot have its membership
rewritten or be deleted. A VLAN in use as a PVID cannot be deleted.

Affected physical ports (`g1`–`g26`) must normally be standalone with a known link state.
Interface writes support PVID, frame admission, administrative state, and
descriptions of up to 64 printable ASCII characters with no surrounding
spaces. Changing a PVID requires existing untagged membership in the
destination VLAN.

On GS324T `1.0.0.43` / `B1.0.0.5`, a physical EtherChannel member can be
disabled or re-enabled by itself. Supply only `enabled` in the request.
The preview reports the EtherChannel and possible traffic interruption;
`--force` cannot bypass the protection. Shutting down a member of a LAG
that carries the management VLAN requires another confirmed active member
of that LAG or an active standalone untagged port on the management VLAN.
The driver checks the projected sequence of staged shutdowns and rechecks
the path before each write. Re-enabling a member for recovery does not
require an alternate path. The driver checks member configuration and
verifies the port's administrative state even if the firmware reports an
error after applying it. This member-port path is fixture-tested and
excluded by `--verified-only`.

```sh
lanctl api patch /interfaces/g21 --host 192.0.2.10 --dry-run \
  -d '{"enabled":false}'
```

A VLAN create or a membership-only update to an existing static VLAN can
include tagged logical interfaces `l1`–`l8`. Each LAG must already have at
least two configured physical members with known link states. A create
adds the VLAN first, then rechecks the LAG and writes the VLAN membership.
If the second step fails, the result is `apply_uncertain` and the new VLAN
may exist without the requested membership.
Use `show port-channel dense` or `api get /lags` to read configured and
active members. Tagged LAG writes are fixture-tested and excluded by
`--verified-only`. Creating or reconfiguring a LAG through Lancontrol and
writing a logical PVID on its own are unavailable on this profile.

```sh
lanctl api post /vlans --host 192.0.2.10 --dry-run \
  -d '{"vlan_id":10,"name":"MGMT","tagged_ports":["g5","l2"]}'
```

To move an existing GS324T `1.0.0.43` / `B1.0.0.5` logical LAG's untagged
assignment and PVID together, use:

```sh
lanctl api patch /interfaces/l1/vlan --host 192.0.2.10 --dry-run \
  -d '{"vlan_id":20}'
```

This access VLAN move requires an enabled LAG with at least two confirmed
physical members and one untagged VLAN matching its PVID. The destination must
already exist. The driver rechecks the live model, firmware, bootloader, and
chassis serial against the authenticated session when planning and applying
this operation. Moving off the management VLAN requires another active
standalone port with untagged membership and its PVID on that VLAN. Frame
admission and the LAG configuration are preserved. Firmware marks the previous
VLAN forbidden on the LAG; a reversal restores the assignment but can leave
the opposite exclusion. The preview reports this side effect. The stock form
was exercised on a disconnected LACP group; driver apply and readback are
fixture-tested. `--verified-only` excludes this operation.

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
lanctl api patch /vlans/mode --host 192.0.2.10 -d '{"mode":"none"}' --dry-run
```

- VLAN names are 1–10 ASCII letters, digits, hyphens, or underscores. A
  VLAN create request must include at least one tagged physical port (`1`–`8`).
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

Preview creating VLAN 42 with a tagged member:

```sh
lanctl api post /vlans --host 192.0.2.10 --username admin --dry-run \
  -d '{"vlan_id":42,"name":"Lab","tagged_ports":["2"]}'
```
