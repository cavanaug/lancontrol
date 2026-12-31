# Global force for switch configuration

`lanctl` accepts one explicit force option for all supported switch
mutations. An operator can override a protection that the tool imposes even
when the requested change may disrupt forwarding or switch management.

## Operator contract

- Use the connected shell for forced staged edits; the typed API accepts
  `--force` for qualified VLAN and interface mutations.
- In the shell, `commit --dry-run --force` previews a forced change, and
  `commit --force` applies it. Force is specific to the command; an earlier
  preview never authorizes a later commit.
- API mutations put `force: true` at the top level, beside `resource` and
  `action`. Accept the existing `interface.force` spelling as an alias for
  interface mutations; reject requests that specify both spellings.
- Dry-run performs no writes and reports the policy checks being overridden.
  Apply reports overrides as well, including when its result is uncertain.
  Console output is human-readable; API advisories are structured in the
  existing `warnings` array.
- When a forced change can cut off management access, preview and apply
  say that recovery may require physical access, a local console, or a
  factory reset. This is an advisory; the explicit force option is the
  acknowledgement and there is no additional prompt.

## What the driver does

A forced mutation bypasses tool-imposed restrictions such as a protected
management port or VLAN, configured or active LAG membership, a live link,
a VLAN/PVID dependency, and requirements for a quiescent topology or
disabled services. The same rule applies to all resources and drivers. A
check that mixes a policy decision with a technical precondition must be
split. For example, knowing that a port belongs to a LAG is a policy input;
an incomplete native port table may prevent identifying the row to write.

For a stale shell draft, force keeps the operator's explicit intent and
builds the native write against fresh running state inside the existing
apply lock. An explicit membership replacement remains a replacement. An
omitted field keeps the fresh value. A native form or topology that drifts
during submission must be re-read and replanned before the first write; a
later failure after any write attempt is reported as `apply_uncertain`.

Force still requires a matched, authenticated device, valid typed input,
and a supported native operation. It must not invent a target row, create
missing native prerequisites implicitly, send an unverified full-row form,
or waive readback. A device rejection or an unavailable readback does not
become success. `--verified-only` still controls which profiles and
operations are available. Loss of management access after a write attempt
is an uncertain apply; the tool does not automatically retry, roll back, or
reset the switch.

## Implementation and verification

1. Carry force and per-request advisories through the common mutation
   dispatch. Both staged and direct entry points must use the same path;
   the legacy description flag cannot remain a second implementation. Update
   the API schema and completion along with the parsers.
2. Audit protection, baseline, and recheck paths in TRENDnet REST, RPC, and
   EdgeSmart; NETGEAR web families; SODOLA/HRUI; and the TP-Link families,
   including JetStream fixture replay. Include topology, link aggregation,
   mirroring, PoE, loop prevention, multicast, DHCP, and other writable
   resources. Do not infer that every `ErrConflict` is a policy check:
   the same error also covers identity changes, locking, incomplete native
   state, and drift during an apply.
3. Test refused unforced writes, forced previews that report the corresponding
   policy overrides, and native writes that still verify the intended and
   affected state. Cover rebasing an existing draft, no-op requests,
   multi-step `apply_uncertain`, and unsupported operations. Exercise all
   three entry points with fixtures and run `task check`.
