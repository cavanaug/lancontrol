# Automation API v1

Use `switchctl api` from scripts, agents, and other integrations. It discovers
a supported profile and exchanges vendor-neutral JSON. Use the typed API for
every read and change; the API does not execute arbitrary native commands.

## Invocation

Run the executable from `PATH`, or use `./switchctl` for a local build.
Examples use documentation addresses. Substitute only a management target
you are authorized to read or change.

```text
switchctl api OPERATION --host HOST [--username USER] [--allow-http] [--verified-only]
switchctl api --dry-run --host HOST [--username USER] [--allow-http] [--verified-only] < mutation.json
switchctl api --host HOST [--username USER] [--allow-http] [--verified-only] < mutation.json
```

- For inventory, put the operation after `api`. For mutations, send the
  request on stdin and close it. A mutation executes unless `--dry-run` is set.
- Existing integrations can still use `api plan --input -` and
  `api apply --input - --apply`.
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
- Only the NETGEAR Remote Diagnostics profile uses `telnet://HOST[:PORT]`.
  Telnet defaults to port `60000`, requires a username, and sends
  credentials in plaintext. Use plaintext transports only when authorized
  on a trusted management network.
- OpenWrt DSA uses `ssh://[USER@]HOST[:PORT][/BRIDGE]`. The local `ssh` executable
  must be able to log in with a key and verify the server against a known host
  key. The user defaults to `root`; `--username` can also set it. Bridge
  selection is required when more than one VLAN-filtering DSA bridge qualifies.
  Use `snapshot`, `device`, `vlans`, or `interfaces` for [OpenWrt DSA inventory](supported-devices.md#gl-mt6000).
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
fixture="jetstream-fixture://$PWD/internal/tplinkjetstream/testdata/sg2008"
switchctl api snapshot --host "$fixture"
switchctl command --host "$fixture" --dry-run interface 1/0/7 switchport pvid 30
```

Use a single shell session to inspect simulated changes after `commit`.
Reopening the fixture restores the original data.

## Parse the response

Collect stdout, stderr, and the exit status separately. For a completed API
invocation, parse stdout as one JSON object with `api_version: 1` and exactly
one of `data` or `error`. Treat exit zero with valid `data` for the operation
as success. For a nonzero exit and a valid `error`, branch on `error.code`;
`error.message` is for display. Treat version mismatches, malformed or missing
output, and exit statuses that disagree with the envelope as invocation
failures. Never infer success from an exit status or log line alone.

| Operation | Value of `data` on success |
| --- | --- |
| `device` | `{brand, model, hardware?, firmware, boot?, draft?}` |
| `snapshot` | `{device, capabilities, vlans, interfaces, lags}` |
| `vlans` | Array of `{vlan_id, name, tagged_ports, untagged_ports}` |
| `interfaces` | Array of `{port, pvid?, description?, enabled?, link_up?, admission?}` |
| `lags` | Array of `{lag_id, members, mode?}` |
| `management_ipv4` | `{interface, mode, configured?, effective?, name_servers, dns_enabled}` |
| Mutation | `{changed, before, after}` for the requested resource; CLI access uses `{enabled}` for both rows |

`?` denotes an optional field; a missing field is unknown or not reported.
Preserve meaningful values such as `enabled: false` and `description: ""`.
`enabled` is administrative state; `link_up` is reported physical link
state. When reported, `admission` is `all`, `tagged-only`, or `untagged-only`.
VLAN IDs and PVIDs are integers. Port and LAG identifiers are strings: reuse
their exact inventory values. Lists are arrays, including empty results and
empty membership sets. `before` and `after` use the read row shapes, with
JSON `null` for a nonexistent row.

The `snapshot` capability keys are `vlans`, `interfaces`, `lags`, `vlan_write`,
`vlan_mode_write`, `interface_write`, `telnet_cli_write`, `ssh_cli_write`,
`management_ipv4`, `management_ipv4_plan`, and `management_ipv4_write`.
A false VLAN, interface, or LAG capability results in `[]` in `snapshot`
and `unsupported` from the corresponding direct read. An empty array with a
true capability means the read found no rows. There is no per-field write
capability; check the profile restrictions and use `--dry-run` to validate a request.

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
| `vlan_mode` | `enable` | `mode: "802.1q"`. Explicitly enables switch-wide 802.1Q on a supported profile. |
| `interface` | `update` | `port` (string); optionally `pvid` (integer 1–4094), `description` (string), `enabled` (boolean), and `admission` (`all`, `tagged-only`, or `untagged-only`). Writable fields depend on the profile. |
| `telnet_cli` | `update` | `enabled` (boolean). Enables or disables the switch's plaintext Telnet CLI listener. |
| `ssh_cli` | `update` | `enabled` (boolean). Enables or disables the switch's SSH CLI listener. |
| `management_ipv4` | `update` | At least one of `mode`, `address`, `gateway`, or `name_servers`. Preview only. |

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
switchctl api --dry-run --host 192.0.2.10 --username admin < vlan-intent.json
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
switchctl api --host 192.0.2.10 --username admin < vlan-intent.json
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
switchctl api --dry-run --host 192.0.2.10 <<'JSON'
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
  Affected ports must have a known-down link and cannot be in a LAG or be
  any of the protected ports `1`, `24`, `25`, `26`, or `28`.
- VLAN 1 cannot be renamed or deleted. A VLAN cannot be deleted while in
  use as a PVID or bound to an IP interface. You cannot remove a port's
  untagged membership in its current PVID VLAN. To set a PVID, the target
  VLAN must already exist and contain the port as an untagged member.
- Adding an untagged member may also move the port's PVID to that VLAN
  and remove its earlier untagged membership. Review the impact before
  applying and reread the affected interface and VLAN rows afterward.

### TRENDnet TEG-3102WS VLAN and interface writes

The qualified web UI on hardware `v1.0R`, firmware `v1.00.16`, and protocol
`v3.01.347` supports static VLAN create, rename, membership updates and
delete, plus physical-port PVID, frame admission, administrative state
and description. VLAN IDs are `1`–`4094`. VLAN names are 1–32 ASCII letters
or digits. Port descriptions are up to 127 characters and also accept spaces,
hyphens and underscores. Write qualification checks the served web UI
bundle's digest. An unrecognized bundle leaves the read services available.

VLAN 1 and VLANs used for management, routing, or voice service are
protected. Membership changes and port writes require known-down physical
ports outside LAGs and the management uplink. A new PVID requires existing
untagged membership; a VLAN in use as a PVID cannot be deleted. The driver locks
applies by switch MAC and rereads the VLAN and port configuration after each
native write. Creating a VLAN with members, or updating Layer 2 and
physical port settings together, uses two steps. A failure after the first
step can return `apply_uncertain`.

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
`g1`–`g8` to be link-down and outside any LAG. VLANs with dynamic or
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

Affected ports must be standalone physical interfaces (`g1`–`g26`) with the
link down. Interface writes support PVID, frame admission, administrative
state, and descriptions of up to 64 printable ASCII characters with no
surrounding spaces. Set untagged membership in the destination VLAN before
changing a PVID. Move the PVID before removing the port's untagged membership
in its old VLAN.

Applies use a local lock keyed by switch serial number and verify each step
against running inventory. A VLAN create with members or a combined Layer 2
and physical-port change can take multiple writes; `apply_uncertain` means
one or more native writes may already have taken effect.

### SODOLA VLAN and interface writes

On the qualified SL-SWTGW218AS, VLAN names are 1–16 printable ASCII
characters without surrounding spaces. Membership and interface changes use
physical ports `1`–`9`. Interface writes support PVID and frame admission.

Affected ports must be confirmed link-down, and the switch must have no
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

Use `vlan dot1q enable` to explicitly enable 802.1Q. It is a no-op when
802.1Q is already enabled. The transition allows a flat default Port Based
configuration with all ports in VLAN 1; it rejects other VLAN setups,
non-default PVIDs, LAGs, unknown link state, or more than one active link.
Preview the mode, VLAN 1 membership, and PVIDs before applying:

```sh
switchctl command --dry-run --host 192.0.2.10 --username admin vlan dot1q enable
```

The corresponding JSON API mutation is:

```json
{"api_version":1,"resource":"vlan_mode","action":"enable","vlan_mode":{"mode":"802.1q"}}
```

- VLAN names are 1–10 ASCII letters, digits, hyphens, or underscores. A
  new VLAN must include at least one tagged or untagged physical port
  (`1`–`8`). To supply both sets in a single create, use the typed JSON API.
- Ports affected by a membership or interface change must have a known-down
  link and must not belong to a LAG. VLAN 1 cannot be deleted. Move a port's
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

Go callers can import [`github.com/cavanaug/switchctl/switches`](../switches/client.go)
for the same inventory and mutation types.
