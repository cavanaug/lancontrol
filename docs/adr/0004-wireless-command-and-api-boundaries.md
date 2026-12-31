# ADR 0004: Device domains and the operator command

- Status: Updated for the unified [operator command](../lanctl.md).
- Original decision: 2026-12-16.

## Context

The project started with switch management. Adding single-AP
management introduced a distinct wireless resource model and native
qualification requirements. A device endpoint can offer both domains;
it is not itself a device-type selector.

## Decision

Use `cmd/lanctl` as the operator and automation entry point, with
`cmd/lanctl-snmpd` for the independent read-only monitoring service.
`task build` builds both. A connection binds the commands its services
qualify; on a mixed device the shell can reuse one authenticated
connection. The same terminal editing, history, and one-shot interface
serve both domains.

Keep `switch-v1` and `wireless-v1` wire contracts independent. Invoke
operations by method and path and resolve overlap explicitly by schema.
The schema selects a contract, not a transport or device type. A JSON
Lines session uses one schema and one management target. There is no
HTTP listener or raw native-command passthrough. See the
[switch API](../automation.md) and [wireless API](../wireless/api-v1.md).

Use EOS conventions for wired configuration and Catalyst WLAN and
security conventions for wireless configuration. Keep channel width and
transmit power AP-local and separate from the WLAN band policy. Neither
CLI grammar changes the typed mutation contract. Copy is a guarded merge,
not an implicit startup save or cross-domain transaction. A WLAN VLAN
binding is not an instruction to configure a switch port or bridge.

Group families under `internal/drivers/switching/` and
`internal/drivers/wireless/`; share connection code below qualification
in `internal/transport/`. The wired OpenWrt adapter still proves DSA
topology; a wireless connection can qualify without a usable DSA bridge.
Keep the switch automation client internal and expose typed operations
through the subprocess contract.

Use exact SSID addressing in the wireless API. Report conflicting native
observations across bands instead of choosing an instance, and keep
active scans separate from cached observations. An omitted credential
array on update preserves credentials; a supplied array replaces them.
An unreadable credential is unknown. Protected configuration-derived
WLAN IDs use a client-local registry of keyed fingerprints; sanitized
output neither reads keys nor computes those IDs.

## Consequences

Build or install from the two `cmd/` packages, not from the module root.
Automation clients use `lanctl api openapi` to discover the contracts and
check target capabilities before previewing a write. Domain-specific
schemas, profile gates, and independent native readback remain necessary
when both kinds of service are exposed on the same endpoint.
