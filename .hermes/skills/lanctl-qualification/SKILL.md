---
name: lanctl-qualification
description: Use when qualifying Lancontrol driver behavior.
version: 0.1.0
author: cavanaug, Hermes Agent
license: MIT
platforms: [linux, macos, windows]
metadata:
  hermes:
    tags: [Lancontrol, Lanctl, Driver-Qualification]
    related_skills: [lanctl-web-onboarding]
---

# Qualify Lancontrol behavior

## When to Use

Use in the Lancontrol checkout for a driver feature, a support claim, an EOS config translation, or a regression affecting the command or API. This is a repository-specific workflow, not authorization to operate lab hardware. For a new model or web UI, start with `lanctl-web-onboarding`. Read `AGENTS.md`; for existing automation use `automation-interface-review` and the executable's live contract. When resuming a handoff, use it as context and recheck the current checkout; do not copy the transcript into project rules.

## Procedure

1. **Name the acceptance boundary.** Check branch/worktree and which executable is being queried; `+dev` does not identify a unique build. Read `docs/driver-development.md`, the appropriate support matrix, and `TODO.md`. Enumerate the registered families, reachable profiles, and affected operations instead of stopping after the first device passes. For an intentional subset, record exclusions and leave broader work open. A review pasted into chat is not by itself an edit or rollout request.
2. **Find the native source of truth.** Read exact identity, stock firmware or vendor UI evidence, nearby readers/writers, and profile bindings. Check the appropriate alternate stock view before marking absence (physical status vs configuration for negotiated speed; physical interface tables vs trunking for LAG descriptions). Do not infer support from a menu label, a sibling model, the presence of a module, or an authenticated but incomplete response. Keep separate columns for native read/write, fixture apply and readback, live configuration, attestation, measured behavior, and persistence. Mark `FW_Unsupported` only for exact-profile evidence. An emulator proves the specific behavior observed, not all device functions. Do not write to public demos.
3. **Pick the public semantics before the payload.** For EOS, verify spelling, mode, units, clear/disable semantics, and side effects; read `docs/eos-variances.md` and ask for review of a new deviation using a concrete input/output example. Exercise the same operation through shell, one-shot and config copy where offered, and use a typed v1 API for automation. Compare direct read, snapshot, advertised capabilities and actual dispatch, including `--verified-only`. A useful error differentiates unimplemented, unknown, and unsupported, and tells the operator what can be read safely next. Preserve unknown vs false, observed empty vs omitted, and configured vs operational facts. For visual changes, render known and generic chassis, narrow and wide viewports, and color and plain output; compare with `docs/front-panel.md`, preserving physical IDs and not using a display fallback to infer typed state.
4. **Prove a transition, not a round-trip no-op.** For EOS copy, export from the intended state; parse and preview against a different exact-profile fixture baseline; assert preview sent zero writes and describes the full final state. Apply via the native writer, read intended and affected values independently, compare unrelated state, then apply again and assert zero writes. Test unmatched comparison-only statements, stale baseline, a protected edit, and ambiguous VLAN configuration; reject before sending writes. Match behavior across clear/enable directions. An accepted request, no-op on an already configured switch, or correct renderer string does not prove application. After an attempted write without verification, report uncertainty and reread; never retry blindly.
5. **Separate operation outcomes.** Management IPv4 needs same-device verification after address changes and DHCP rediscovery under a recovery plan. NTP peer edits are not activation, and activation is not synchronization. Mirroring disable is not clear, a reused cable result slot is not a fresh test, and syslog configuration is not delivery. Save, independently read next-boot state, fresh reboot, and controlled power-loss work are distinct qualification steps; do not perform them merely to test help or copy. For SNMP, compare exact object/instance and units across typed reads, native SNMP where available, and projected results; report inconsistencies and unanswered requests rather than assuming native SNMP is right. Any lab test needs present authorization and a recovery path.

## Verification

For shared SSH changes, run the host-key, reconnect, and framing fixtures
on the host platform. Cross-build both binaries and vet the full Windows
test graph: a binary build can miss references to Unix-only test fixtures.
Check that Scrapligo is absent from Windows binary dependencies. On Linux,
use `-tags lanctl_portable_password_ssh` to exercise the in-process Windows
password backend against loopback fixtures, including trust before credential
resolution, reconnect pinning, and no replay of uncertain writes. Also run
the fixtures on native Windows CI; a cross-build does not qualify native
Windows execution or live device access.

For OpenWrt wireless running-config, qualify netifd's loaded radio and BSS
configuration separately from saved or pending UCI and observed `iw` values.
Use exact release sources to confirm field types and reload state:
`network_vlan` can be a list, not a numeric access VLAN. Execute the native
projection in the shipped-version `ucode` interpreter with a stub ubus
module and synthetic credential canaries; decoding an already-filtered Go
fixture does not prove secrets stayed on the AP. Keep status-only replay
unsupported until a native configuration source is evidenced.

For an exact-SSID protected handoff, filter on the AP before credential
policy inspection or serialization. Use the native interpreter to test a
valid unrelated credential canary, an unrelated unsupported policy, exact
case-sensitive matching, shell-sensitive SSIDs, and matching BSSes across
radios. Assert absence at the SSH boundary, not only in encrypted display.
Verify that missing protection, an unsupported scoped reader, or
reconfiguration cannot trigger a whole-device read. Pass values to the
consumer only in-process or through the protected output path.

For a failed OpenWrt credential export, use the rejected BSS section and
fixed diagnostic reason to narrow the investigation. Do not collect raw
`network.wireless status` or `uci show wireless` output to diagnose it;
both can contain keys. Use the sanitized config for context and request
separate authorization for a targeted hardware read when needed.

For wireless config copy, distinguish a protected default, explicitly
sanitized display, and an unconfigured-key plaintext backup. Test that a
configured provider failure leaves an existing backup untouched, plaintext
copy warns before creating an owner-only file, and the sanitized read never
uses the private key reader. Verify deterministic tokens on two independent
exports in the same native order, a VLAN-only diff without token changes
when row positions stay fixed, and rejection of tokens moved between PPSK
rows. Display and copy number PPSK rows in the order the AP reports them;
do not sort by VLAN, passphrase, or native section name or promise stable
row numbers. Restore against a different native
fixture baseline and verify no-op reapply; do not extend that evidence to
grouped PPSK mutations or to a hardware reload.

For each supported configuration field, compare `show running-config` from two independently captured native configurations (or two native-response fixtures) that differ in that field. Require the relevant EOS command diff, not a change in a comment or runtime counter. If native readback changes but the stanza does not, triage the native read, typed mapping, and renderer; record an unimplemented mapping separately from a demonstrated firmware limitation. This check complements, not replaces, export/copy round-trip testing.

For Aruba Instant, start with native running-config stanza boundaries and
translate the qualified fields into shared types. Keep the native filters
credential-free unless the operation explicitly needs keys. Cross-check
the typed names and bindings against independent native views; never use
an active BSS, datapath VLAN, or assigned port profile to invent a running
statement or claim effective membership. Test an independent native rename
through the EOS renderer and the definitions API.

Use the Instant AOS-8 CLI reference for native command semantics (not
Mobility Conductor documentation). Use `lanctl --debug 2 --debug-output
stderr` to verify the native operation sequence. Keep arbitrary CLI
arguments, filter bodies, command responses and private values out of the
trace; include only known command syntax and classified outcomes.

Budget native reads for a complete Aruba running-config display, not just
each getter. Parse one wired configuration projection instead of querying
operational system/NTP services, use bulk WLAN stanzas plus one network
table instead of per-SSID detail, and compare ordinary and private WLAN
projections directly. Share the identity check only within that display;
never reuse it for an apply, backup verification, or the next command.
Count commands in fixtures and compare the debug trace against a separate
connect/exit baseline to exclude startup qualification.

For the automatic Aruba ports pane, reuse the identity just verified during
that connect. Within an explicit ports pane, share one fresh identity check
between port status and management uplink. Do not retain it for subsequent
commands or substitute it for a reconnect or write guard. Assert native
command counts through the public shell fixture, including startup.

Use the shared `internal/readsnapshot` operation scope for cross-service
reads. Cache validated, immutable, non-secret projections, not responses.
Keep TTL opt-in by data group; exercise dependency invalidation, in-flight
invalidation, forced refresh, and bypass separately. Preserve live guards
and independent readback; don't trade correctness for a lower request count.
In CLI, one-shot API and JSONL, reserve `FW_Unsupported` (`fw_unsupported`)
for exact-operation stock firmware evidence and `Unavailable` (`unavailable`)
for missing Lancontrol implementations. Test both plus a failed probe
(`operation_failed`); a false capability flag does not identify the cause.
Roll a generic read capability through the complete driver registry, not a
representative subset. Include offline replays and both halves of mixed
devices. A replay that loads an immutable capture once need not add a second
cache; verify immutable projections and that refresh does not touch disk.
For indexed native pages, count requests by endpoint and safe selector in a
complete public view. Collapse repeat scans within that view, not distinct
items. Keep configured membership separate from active-link membership.

For `lanctl`, exercise one mixed-capability fixture through the shell or
one-shot command. Verify one authentication, capability-filtered help, and
one running document with hostname, VLAN, radio, and WLAN stanzas. Test the
same SSH URI with a `/BRIDGE` selector for wired and wireless API reads:
the selector scopes wired topology, not RF. Verify the emitted `switch-v1` and `wireless-v1` contracts separately.
Use method-first calls and specify `--schema` immediately after the path
for overlapping reads or immediately after `session` for JSONL. For a changing mixed backup, preview both domains and verify
refusal before either writer is called unless a joint native guard exists.

For `show running-config` selectors, compare against the full display on
the same fixture. Verify the selected stanza retains its settings, a nested
`section` match retains its parent, unrelated stanzas are omitted, and an
unsupported selector produces no output. Confirm a wired selector skips the
wireless reader and a sanitized WLAN selector never fetches credentials.
Keep display selectors out of copy, restore, and the typed APIs.

Check copy scope separately from single-operation writes. Include a matching comparison-only line, a mismatching line that prevents all writes, and a real mutation mixed with a matching line. Verify that any mixed apply rechecks the comparison under the native write lock, or refuses the file if the driver has no guarded batch.

For a mixed-capability AP, prove that an operational Ethernet reader does
not export interface configuration. Keep a sanitized display discoverable
without advertising backup or restore unless those specific paths are bound;
try copy against an existing local file and verify rejection leaves it intact.

For cached RF surveys, bracket the typed read with independent native reads.
Compare every channel identity and operating channel, but compare utilization
values only where both native reads agree. Do not interpret a cache read as
an active scan, or synthesize airtime counters from a utilization percentage.

For Ethernet telemetry on a bonded AP, use the qualified native interface ID
and media to attribute physical counter rows. A hardware address can be shared
by multiple jacks. Bracket moving counters with native reads and distinguish
fixture-tested error/discard values from actual traffic observed on hardware.

For wired visual parity on a bonded AP, use the vendor's physical jack
drawing and the native interface IDs. Mark a management uplink only if a
selected management path resolves to exactly one active physical member.
Do not infer a LAG from a redundancy bond, an untagged VLAN from a remote
LLDP PVID, or effective jack membership from an unenforced port profile.

Keep `show vlan` VLAN-centric across drivers: render `VLAN`, `Name`,
`Status`, and `Ports` through the shared EOS-style table. Preserve unknown
status, and route port-specific policy through `show interfaces switchport`
without displacing its common columns. Test the header and representative
rows through the public command, including both normal switches and any
profile with a different native data source.

Do not overlap full verification runs with other driver fixture suites. Apply locks are account-wide even when tests set a temporary `HOME`; shared fixture identities can otherwise produce unrelated `another apply is in progress` failures. If needed, serialize packages with `GOFLAGS=-p=1 task check` and retain the real locks.

For Catalyst-style wireless changes, exercise both the staged shell submode
and the generated configuration/backup grammar. Treat `radio policy dot11`
as a WLAN band selector and `channel`/`channel width` as AP-local radio
settings. Never render a fixed channel as a controller RF-profile allowed
channel. Test display and backup acceptance separately from write support;
do not imply that comparison-only PHY, country, or administrative state can
be changed by pasting the running stanza.

For an Aruba Instant RF read, correlate a filtered per-AP audit stanza
with the authenticated local AP and keep configured override policy
separate from ARM eligibility and observed RF. Omit manual or ambiguous
tuples until qualified. Before a disruptive override test, check native
association counts and an independent management/recovery path.

If one native WLAN profile appears in per-radio records, coalesce only
matching native IDs and configuration, not independently configured BSSes
sharing an SSID. Exercise export against a different band set, check one
typed operation includes every intended band, and verify idempotent reapply
and re-export. Label shared codec fixture coverage separately from hardware
qualification of the credential source and native writer.

When the operator explicitly confirms authorization for the exact bench AP
and intended lab changes, proceed within those limits after fresh baseline
and cleanup checks. Do not ask again for the same test if target, scope, and
risk have not changed. A continuation notice alone does not grant permission.

Keep backup restore gated independently of staged API support. A session
that can preview and commit one credential-preserving band edit does not
qualify merging a backup with credentials or different VLAN bindings. Test
both verification policies and reject stale or foreign preview baselines
before native staging.

Before treating a native WLAN key field as a backup source, compare it in
memory against a freshly generated key on a temporary secured profile. Repeat
the read without changing configuration. Never log either value. A changing
opaque value proves neither recoverability nor equality for a restore no-op;
leave protected export gated until a supported source is qualified.

If a vendor's privileged running view returns plaintext, first validate the
same native filter against the ordinary opaque view. Preserve native stanza
boundaries, cross-check every profile and its settings against the independent
loaded inventory, and reject drift without returning partial secrets. Do not
invent a numeric binding for a native Default VLAN to make a backup importable.
Keep the default credential display policy in the shared console, not in the
driver. Test protected default, explicit sanitized, and confirmed interactive
plaintext output. On live hardware verify counts and field shape only; never
print key or token values in test logs. Display support does not qualify copy.
For a native default policy, require table, detail and running-stanza
agreement, preserve it as an explicit comparison-only value, and recheck
it under the same lock as a changing merge. Validate the final public
binary as well as any lab overlay. Keep ordinary display on the sanitized
reader even when file copy is enabled.

When adding wired configuration reads to an AP with an already-qualified
wireless backup, exercise both display and copy before promotion. Keep
display-only wired settings out of the wireless backup and reject importing
that wired section before applying any wireless mutations. For NTP, compare
the explicit configured peer list, default peer behavior and selected
runtime peer separately; native peer configuration readback does not
qualify synchronization to the new peer.

For secured WLAN creation, verify the SSID, native profile and generated
ACL namespaces are all clear before staging. Keep the profile disabled
until security is staged, compare the exact pending delta privately, and
verify the running key with the profile and BSS after commit. Check that
a duplicate create refuses to adopt or rewrite the existing WLAN. Treat
one-shot, staged, and backup-driven creation as separate qualification.
On Aruba Instant, verify the ordered loaded access rules for each new WLAN,
not just that an ACL exists. A displayed deny can be an implicit fallback or
an installed rule. If native operations differ, read back the effective rule
order before proceeding; an active BSS does not prove forwarding.
For staged creation, hold the original plan rather than replacing it with
a fresh plan at commit. Test a competing create after preview and reject
it under the same write lock even when the preview ID is correct. Bind the
key and VLAN to that preview without placing the passphrase in a JSONL
reply or diagnostic.
For Instant Local MPSK, verify native config-mode side effects on a clean
reconnect as well as the exact pending commands. Entering `MPSK-local` can
leave an empty object even without a commit; reject an existing namespace
at preflight. Keep native private filters short enough for the stock parser
and match exact owned role names. A running key/role match and active BSS
do not establish client VLAN assignment or forwarding.
For a passphrase-only update, use independent loaded-state comparison in
memory, never equality of opaque native displays. Hold the old key and
intended key in the private preview. Prove that a competing key update
invalidates a correct preview ID, and exercise same-key no-op and reversal
without disclosing either key in replies or artifacts used as evidence.
For backup-driven creation, delete only the temporary WLAN after export and
independently confirm profile, BSS and ACL absence before preview. A valid
plan must retain the file's comparison-only snapshot through commit, not
reuse a session preview. Verify original key/VLAN, unchanged saved and
unrelated state, no-op reapply, and byte-identical re-export.

Use `terminal` for focused fixture tests and exact emitted help, followed by `task check` from the module root; use `task build` when handing over binaries. Test machine examples against fixture subprocesses, including a rejected request followed by a clean exit. Update the support matrices, capability bindings and open `TODO.md` gaps together. Report exact profile and operation, what actually transitioned, how it was read back, and separate blockers from remaining hardening. Do not conflate local tests, worktree edits, deployed behavior, and released code.
