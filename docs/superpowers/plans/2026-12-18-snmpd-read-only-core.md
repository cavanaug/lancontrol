# SNMP read-only core implementation plan

**Goal:** Build and exercise the read-only `switchctl-snmpd` backend with two
independent fixture devices.

**Architecture:** One worker owns each switch session. Workers publish
immutable, numerically ordered MIB snapshots. A request captures one snapshot
and evaluates freshness once, without making a switch call.

**Spec:** `docs/superpowers/specs/2026-12-18-snmpd-read-only-design.md`

- [x] **Durable indices** — `internal/snmpadapter/indices.go`: maintain one
  versioned reservation file per target, save before publishing, and reject
  invalid state. Verify restart, removal, reordering, independent targets,
  and corrupted state with `go test ./internal/snmpadapter -run TestIndices`.
- [x] **MIB view** — `internal/snmpadapter/mib.go`: build the system and
  physical-interface objects from typed reads, capture agent uptime per
  request, and implement exact and numeric successor lookup. Verify exception
  distinction, speed saturation, omitted unknowns, and walk termination with
  `go test ./internal/snmpadapter -run TestMIB`.
- [x] **Demand-driven refresh** — `internal/snmpadapter/target.go`: use
  `switchclient.Connect`, `InterfaceStatus`, and `SystemInfo`; serialize
  calls, coalesce demand, rate-limit refreshes, reconnect with bounded backoff,
  and publish source ages and errors. Verify idle targets send no traffic,
  snapshot consistency, expiry, and isolation from a stalled target with
  `go test -race ./internal/snmpadapter`.
- [x] **Repository verification** — run `task check`. Keep the UDP listener,
  wire interoperability, and production SNMPv3 qualification in the next
  milestone.
