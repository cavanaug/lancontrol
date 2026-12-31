# Driver development checklist for agents

**lanctl** — https://github.com/cavanaug/lancontrol

Use this checklist when adding a driver, extending a model profile, or
qualifying another operation. [CONTRIBUTING.md](../CONTRIBUTING.md) is the
contributor guide. The [Automation API v1 contract](automation.md),
[EOS CLI guide](cli.md), and [qualification ADR](adr/0001-emulator-derived-driver-qualification.md)
define the behavior to preserve.

## 1. Establish scope and keep an evidence record

1. Check the branch and working tree. Read the
   [support matrix](supported-devices.md), [candidate catalog](candidate-devices.md),
   [follow-up work](../TODO.md), registry, and nearest family’s implementation
   and fixtures. Check the vendor ADR before adding models that may already
   be covered. For a new capability, inventory every registered driver in the
   device class, implement it through a shared typed contract, and test each
   driver's native path. Mark a verified firmware limitation `FW_Unsupported`
   in the support matrix. Record missing evidence or driver implementation
   as open work.
2. Record the exact model, hardware revision, firmware, bootloader/UI
   revision when material, and physical and logical port layout. Record the
   observed management mode, source URLs, and CLI classification for new
   candidates. Separate the exact stock build from the version shown by
   the demo. Document which fields and operations the evidence covers.
3. Compare the public login fingerprint, native authentication and session
   behavior, read and write formats, and port representation. Add an exact
   **profile** to an existing **family** when those contracts match. Use a
   separate family when the protocol differs. A matching chipset, UI,
   vendor, or model prefix is insufficient. Establish the read path first;
   qualify each write operation separately.

| Evidence available | What to expose |
| --- | --- |
| Public documentation or demo assets only | Catalog the candidate and its gaps. For a tested simulation, use an explicit local replay target; do not use the demo login or canned JSON as a network driver. |
| Stock native protocol evidence plus fixtures for an exact, hardware-unverified profile | Mark the connection `Draft: true`. Bind only the evidenced and fixture-tested services. `--verified-only` excludes the draft. |
| Exact revision checked on authorized hardware | Document each operation actually verified. Promote only the scope that passed; an inventory read does not qualify a write or save. |
| Operator attestation for an exact profile and operation | Record the attestation separately from measured evidence. Where admitted by policy, bind only the attested scope under `--verified-only`. |

## 2. Add discovery and typed reads

- Register new switch web families in the [switch driver registry](../internal/drivers/switching/registry.go).
  AP drivers and their fixtures live separately in [`internal/drivers/wireless/`](../internal/drivers/wireless/).
  Use the shared [HTTP policy](../internal/transport/webmgmt/http.go): bounded public
  probes, the selected origin, redirect restrictions, and existing
  HTTPS-to-HTTP fallback rules. Establish the family before invoking
  `switches.Credentials`. Return `ErrNoMatch` only for a pre-login family
  miss. Authentication errors and unsupported authenticated identities are
  terminal; do not fall through to another driver with those credentials.
- Honor `--verified-only` in discovery. A draft-only network family can
  skip probing when excluded; a mixed family should exclude draft candidates
  as early as the fingerprint or authenticated identity allows. Preserve
  native identity checks on the default path. Keep replay separate from
  network dispatch.
- Qualify exact authenticated identity, media, counts, and port identifiers.
  Reject overlapping matches and mismatched layouts. Preserve native port
  and LAG identifiers in the typed result rather than renumbering by row
  position. Account for combo ports, SFP uplinks, and logical LAG ports where
  evidenced. Reject malformed, duplicate, or incomplete native rows instead
  of filling in guessed configuration.
- Use the authenticated model, firmware, and available hardware revision to
  match a profile. Bootloader versions are inventory metadata.
- When the device reports its hardware revision, update the
  [firmware catalog](../internal/firmware/catalog.v1.json) and the exact driver
  profile together. Both binaries embed this JSON file. Keep one entry per
  `vendor`, `model`, and `hardware` identity and set `qualified_firmware` to
  the exact build reported by the device. Check the authenticated firmware
  before binding services and qualify a replacement before changing the
  recommendation.
- After checking the official download page for that hardware revision and
  region, record `latest_vendor_release` with its `version`, HTTPS `source`,
  and `checked_on` date (`YYYY-MM-DD`). Omit it when no current vendor check
  was done. A vendor release can be recorded before qualification; only
  `qualified_firmware` governs stock switch admission. The top-level
  `openwrt` entry tracks its upstream stable release independently of
  board-specific capability qualification.
- Open SSH through `internal/transport/sshmgmt`. The shared `sshconn`
  backend owns platform selection, including Scrapligo PTYs, Windows
  OpenSSH pipes, and in-process password SSH with a verified remote PTY.
  Keep prompts, modes, and command framing in the device profile, not
  the platform backend.
  Verify SSH host keys and require explicit selection of plaintext Telnet.
  Parse complete typed results; do not expose native command passthrough
  as a driver capability.
- Return a typed [`switches.Connection`](../internal/switches/switch.go).
  Bind only available services in `Services`. Keep direct reads and
  `snapshot` consistent. Emit empty arrays where the wire contract promises
  arrays, leave unknown optional fields absent, and preserve explicit false,
  zero, and empty values where meaningful. Prefer device identity, VLANs,
  membership, PVID, and port status before adding diagnostics.

### Share data within a read

Use [`readsnapshot`](../internal/readsnapshot/cache.go) for typed data groups
that several read services derive from the same native response. Put one cache
on the authenticated driver instance. Define keys for validated, immutable
data groups and tag them with their invalidation dependencies. Do not cache
raw protocol replies, credentials (including opaque key values), or objects
that a renderer or caller can mutate. Fetch only the groups the view needs.

- The CLI and API start a read scope for a composed view. A group normally
  lives only within that operation. A positive maximum age opts that group
  into connection-local reuse; qualify that freshness policy first. No scope
  means a live read. A snapshot is not a device-wide atomic transaction.
- Invalidate affected groups by dependency tag after a native write attempt,
  including a lost acknowledgement. Invalidate all on reconnect or close.
  Device events can invalidate groups, too; without an event source, use a
  bounded age or operation-only reuse for externally changeable state.
- Force refresh skips data from earlier operations but still shares within the
  new read. Bypass caching for mutation guards, backup, restore, independent
  readback, and any intentional before/after check. A failed refresh must not
  silently report an old value. A load that overlaps invalidation must not
  republish the invalidated value.
- Test the public command's complete native request sequence, a narrow view
  that skips unrelated groups, and a second request that observes changed
  data. Prove dependency invalidation and freshness without removing any
  identity, ownership, or consistency check.

## 3. Qualify mutations without changing the public contract

The minimum bar for any configuration capability, on every driver, is an
exact-profile test of the typed edit through the native management operation
and independent configuration readback. A stateful fixture based on the
exact stock management surface can meet that bar. Verify the intended and
affected settings, preservation of unrelated state, and a no-op reapply where
the operation is idempotent. An accepted request alone is insufficient.

Distinguish fixture readback, live configuration readback, operator attestation,
and hardware behavior such as packet forwarding, log delivery, or loop
blocking. Hardware tests harden the evidence; they are not a prerequisite for
qualifying the configuration translation. Do not infer hardware behavior
from a verified configuration change.

Apply the same distinction to every capability: test that reads decode the
native surface and that actions invoke the correct native operation and
interpret its reported result. Independent measurement of the device's
physical or network behavior is additional evidence.

1. Map one typed intent to the minimum native operation the exact firmware
   supports. Expose only the evidenced fields. Where the console supports
   staging, keep `configure session`, `show session-config diffs`, `commit`,
   and `abort` behavior consistent with the CLI guide. Use the same safety
   checks through the API, one-shot command, and shell; preserve the original
   staged baseline across previews and commits.
2. Decide which services to bind. `VLANEdit` and `PortEdit` are staged shell
   services; `VLANWrite` and `InterfaceWrite` are typed JSON mutation
   services. Use `BindStagedEdits` when the typed mutator safely checks
   staged baselines under its apply lock and supports the staged operation.
   Leave unsupported services nil. Use `WriteCapabilityError` when a probe
   failed to determine write support, not for a known read-only profile.
   Bind `ConfigCopyWrites` with the native `ChangeSet` for the exact VLAN and
   interface fields it accepts; single-operation writers do not establish
   batch support. A mixed apply with comparison-only settings requires a
   guarded batch that can recheck those settings under the write lock.
3. Use the same validation for plan and apply. Plan and no-op apply send
   no native writes. On apply, lock by device identity using the family’s
   established scheme. Inside the lock, refresh identity, the staged
    baseline and relevant protected state. Check management paths, LAGs, and
    VLAN/PVID dependencies as appropriate to the profile. A live link alone
    does not block ordinary VLAN and physical-interface changes.
    Refuse the operation if a required protection check cannot be
   resolved. Preserve fields the intent did not change.
4. Verify each native write using readback of both intended and affected
   state. Recheck prerequisites before any dependent write. A successful
   response or simulated Apply is not verification. If a write was attempted
   and later steps or readback fail, return the typed uncertain outcome
   (`ErrApplyUncertain` or the family error mapped to it). Do not silently
   retry or roll back an uncertain write.
5. Treat management IPv4 as a separate capability. Document whether the
   profile can read static/DHCP mode, address and prefix, default gateway,
   and IPv4 DNS. Distinguish configured values from effective DHCP state;
   do not fill missing lease or DNS data with guesses. Expose previews only
   when they can validate the native constraints. Changing a management
   address needs separately authorized recovery testing, same-device
   verification after reconnect, and DHCP rediscovery where applicable.

Never apply changes to public vendor demos. Use fixtures for write-path
development and an authorized lab device with a recovery path for live
writes. Treat startup save and backup as separate protocols and document
whether either was actually verified.

## 4. Verify the public behavior and report the result

Use stateful loopback fixtures to test exact requests and the state returned by
subsequent reads. Keep real credentials, tokens, addresses, native backups,
and vendor firmware out of the repo. Select cases that exercise the profile:

| Area | Minimum fixture coverage where applicable |
| --- | --- |
| Discovery | Wrong public surface never requests credentials; rejected login and unknown authenticated revision stop dispatch; `--verified-only` excludes draft connections. |
| Inventory | Exact layout, malformed/incomplete responses, and consistent direct reads and snapshots. Capabilities match the services offered. |
| Staging and apply | No writes during plan/no-op; stale or protected state rejected before a write; smallest supported delta; successful native readback. |
| Uncertain apply | Lost write response, unchanged or divergent readback, and failure between steps are reported as uncertain after an attempted write. |

For save and reboot qualification, compare the intended and observed
`api get /snapshot` captures offline:

```sh
go run ./internal/switchrecovery expected.json observed.json
```

This checks VLAN names, tagged and untagged membership, and PVIDs. Missing
evidence cannot pass, and link status is ignored. The comparator does not
establish snapshot origin, fresh boot, or which startup image the device
used; establish those independently in the lab test.

Use the examples below rather than building a generic abstraction before
you have a second proven consumer:

- Profile lookup and HTML authentication: [HRUI profiles](../internal/drivers/switching/hrui/profiles.go)
  and [client tests](../internal/drivers/switching/hrui/client_test.go).
- Draft REST identities, wire fixtures, and write protections:
  TRENDnet REST [profile tests](../internal/drivers/switching/trendnetrest/profiles_test.go)
  and [write tests](../internal/drivers/switching/trendnetrest/write_test.go).
- Shared staged edits and a typed driver adapter:
  [`internal/switches/stage.go`](../internal/switches/stage.go) and
  [TRENDnet adapter](../internal/drivers/switching/trendnet.go).
- Network dispatch and public API checks:
  [switch registry tests](../internal/drivers/switching/registry_test.go)
  and [`api_test.go`](../internal/switchcli/api_test.go).
- Explicit local replay:
  [JetStream replay](../internal/drivers/switching/tplinkjetstream/fixture.go)
  and [tests](../internal/drivers/switching/tplinkjetstream/fixture_test.go).

Run the [repository verification commands](../CONTRIBUTING.md#local-verification),
including `go test -race -mod=readonly ./...`. In the PR, link the evidence
and state the exact revisions and capabilities added, tests run, whether
hardware was used, and what remains untested. Update the candidate catalog,
the relevant vendor ADR or evidence record, and the support matrix as
appropriate. Update the automation or CLI docs when public behavior changes.
