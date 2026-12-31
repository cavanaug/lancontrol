# Automation API Session Implementation Plan

> **For agentic workers:** Use `subagent-driven-development` or `executing-plans` to implement this plan task by task. Steps use checkboxes for tracking.

**Goal:** Implement a common `lanctl api session` workflow across the
switch and wireless v1 contracts so one local process can stage, optionally preview, and commit
multiple resource changes on one device.

**Architecture:** Share the framing and draft lifecycle; keep route
parsing, typed intents, and native planning in the respective device-class
layers. First prove the full workflow on the local JetStream replay, then
qualify switch and AP native paths against fixtures before advertising
support per profile.

**Tech stack:** Go, newline-delimited JSON over stdin/stdout, existing OpenAPI
3.1 export, Go tests and local protocol fixtures.

**Spec:** `docs/superpowers/specs/2026-12-19-api-session-design.md`

## Global constraints

- One target per process; no listener or persisted session store. Preserve
  the one-shot method/path API and the existing target/credential parsing.
  Preserve the older wireless one-shot forms as well; share the new
  session wire protocol across both contracts.
- Validate at most 128 KiB per line and 64 KiB per request body. Retain at
  most 100 staged steps and 1 MiB of accepted mutation data.
- Preview is optional. Commit always preflights; success clears the draft
  and keeps the session open. Explicit `exit` acknowledges and closes;
  EOF discards an uncommitted draft without a response.
- No native writes on stage, preview, preflight rejection, or exit.
  Stop on a failed step and never automatically retry or roll back after
  an attempted write. Report per-step running and persistence evidence.
- Keep draft exclusions and protection checks. Fixture tests exercise
  writes; live writes, save, and reboot require separate authorization.
  Keep profile coverage open until each driver is qualified or has
  a verified, documented `FW_Unsupported` limitation.

## 1. Prove ordered planning and execution in the offline replay

**Files:** `internal/changeset/changeset.go`, `internal/switches/switch.go`,
`internal/drivers/switching/tplinkjetstream/replay.go`,
`internal/drivers/switching/tplinkjetstream/replay_test.go`,
`internal/drivers/switching/tplinkjetstream/fixture.go`.

Define a driver service with opaque, in-process preview state. The preview
snapshot stays with its driver and is never accepted from JSON:

```go
type Operation[T any] struct {
    Step     int
    Mutation T
    Force    bool
}

type Service[T any] interface {
    PreviewChangeSet(context.Context, []Operation[T]) (Preview, error)
    CommitChangeSet(context.Context, []Operation[T], *Preview) (Result, error)
}
```

`Preview` holds the ordered typed step values, per-step
warnings, and a driver-owned baseline (excluded from JSON).
`Result` holds the ordered step number, outcome, before/after
state when verified, and `persistence` for each attempted step. Include a
write-attempt indicator for the CLI to decide whether subsequent writes
must be blocked, including when the driver returns a result and an error.
Use the persistence enums from the spec. Local replay cannot establish
firmware persistence and reports `unknown` / `unverified`.

- [ ] Add `TestReplayChangeSetUsesProjectedState` using `sg2008(t)`.
  Create VLAN 42 with `1/0/7` untagged, then set that port's PVID to 42.
  Assert preview performs zero sends. Assert commit performs the VLAN
  insert followed by the port VLAN write and verifies both.
- [ ] Add `TestReplayChangeSetStopsAfterUncertainStep`. Set `failAt: 2`
  on `replayFixture`, add a third operation, and assert two sends with
  statuses `verified`, `uncertain`, `not_attempted`. Check that VLAN 42
  remains in the simulated store. Also cover acknowledgement without
  readback and a stale baseline before any send.
- [ ] Run `go test -mod=readonly ./internal/drivers/switching/tplinkjetstream -run '^TestReplayChangeSet'`.
  Confirm the tests fail until the driver service is available.
- [ ] Extract the existing mutation-to-steps dispatch so one-shot writes
  and change sets share `planVLAN` and `planInterface`. For each operation
  in order, use the previous operation's last `replayStep.want` as its
  input `snapshotState`. Keep all planning under `replayMutator.mu`, and
  send only after every operation has been prepared and any preview
  baseline still matches. Reuse `sameSnapshotState` and the native-step
  readback loop without recursively calling the lock-taking `Mutate`.
- [ ] Bind the service only in `OpenFixture`. Verify the new tests and
  existing one-shot tests with
  `go test -race -mod=readonly ./internal/drivers/switching/tplinkjetstream`.

## 2. Add the process session and its wire contract

**Files:** `internal/switchcli/api_session.go`,
`internal/switchcli/api_session_test.go`, `internal/switchcli/api.go`,
`internal/apisession/session.go`, `internal/apisession/session_test.go`,
`internal/switchclient/client.go`, `internal/switchcli/api_openapi.go`,
`schemas/switch/v1/openapi-base.json`, `scripts/check-api-schemas.py`,
`docs/automation.md`.

`runAPISession(ctx, args, in, out)` owns one `switchclient.Client` and uses
`internal/apisession` for framing, step numbering, and preview/commit/exit
state. Keep that package independent of switch and wireless resource
types: the adapters validate stage bodies and pass typed operations to
their device-class backend.
Add client methods with the signatures in `changeset.Service` to dispatch
to the connection after exact profile and capability checks. A nil
service rejects before any mutation, and `WriteCapabilityError` is
preserved. Do not route a batch through a loop of `Client.Apply` calls.

- [ ] Add a subprocess or `runAPI` test using the checked-in
  `jetstream-fixture` target and the following records. Read one response
  per line and require an acknowledgement for `exit`:

  ```jsonl
  {"op":"stage","method":"post","path":"/vlans","body":{"vlan_id":42,"name":"guest","untagged_ports":["1/0/7"]}}
  {"op":"stage","method":"patch","path":"/interfaces/1%2F0%2F7","body":{"pvid":42}}
  {"op":"commit"}
  {"op":"stage","method":"patch","path":"/vlans/42","body":{"name":"guests"}}
  {"op":"commit"}
  {"op":"exit"}
  ```

  Assert both commits verify, the second sees the first commit's result,
  and no preview is required. Add cases for EOF, accepted `unstage`,
  rejected requests leaving the draft unchanged, step and byte
  limits, malformed framing, stale or invalidated preview IDs, no-op
  commit, and attempted failure blocking later writes but allowing
  `exit`. Assert each response has exactly one of `data` or `error`;
  preserve step results in the session error details.
- [ ] Run `go test -mod=readonly ./internal/switchcli -run '^TestAPISession'`
  before wiring the dispatch and confirm it fails as expected.
- [ ] Dispatch `api session` alongside `api openapi`. Share the target
  flags, username/password environment fallbacks, and one-shot body
  decoding and validation. Stage only mutation routes; use `findAPIRoute`
  for method/path decoding and the existing typed intent parser for the
  body. Validate per-step `force` using its current capability rules.
  Driver qualification and live checks happen at preview or commit.
- [ ] Decode one bounded record at a time. Keep monotonic step and preview
  IDs for the process lifetime. An accepted draft edit invalidates the
  preview. Pass a nil baseline for a bare commit; pass the current
  session-owned baseline only when the supplied ID matches. Clear the
  draft on success, retain it on a pre-write error, and transition to
  exit-only after an attempted write that failed. Flush one reply before
  reading the next request; neither malformed input nor EOF commits.
- [ ] Describe `api session` and its message schemas under
  `x-lanctl-transport.session`, with references to the existing route
  and body schemas. Keep the existing `paths` unchanged. Add contract
  checks for representative request, result, and error envelopes; include
  the optional preview ID and persistence enums. Update API help and
  `docs/automation.md` to show how to run the sequence against replay.
- [ ] Run `go test -race -mod=readonly ./internal/switchcli ./internal/switchclient`
  and `task check`.

## 3. Qualify native change sets by profile

The offline path proves the protocol, not a switch's native write
semantics. Keep the network session service unbound for a profile until
its fixtures pass the grouped preflight, lock, and readback tests.

- [ ] Start with GS324T in `internal/drivers/switching/netgearhtml/write.go`,
  `vlan_write.go`, `membership.go`, and `interface_write.go`, using the
  existing stateful fixture in `internal/switchclient/gs324t_test.go`.
  Reuse `writeIdentity` and `lockWrite` at the change-set boundary.
  Separate state-based planning from sending for the qualified VLAN and
  interface paths so the second step can see the first step's projected
  result without accessing the network for a write. Preserve the existing
  checks for LAG, management, and PVID dependencies. Do not acquire
  `lockWrite` again inside the grouped path.
- [ ] Qualify TEG-3284WS in `internal/drivers/switching/trendnetrpc/write.go`
  and the adapter in `internal/drivers/switching/trendnet.go`. Reuse
  `withWriteSession` so one lock and authenticated RPC session span the
  group. Preserve expected-state checks and per-operation `force`. In
  both initial families, inject a blocked concurrent one-shot writer,
  wrong authenticated identity, external drift between steps, and late
  readback failure. Assert send counts and the final success, rejected,
  partial, and uncertain outcomes.
- [ ] Extend the same typed service and fixture gates to every remaining
  registry family: HRUI, TP-Link Easy Smart, TP-Link Easy Managed,
  NETGEAR JSON, TRENDnet REST, TRENDnet EdgeSmart, and OpenWrt DSA. For
  any driver without currently qualified VLAN/PVID writes, record the
  missing native evidence and qualify those mutations before binding the
  session service. Keep `jetstream-fixture` off network dispatch. Reuse
  `internal/changeset/projected.go` for drivers whose existing native
  planners and executors use a common projected state.
- [ ] Record save mode by exact profile and operation in
  `docs/supported-devices.md`. Test automatic, separate, and unknown
  modes, including an earlier write followed by failure on a later step.
  Leave unqualified combinations open.
- [ ] Run `task check` after each family and before considering the
  switch-driver coverage complete. Keep individual fixture
  qualifications separate from authorized hardware testing.

## 4. Expose sessions on the wireless contract

**Files:** `internal/wificli/api.go`, `internal/wificli/api_session.go`,
`internal/wificli/api_session_test.go`, `internal/wireless/model.go`,
`internal/drivers/wireless/openwrt/mutate.go`,
`internal/drivers/wireless/openwrt/radio_mutation.go`,
`internal/drivers/wireless/openwrt/mutations_test.go`,
`schemas/wireless/v1/openapi.json`, `schemas/wireless/v1/embed.go`,
`docs/wireless/api-v1.md`, `scripts/check-api-schemas.py`.

- [ ] Run the same framing and lifecycle fixtures in both CLI adapters.
  Add wireless cases for SSID path encoding, radio and WLAN validation,
  read-only Omada replay, and credential redaction in successful,
  rejected, and uncertain responses. Seed a distinct fake passphrase
  through stdin and assert it appears nowhere in stdout or stderr.
  Run `go test -mod=readonly ./internal/wificli -run '^TestAPISession'`
  before wiring the new dispatch.
- [ ] Connect the shared session implementation to `CLI.Connect` and
  typed `wireless.Mutation`. Map `POST /wlans` to `CreateWLAN`;
  `PATCH /wlans/{ssid}` and `DELETE /wlans/{ssid}` to `UpdateWLAN`
  and `DeleteWLAN`; `PATCH /wlans/{ssid}/credentials` to `RotateWLAN`;
  and `PATCH /radios/{id}` to `UpdateRadio`. Reject body identifiers that
  could override the route, and pass credentials only in the in-memory
  typed intent. Reuse wireless capability checks, not switch flags.
- [ ] Add a wireless change-set backend for qualified OpenWrt profiles.
  Build projected WLAN/radio state with the existing native planners and
  run the sequence under the existing device-side transaction
  coordination with locked baseline checks. Do not reenter `Mutate` or
  its nested native transaction while holding that lock. Use existing
  persisted-configuration and runtime readback to qualify the two
  outcome fields separately. Reject unsupported combinations before
  writing. Keep replay and unqualified profiles out of native commit.
- [ ] Add `lanctl api openapi --schema wireless-v1` as a self-contained offline export with the
  same session transport extension, resolving the checked-in schema's
  relative references to local components in the emitted document.
  Export only the method-first one-shot interface. Document the same
  session request and response shapes in both guides, with
  device-class-specific resource examples.
- [ ] Run the wireless driver fixtures and `task check`. Verify that both
  contract exports describe session schemas offline and that both adapters
  emit the expected lifecycle envelopes without breaking one-shot requests.
