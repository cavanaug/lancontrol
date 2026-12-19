# Standard SNMP VLAN Read Coverage Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Expose qualified static VLAN names and per-port PVID through Q-BRIDGE-MIB.

**Architecture:** Extend the existing immutable MIB view. Use the static VLAN
sample for names and a separate demand-driven port VLAN sample for PVID.
Resolve PVID instances through the existing bridge-port mapping.

**Tech Stack:** Go, Q-BRIDGE-MIB (RFC 4363), existing switchclient and SNMP adapter.

**Spec:** `docs/snmpd.md`, MIB coverage roadmap and standard SET qualification.

## Global Constraints

- Standard OIDs only; this is read coverage and does not enable SET.
- One backend owner per target; no polling without an authorized request.
- Omit ambiguous or unreported values. Preserve physical ifIndex assignments.
- Do not infer effective membership from static configuration. PoE is deferred.
- Default tests do not contact real hardware.

### Static VLAN names

- [ ] Extend `internal/snmpadapter/topology_test.go` to expect
  `.1.3.6.1.2.1.17.7.1.4.3.1.1.100 = "Test VLAN"` from a named static row.
  Run `go test ./internal/snmpadapter -run TestVLANStaticPortList`.
- [ ] In `internal/snmpadapter/topology.go`, declare `dot1qVlanStaticName`
  in `VLANGroup` and project nonempty valid UTF-8 names of at most 32 bytes
  for uniquely identified static VLANs. Keep the existing bitmap validation.
- [ ] Repeat the targeted test and verify a static name GET through the
  normal worker and view lookup.

### PVID

- [ ] In `internal/snmpadapter/target_test.go`, request
  `.1.3.6.1.2.1.17.7.1.4.5.1.1.3` against a fake device that reports PVID
  100 for bridge port 3 (ifIndex 9). Expect `Gauge32(100)` without a static VLAN poll.
- [ ] Add a narrow `Client.PortVLANs(context.Context) ([]switches.PortVLAN, error)`
  read in `internal/switchclient/layer2.go`. Add `PVIDGroup` to the view and
  worker in `internal/snmpadapter/mib.go` and `target.go`. In `topology.go`,
  project valid VLAN IDs by bridge port; omit duplicate port records.
- [ ] Verify cold demand, known unsupported reads, and old view invalidation
  under port remapping. Run adapter, daemon and switchclient tests, then
  `task check`. Document current coverage in `docs/snmpd.md`.
