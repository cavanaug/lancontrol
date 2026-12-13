# Automation API v1

Use `switchctl api` from scripts, agents, and other integrations. It discovers
a supported profile and exchanges vendor-neutral JSON. Use the typed API for
every read and change; the API does not execute arbitrary native commands.

## Invocation

Run the executable from `PATH`, or use `./switchctl` for a local build.
Examples use documentation addresses. Substitute only a management target
you are authorized to read or change.

```text
switchctl api OPERATION --host HOST [--username USER] [--allow-http]
switchctl api plan --host HOST [--username USER] [--allow-http] --input -
switchctl api apply --host HOST [--username USER] [--allow-http] --input - --apply
```

- Put `api` first and all flags after the operation. `--input -` is required
  for `plan` and `apply`; send the request on stdin and close it. Only `apply`
  accepts `--apply`, and the flag is required.
- Inject `SWITCHCTL_PASSWORD` into the child environment from a secret store.
  There are no API prompts. Supply `--username` for profiles that require it.
  Never put the password in flags, URLs, JSON, or logs.
- A web target is a bare hostname or IP address, optionally with a port, or
  an HTTP(S) origin with no credentials, path beyond `/`, query, or fragment.
  Bracket IPv6 addresses in origins and when specifying a port. Bare hosts
  use HTTPS by default. `--allow-http` uses HTTP for bare hosts and permits
  explicit `http://` origins. An explicit `https://` stays HTTPS.
- Only the NETGEAR Remote Diagnostics profile uses `telnet://HOST[:PORT]`.
  Telnet defaults to port `60000`, requires a username, and sends
  credentials in plaintext. Use plaintext transports only when authorized
  on a trusted management network.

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
| `device` | `{brand, model, hardware?, firmware, boot?}` |
| `snapshot` | `{device, capabilities, vlans, interfaces, lags}` |
| `vlans` | Array of `{vlan_id, name, tagged_ports, untagged_ports}` |
| `interfaces` | Array of `{port, pvid?, description?, enabled?, link_up?, admission?}` |
| `lags` | Array of `{lag_id, members, mode?}` |
| `plan`, `apply` | `{changed, before, after}` for the requested VLAN or interface |

`?` denotes an optional field; a missing field is unknown or not reported.
Preserve meaningful values such as `enabled: false` and `description: ""`.
`enabled` is administrative state; `link_up` is reported physical link
state. When reported, `admission` is `all`, `tagged-only`, or `untagged-only`.
VLAN IDs and PVIDs are integers. Port and LAG identifiers are strings: reuse
their exact inventory values. Lists are arrays, including empty results and
empty membership sets. `before` and `after` use the read row shapes, with
JSON `null` for a nonexistent row.

The `snapshot` capability keys are `vlans`, `interfaces`, `lags`, `vlan_write`,
and `interface_write`. A false read capability results in `[]` in `snapshot`
and `unsupported` from the corresponding direct read. An empty array with a
true capability means the read found no rows. There is no per-field write
capability; check the profile restrictions and run `plan`.

| `error.code` | Meaning and caller action |
| --- | --- |
| `invalid_request` | Check invocation, input types and fields, or the profile's input limits. |
| `not_found` | The requested resource does not exist. Refresh inventory before choosing a new action. |
| `unsupported` | The profile, operation, or requested field is unavailable. Stop rather than falling back to native commands. |
| `conflict` | Running state, a safety guard, or a competing apply prevented the change. Reread, resolve the underlying conflict, and plan again. |
| `unavailable` | Connection, authentication, or a required device read/probe failed. Diagnose the failure before continuing. |
| `apply_uncertain` | At least one native write was attempted. Stop dependent changes and reconcile running state before deciding what to do. |

For example, a nonzero exit after unverified writes may return:

```json
{"api_version":1,"error":{"code":"apply_uncertain","message":"A switch write was attempted. Reread running state before retrying."}}
```

## Mutation requests

`plan` and `apply` take the same request. Send one JSON object (up to 64 KiB)
with `api_version: 1`, `resource`, `action`, and exactly one matching
`vlan` or `interface` object. Unknown or duplicate object keys, `null` field
values, and trailing JSON values are rejected.

| `resource` | `action` | Input object |
| --- | --- | --- |
| `vlan` | `create` | `vlan_id` (integer 1–4094), `name` (nonempty string); optional `tagged_ports`, `untagged_ports` (arrays of port strings). Fails with `conflict` if the VLAN exists. |
| `vlan` | `update` | `vlan_id`; optionally `name`, `tagged_ports`, `untagged_ports`. The VLAN must exist. |
| `vlan` | `delete` | `vlan_id`. Deleting an absent, deletable VLAN is a no-op. |
| `interface` | `update` | `port` (string); optionally `pvid` (integer 1–4094), `description` (string), and `enabled` (boolean). The request schema also recognizes `admission` (string), but no supported API profile exposes it for writes. |

On update, omit a mutable field to preserve its live value. A supplied
membership array replaces the entire corresponding set; `[]` requests that
the set be cleared, subject to profile guards. On interface updates,
`enabled: false` disables the port; on TRENDnet `description: ""` clears the
description. Do not pass inventory-only fields such as `link_up` back as intent.

## Read, plan, apply, verify

1. **Read.** Run `snapshot`, confirm the device identity matches the intended
   target, and check the capability for the requested resource. Record the
   affected VLANs, interfaces, PVIDs, link state, and LAG membership for
   review. A missing required field is not a reason to assume a safe value.
2. **Plan.** Send one resource intent to `plan`. It checks a proposed change
   against current running state with no configuration writes. Inspect
   `data.changed`, `data.before`, and `data.after`, including the impact on
   affected ports. If `changed` is false, skip apply. A plan is a preview:
   its response has no token and does not reserve the state.
3. **Apply.** Only after the specific change is authorized, send the same
   request to `apply` with `--apply`. Apply rereads, revalidates, and
   recomputes against live state. Serialize writes to a device across your
   integrations; use one request per change. If the approved baseline has
   changed, reread and review a fresh plan before applying.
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
switchctl api plan --host 192.0.2.10 --username admin --input - < vlan-intent.json
```

A successful plan for the example state parses as:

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
switchctl api apply --host 192.0.2.10 --username admin --input - --apply < vlan-intent.json
switchctl api snapshot --host 192.0.2.10 --username admin
```

Issue the second command after checking the apply result. If the authorized
device only speaks HTTP, use `--host http://192.0.2.10 --allow-http` in each
invocation for this example.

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
administrative state. An interrupted VLAN create can leave a reserved ID
that is not visible in VLAN inventory. In that case, or if reads cannot
establish the state, stop and ask an operator to reconcile the switch before
submitting another write. There is no atomic batch or automatic rollback.

## Supported profiles

All listed profiles expose `device`, `vlans`, `interfaces`, and `snapshot`
subject to read and capability discovery success.

| Qualified profile | Transport and credentials | Additional JSON API support | Interactive support |
| --- | --- | --- | --- |
| SODOLA SL-SWTGW218AS, hardware `V1.1`, firmware `V1.9` | HRUI Smart-Web; username and password | `lags`; no `plan` or `apply` | Reads and diagnostics, staged VLAN/PVID/frame-admission edits, native backup export and offline decode |
| NETGEAR GS308T, firmware `1.0.5.12`, bootloader `1.0.0.1` | Smart Managed Pro web; password only | No LAG read or writes; VLAN and interface rows can include LAG labels | VLAN and switchport reads, port status and LLDP |
| Same NETGEAR GS308T profile via Remote Diagnostics | Explicit Telnet; username and password | No LAG read or writes | VLAN and switchport reads (including frame admission), MAC table |
| TRENDnet TEG-3284WS, firmware `1.00.003` | Web RPC; username and password | `lags`; guarded VLAN and interface `plan` and `apply` with a qualified web UI revision | VLAN, switchport, and LAG reads |

### TRENDnet write restrictions

- An unrecognized web UI revision leaves inventory available with both write
  capabilities `false`. A failed UI probe makes `snapshot`, `plan`, and
  `apply` return `unavailable`; `device` and the direct inventory reads can
  still succeed. Direct reads do not establish write support.
- Both `plan` and `apply` require a literal management IP. Apply uses a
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

Go callers can import [`github.com/cavanaug/switchctl/switches`](../switches/client.go)
for the same inventory and mutation types.
