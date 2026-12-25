---
name: switchctl-qualification
description: Use when qualifying switchctl or wifictl driver behavior.
version: 0.1.0
author: cavanaug, Hermes Agent
license: MIT
platforms: [linux, macos, windows]
metadata:
  hermes:
    tags: [Lancontrol, Switchctl, Wifictl, Driver-Qualification]
    related_skills: [automation-interface-review]
---

# Qualify Lancontrol behavior

## When to Use

Use in the switchctl/lancontrol checkout for a driver feature, a support claim, an EOS config translation, or a regression affecting the command or API. This is a repository-specific workflow, not authorization to operate lab hardware. For a new model or web UI, start with `switchctl-web-onboarding`. Read `AGENTS.md`; for existing automation use `automation-interface-review` and the executable's live contract. When intentionally resuming a prior OpenCode handoff, consult the local `handoffs/switchctl/` under the active Hermes home for the indexed review and next steps. Do not load or copy the transcript into project rules; recheck the current checkout first.

## Procedure

1. **Name the acceptance boundary.** Check branch/worktree and which executable is being queried; `+dev` does not identify a unique build. Read `docs/driver-development.md`, the appropriate support matrix, and `TODO.md`. Enumerate the registered families, reachable profiles, and affected operations instead of stopping after the first device passes. For an intentional subset, record exclusions and leave broader work open. A review pasted into chat is not by itself an edit or rollout request.
2. **Find the native source of truth.** Read exact identity, stock firmware or vendor UI evidence, nearby readers/writers, and profile bindings. Check the appropriate alternate stock view before marking absence (physical status vs configuration for negotiated speed; physical interface tables vs trunking for LAG descriptions). Do not infer support from a menu label, a sibling model, the presence of a module, or an authenticated but incomplete response. Keep separate columns for native read/write, fixture apply and readback, live configuration, attestation, measured behavior, and persistence. Mark `FW_Unsupported` only for exact-profile evidence. An emulator proves the specific behavior observed, not all device functions. Do not write to public demos.
3. **Pick the public semantics before the payload.** For EOS, verify spelling, mode, units, clear/disable semantics, and side effects; read `docs/eos-variances.md` and ask for review of a new deviation using a concrete input/output example. Exercise the same operation through shell, one-shot and config copy where offered, and use a typed v1 API for automation. Compare direct read, snapshot, advertised capabilities and actual dispatch, including `--verified-only`. A useful error differentiates unimplemented, unknown, and unsupported, and tells the operator what can be read safely next. Preserve unknown vs false, observed empty vs omitted, and configured vs operational facts. For visual changes, render known and generic chassis, narrow and wide viewports, and color and plain output; compare with `docs/front-panel.md`, preserving physical IDs and not using a display fallback to infer typed state.
4. **Prove a transition, not a round-trip no-op.** For EOS copy, export from the intended state; parse and preview against a different exact-profile fixture baseline; assert preview sent zero writes and describes the full final state. Apply via the native writer, read intended and affected values independently, compare unrelated state, then apply again and assert zero writes. Test unmatched comparison-only statements, stale baseline, a protected edit, and ambiguous VLAN configuration; reject before sending writes. Match behavior across clear/enable directions. An accepted request, no-op on an already configured switch, or correct renderer string does not prove application. After an attempted write without verification, report uncertainty and reread; never retry blindly.
5. **Separate operation outcomes.** Management IPv4 needs same-device verification after address changes and DHCP rediscovery under a recovery plan. NTP peer edits are not activation, and activation is not synchronization. Mirroring disable is not clear, a reused cable result slot is not a fresh test, and syslog configuration is not delivery. Save, independently read next-boot state, fresh reboot, and controlled power-loss work are distinct qualification steps; do not perform them merely to test help or copy. For SNMP, compare exact object/instance and units across typed reads, native SNMP where available, and projected results; report inconsistencies and unanswered requests rather than assuming native SNMP is right. Any lab test needs present authorization and a recovery path.

## Verification

For each supported configuration field, compare `show running-config` from two independently captured native configurations (or two native-response fixtures) that differ in that field. Require the relevant EOS command diff, not a change in a comment or runtime counter. If native readback changes but the stanza does not, triage the native read, typed mapping, and renderer; record an unimplemented mapping separately from a demonstrated firmware limitation. This check complements, not replaces, export/copy round-trip testing.

Check copy scope separately from single-operation writes. Include a matching comparison-only line, a mismatching line that prevents all writes, and a real mutation mixed with a matching line. Verify that any mixed apply rechecks the comparison under the native write lock, or refuses the file if the driver has no guarded batch.

Do not overlap full verification runs with other driver fixture suites. Apply locks are account-wide even when tests set a temporary `HOME`; shared fixture identities can otherwise produce unrelated `another apply is in progress` failures. If needed, serialize packages with `GOFLAGS=-p=1 task check` and retain the real locks.

Use `terminal` for focused fixture tests and exact emitted help, followed by `task check` from the module root; use `task build` when handing over binaries. Test machine examples against fixture subprocesses, including a rejected request followed by a clean exit. Update the support matrices, capability bindings and open `TODO.md` gaps together. Report exact profile and operation, what actually transitioned, how it was read back, and separate blockers from remaining hardening. Do not conflate local tests, worktree edits, deployed behavior, and released code.
