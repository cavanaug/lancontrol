# Automation API change-set session

**switchctl** — https://github.com/cavanaug/switchctl

## Purpose

Stage changes to multiple resources on one managed device and commit them
with one request. Callers can optionally preview their combined effect. For example,
create a VLAN, add its port membership, and assign a PVID in one session. The
current API writes one resource per invocation, and the shell holds one
resource draft per configuration session.

Use a local subprocess with newline-delimited JSON over stdin/stdout. The
caller owns the process and its draft; no listener, shared state, or
persistent session store is required. Keep the existing one-shot
method/path interface. A future change-set file or shell integration can
reuse the same typed planner and commit implementation.

## Consistency across the two CLIs

Both binaries use `api session`, the same input framing, and the same
`stage`, `unstage`, `preview`, `commit`, and `exit` operations and outcomes.
Both expose the transport and message schemas via `api openapi`. Share
framing and draft lifecycle code, and supply a product-specific typed
resource parser and backend. Each session targets a switch or an AP, not
both; there is no cross-device commit.

Switch operations use VLAN and interface paths. Wireless session operations
use `POST /wlans`, `PATCH` or `DELETE /wlans/{ssid}`,
`PATCH /wlans/{ssid}/credentials`, and `PATCH /radios/{id}`, with resource
IDs percent-encoded as single path segments. Route fields and bodies map
to the existing typed wireless mutations. Active scans are outside the
configuration draft. Keep the existing one-shot command forms working;
wireless's older resource/`-X`/`--input` invocation is not the new session
protocol.

Apply each device class's existing authentication and exact-profile
write gates. An OpenWrt AP commit may include native persistence and a
runtime reload; report its save mode in the same persistence result.
WLAN credentials stay in request stdin and in-memory drafts,
and never appear in previews, stdout errors, diagnostics, or persistence
results. The read-only Omada replay stays read-only.

## Invocation and protocol

```text
switchctl api session --host HOST [--username USER] [--allow-http] [--verified-only]
wifictl api session --host HOST [--username USER]
```

The target and credentials are fixed for the lifetime of the process.
Connection options follow `session`; use the existing API credential
sources. Requests are processed serially. Send one UTF-8 JSON object per
line and read one JSON response before sending the next. Reserve stdout
for responses and stderr for diagnostics. `switchctl api openapi` should
describe the session message schemas and process lifecycle with a
transport extension; session commands are not resource paths.

Example input, one request at a time:

```jsonl
{"op":"stage","method":"post","path":"/vlans","body":{"vlan_id":10,"name":"MGMT","untagged_ports":["5"]}}
{"op":"stage","method":"patch","path":"/interfaces/5","body":{"pvid":10}}
{"op":"commit"}
{"op":"exit"}
```

To review before committing, send `{"op":"preview"}` and inspect its
result. Send `{"op":"commit","preview_id":1}` with the ID returned by that
preview to require the plan to still match at commit time. A bare
`{"op":"commit"}` always validates the current draft against fresh live state.

| Request | Behavior |
| --- | --- |
| `stage` | Parse a mutation using the same route and body validation as the one-shot API. Append it without writing and return its session-local step number. A rejected request leaves the draft unchanged. |
| `unstage` | Remove a step by number without writing. Remaining steps retain their relative order and numbers. |
| `preview` | Read live state, validate the ordered change set, and return a session-local preview ID, combined diff, step order, and warnings. An accepted edit invalidates the preview ID. |
| `commit` | Validate and apply the current draft. Accept an optional `preview_id` to require the plan to match that preview. Return one result covering every staged step, including warnings even if the caller skipped preview. On success, clear the draft and keep the session open for the next change set. |
| `exit` | Discard the draft, acknowledge the request, and terminate successfully. |

Use the existing success/error convention with `api_version: 1`. Reject
unknown or duplicate fields, malformed paths, and missing or unexpected
bodies. Limit a line to 128 KiB, reuse the 64 KiB request-body limit, and
bound the draft to 100 steps and 1 MiB of accepted mutation data. A problem
with a single well-framed request returns a structured error. If a line
exceeds the framing limit, report an error and terminate without writing.
EOF discards the draft and exits without writing or emitting an unsolicited
response.

## Planning and commit safety

- Stage typed intents, never shell text or vendor commands. Reuse the
  existing mutation schemas, capability checks, and driver safeguards.
  If a preview-only operation or an unqualified combination is staged,
  reject the change set before any write. Preserve any supported
  protected-port override per step in the preview and commit; it cannot
  bypass dependency or live-state checks.
- Evaluate each step against the projected state after preceding steps.
  For example, a PVID may depend on a VLAN that an earlier step creates.
  Validate intermediate states, including membership and PVID constraints,
  rather than relying on the final state alone. If the driver cannot plan
  or verify a sequence, return an error instead of attempting it.
- Before any commit writes, read live state and validate the full draft
  under the driver's per-device write coordination. A preview ID binds
  the draft, authenticated device, and relevant configuration and
  protection inputs. When the caller supplies an ID, reject a missing,
  invalidated, or stale preview with no writes. When the caller omits the
  ID, no prior preview is required.
  Reuse the lock that protects the profile's other writes; do not nest
  existing lock-taking entry points. Before each native step, verify its
  prerequisites and expected state, including changes made by earlier
  steps. Device-side or external changes can still require stopping.
- Apply the smallest qualified deltas, verify each step, and verify the
  intended and affected final state. Staging stays local even when the
  firmware applies and saves in one operation. A commit may persist each
  native step automatically, including earlier steps in a commit that
  later fails. Include known autosave behavior in preview warnings.

## Session termination and results

| Outcome | Session behavior |
| --- | --- |
| Commit verified, including a no-op | Return results, clear the draft, invalidate its preview ID, and wait for the next request. A repeat commit with an empty draft is a no-op. |
| Commit rejected before any write | Return the error and keep the draft open. If the requested preview is stale, the caller can review a new preview or submit a commit without a preview ID. |
| Execution stops after a write attempt | Return the step results and identify the failed step and any uncertain state. Leave the session open for explicit `exit`, with further writes blocked. Read live state before starting a new draft in a new session. Do not automatically retry or roll back. |
| `exit` | Discard pending changes, acknowledge, then close the process. Prior commits remain applied. |

Report each staged step in order as verified, unchanged, failed before its
write, uncertain, or not attempted. Preserve the results of earlier
verified steps if a later one fails, and identify any affected state whose
final value could not be verified. A single commit request is not an atomic
transaction on devices with sequential native writes. If the process is
interrupted or its response is lost after the caller sends `commit`, the
caller needs fresh readback before retrying.

### Save mode

For each step that attempted a write, include a structured `persistence`
result. **Autosave** means that saving is part of the qualified apply
operation on this profile, whether firmware does it internally or the
driver includes it in the native transaction. It does not prove that this
particular write reached the startup configuration.

```json
{
  "persistence": {
    "save_mode": "automatic"
  }
}
```

- `save_mode` is `automatic` for qualified firmware autosave, `separate_save`
  when the change requires a separate save, or `unknown` when behavior for
  that firmware and operation has not been established.
A later step failure does not erase the save mode of an already attempted step.

## Coverage and verification

Qualify the shared contract across all registered drivers in both classes and
track coverage by exact profile. Begin with fixture coverage for VLAN
creation, membership, and PVIDs and for WLAN and radio changes. Leave
profile or operation gaps open;
reserve `FW_Unsupported` for verified firmware limitations. Do not
promote a draft or enable a currently unsupported write through a session.

Exercise the subprocess protocol and native driver fixtures. Cover an
ordered dependent change set, commit without preview, two commits in one
session, a no-op, rejected input, an unknown or stale preview ID, wrong
device identity, zero writes on preview and exit/EOF, concurrent writers,
per-step readback, and a later failure after an earlier verified write.
Exercise automatic, separate, and unknown save modes, including a later
failure after an earlier write. Exiting must not undo the earlier write.
Verify that existing one-shot invocations, help, and the
offline OpenAPI export remain usable. Use only fixtures for write tests
until hardware testing is separately authorized.
