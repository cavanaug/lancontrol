# wifictl Implementation Plan

> **For agentic workers:** Use `executing-plans` for inline implementation or `subagent-driven-development` if delegation is selected. Complete and verify each milestone independently.

**Goal:** Add a standalone `wifictl` executable for single-AP management and RF observations while preserving the existing switch CLI, API, and distribution.

**Architecture:** Keep both binaries in the existing Go module, with primary entry points in `cmd/switchctl` and `cmd/wifictl`. Retain the module-root switch launcher for compatibility. Put wireless policy and adapters in `internal/wireless`; share transport code only where both tools actually use it. Each executable owns its JSON contract.

**Tech stack:** Go 1.26, existing Go tests and offline HTTP/SSH fixtures, the existing OpenWrt SSH transport and web management helpers, and the existing GitHub Actions release pipeline.

**Spec:** `~/wifictl-implementation-handoff.md`. The API spellings and new paths below are implementation proposals; the handoff's settled product boundaries govern them.

**Repository:** **switchctl** — https://github.com/cavanaug/switchctl

**Follow-up decision:** The root launcher and public Go client described
in this plan were removed. Use the `cmd/` entry points or the tasks in
[`Taskfile.yml`](../../../Taskfile.yml), and integrate through the JSON
subprocess APIs. See [ADR 0004](../../adr/0004-wifictl-command-and-api-boundaries.md).

## Constraints

- Keep the hosted repository, module path, root build, vendor-neutral `switches` Go API, CLI/API v1 contracts, and current switch archive names and contents. Add the wireless executable without requiring users to install both.
- One physical management endpoint per invocation. Use direct local AP management. Terraform/OpenTofu and Ansible invoke the JSON CLI as a subprocess.
- Start with OpenWrt, then qualify standalone Omada. Leave controllers, cloud/adoption, UniFi, multi-device orchestration, and RF optimization out of v1.
- Keep wired configuration outside the wireless resource model. Verify existing VLAN/bridge prerequisites; leave them alone when missing. Scope changes to the selected wireless resource and preserve unowned settings.
- Use fixture-based tests in CI. Gate live writes, reloads, scans that may disrupt clients, and reboot tests on a dedicated authorized lab target.
- Keep both management credentials and WLAN passphrases out of command-line arguments, ordinary responses, errors, and logs. Do not persist secret digests to infer remote state. Verify host keys and certificates by default.

## Checkout assessment

| Area | What exists at `v0.3.3` (`72cc6ba`) | Plan consequence |
| --- | --- | --- |
| Entry points | `main.go`, `command.go`, `configure.go`, and `api.go` are in the root `main` package. There is no `cmd/` tree or task runner. | Build the commands from `cmd/switchctl` and `cmd/wifictl`. Keep `go build .` working through the compatibility launcher. |
| API and public packages | `docs/automation.md` documents the CLI API; `switches/` and `trendnet/` were public Go paths. There are no checked-in Terraform/Ansible adapters or JSON schema directories. | Preserve `switches/`. Move the TRENDnet RPC implementation under switch drivers and let the separate native Terraform provider own its pinned copy. Put wireless schemas in `schemas/wifictl/`; add integration prototypes after the contract stabilizes. |
| OpenWrt | `internal/openwrt/ssh.go` combines SSH target handling, session/framing, board identity, and DSA qualification. The switch connector requires a usable DSA inventory. | Reuse the host-key-verified SSH session below DSA qualification. Wireless discovery must also work on an AP without a switch or a DSA bridge. |
| Web | `internal/webmgmt/http.go` owns web transport policy. `internal/drivers/registry.go` dispatches switch profiles. | Reuse the web transport policy for standalone Omada; keep its identity and login dispatch in wireless code. |
| Distribution | `.github/workflows/ci.yml` builds Linux amd64, Linux arm64, and macOS arm64. `scripts/package-binary.sh` places `switchctl`, license, notices, and checksums in a flat archive. Tagged runs prepare a draft release. | Keep existing switch assets and release tag behavior. Add named wireless assets after hardware qualification. |

Baseline verified while preparing this plan: the full race suite and `go vet` passed. The root executable reported `v0.3.3+dev`; `--help` worked and the SG2008 fixture returned API v1 with three VLANs and eight interfaces. A root `go install .` produced `switchctl`, and the Linux amd64 package contained `switchctl`, `LICENSE`, `THIRD-PARTY-NOTICES.txt`, and `SHA256SUMS`, with all checksums passing.

## Milestone 1 — Lock compatibility and build two binaries

**Files:** Add `switchctl_compat_test.go` and `testdata/switchctl-v0.3.3/` for subprocess contract data. Add `cmd/wifictl/main.go`, `cmd/wifictl/main_test.go`, and `docs/wifictl/README.md`. Extend `.github/workflows/ci.yml` with an independent wireless build smoke check.

- [ ] Capture normalized `api device`, `api snapshot`, and a rejected request from the `v0.3.3` binary using the SG2008 replay under `internal/drivers/switching/tplinkjetstream/testdata/`. Assert one JSON document, the expected exit status and public shape, and unchanged normalized snapshot data. Use existing `internal/switchcli/api_test.go` assertions for feature behavior rather than duplicating them.
- [ ] Check the legacy entry point and packaging: `go build .`, `go install .` from the module root with an isolated `GOBIN`, `--help`, `--version`, and the two-argument `scripts/package-binary.sh` invocation. Compare archive member names and verify its internal checksums. Preserve tagged `vX.Y.Z` and local `vX.Y.Z+dev` output.
- [ ] Add a minimal `cmd/wifictl` that supports `--help` and `--version` without contacting a device. Any other invocation exits with an error. Keep it independent from the switch shell and its interactive dependencies.
- [ ] Build both entry points on the current three CI runners. Run each help/version smoke test, the compatibility test, `go vet -mod=readonly ./...`, and `go test -race -count=1 -mod=readonly ./...`.

**Gate:** An independently runnable wireless executable exists. The existing switch command, source install path, API, and archive layout still pass the baseline. The scaffold is not yet a release asset.

## Milestone 2 — Freeze a provisional wireless API with a fake adapter

**Files:** Add `internal/wireless/model.go`, `validate.go`, `service.go`, and corresponding tests. Add `internal/wireless/api/run.go` and `run_test.go`; wire `cmd/wifictl/main.go` to it. Add `schemas/wifictl/v1/` and `docs/wifictl/api-v1.md`.

**Interfaces and wire contract to review here:**

- Expose separate provider interfaces for WLANs, radios, and RF observations, with capability checks before an operation calls a driver. The service owns validation and reconciliation; drivers own translation, native concurrency checks, and verification.
- Use `wifictl api {device|capabilities|wlans|radios|clients|neighbors|survey|scan} --host HOST` for typed operations. `neighbors` and `survey` read cached observations; only explicit `scan` may initiate an active scan. Accept one endpoint through `--host` and no host in the request body.
- Use `wifictl api --host HOST --dry-run < request.json` for preview and require `--apply` for a mutation. Proposed operations: `wlan.create`, `wlan.update`, `wlan.delete`, `radio.update`, and explicit `wlan.rotate-credentials` for write-only backends. An example preview payload:

  ```json
  {
    "api_version": 1,
    "operation": "wlan.create",
    "wlan": {
      "ssid": "Devices",
      "security": "wpa2-personal",
      "bands": ["2.4ghz", "5ghz"],
      "vlan": 20,
      "credentials": [
        {"passphrase": "fixture-passphrase-one"},
        {"passphrase": "fixture-passphrase-two", "vlan": 30}
      ]
    }
  }
  ```

- Use one JSON response with `api_version: 1` and either `data` or `error`; success exits `0`, command errors exit `1`, and error consumers branch on `error.code`. Proposed codes: `invalid_request`, `unsupported`, `not_found`, `conflict`, `authentication_failed`, `unavailable`, and `apply_uncertain`. `data` for mutations carries `changed`, `applied`, verification status, and a sanitized diff. A partial/uncertain error carries only sanitized completed and uncertain resource steps.
- Use exact case-sensitive SSID bytes as the per-device WLAN selector, with a set of target bands. Keep the current selector separate from the desired resource on updates; adding bands changes the selected WLAN rather than creating a second one. Duplicate instances on one band or inconsistent per-band security/VLAN configuration are conflicts. V1 treats rename as explicit create/delete, not an implicit disruptive update. Use stable device-local radio IDs independent of band.

**Implementation and test order:**

- [ ] Add request/response examples and fake subprocess cases for strict decoding: unknown operation/version/field, multiple documents, oversized input, a second host, missing `--host`, both mutation flags, and malformed input. Assert invalid requests are rejected before the connector runs. Assert stdout is one JSON document and that a sentinel passphrase is absent from stdout, stderr, and error/diff bodies.
- [ ] Add desired/observed model tests. Enforce SSID length of 1–32 bytes, unique known bands, one or more credentials on create, and exact `wpa2-personal`, `wpa3-personal`, or `wpa2-wpa3-personal` modes. Multiple credentials imply WPA2-only PPSK. Reject WPA2 and transition mode on 6 GHz, duplicate passphrases, and effective VLANs outside `1..4094`; each credential uses its explicit VLAN or inherits the WLAN VLAN. Test same-VLAN PPSKs and per-credential overrides independently.
- [ ] In a WLAN update, omission of `credentials` preserves existing credentials; a supplied nonempty array replaces all credentials. Reject an empty array and fail when a change would require rewriting an unreadable credential implicitly. For a write-only adapter, allow an explicit rotation only when it has been qualified; return observable verification separately from credential verification. Never claim a no-op or verified secret based on a redacted device value.
- [ ] Exercise the service against a fake adapter: create/read/update/delete, exact no-op, per-band conflict, capability failure, preview with zero writes, later-step failure after an earlier write, state drift between preview and apply, and readback mismatch. Use scoped diffs and re-read affected state before applying. A write attempt with an uncertain outcome requires read/reconciliation; there is no blind retry.
- [ ] Keep the fake available only to tests. Publish a provisional operation table and schema examples, with independent definitions for desired credentials, observed WLANs, radio settings, and RF observations. Run `go test -race ./cmd/wifictl ./internal/wireless/...`.

**Gate:** The subprocess contract and fake establish the safety and compatibility rules without a hardware dependency. Review the proposed API before making it a stable integration target.

## Milestone 3 — OpenWrt transport and read-only WLAN, radio, and RF

**Files:** Extract the existing session/framing primitives into `internal/transport/openwrtssh/session.go` and `shell.yaml` when both adapters use them; update the switch SSH adapter and keep its DSA tests. Add `internal/drivers/wireless/openwrt/{driver,read,rf}.go`, tests with sanitized fixtures, and `docs/wifictl/supported-devices.md`.

- [ ] Capture read-only board, wireless, and runtime evidence on a known lab AP. The GL-MT6000 on OpenWrt `25.12.6 r33311-981c978eff` is a candidate based on existing wired qualification only. Record exact model, firmware/build, radio chipset, and wpad/hostapd package variant. Determine which runtime sources report clients, cached neighbors, survey counters, and active-scan support. Do not infer a capability from an installed command alone or collect raw wireless configuration containing secrets into fixtures.
- [ ] Extract only SSH opening, strict host-key behavior, bounded command framing, and close semantics. Keep DSA-specific target suffixes, management IPv4, bridge qualification and VLAN inventory in the switch adapter. Give the wireless adapter `ssh://[USER@]HOST[:PORT]` without the bridge suffix. Use an internal command runner with driver-owned operations; do not expose native command passthrough.
- [ ] Implement `device`, `capabilities`, `wlans`, and `radios` from sanitized UCI and runtime observations. Report configured and actual radio channel/width/power separately where available. Preserve missing information as unknown. Test an AP with no DSA bridge and re-run the existing OpenWrt switch tests against the extracted transport.
- [ ] Normalize clients, neighbor BSS observations, and survey data where read sources exist. Include stable radio ID plus device identity, BSSID, SSID if known, channel/frequency, widths, RSSI/noise, and available busy/active/RX/TX times. Use MHz, dBm, ms, percent, and UTC timestamps. Prefer source counters over inferred utilization; identify derived data and the sampling window. An unknown value is not zero.
- [ ] Implement cached versus active scan behavior as distinct capabilities. Test no scan-trigger calls from cached reads, timeout or partial scan state, requested versus observed channels, observer identity, and freshness. Enable active scans only after the approved lab profile demonstrates support and its scope. Add sanitized sample output for external collection.

**Gate:** The read-only CLI runs on one qualified OpenWrt profile, and every advertised read/scan capability has matching evidence. The existing switch OpenWrt adapter still passes its compatibility tests.

## Milestone 4 — Qualify OpenWrt writes

**Files:** Add planning and apply under `internal/drivers/wireless/openwrt/` with fixture tests; extend `docs/wifictl/supported-devices.md` and `docs/wifictl/api-v1.md` with the model-specific capability and verification limits.

- [ ] Demonstrate ordinary single-credential association and the expected VLAN on authorized hardware. Test PPSK with distinct effective VLANs separately using multiple stations and the exact firmware/package variant. Reject unsupported capability combinations before any mutation; never fall back from a multi-credential request to one key or one VLAN.
- [ ] Implement WLAN create/update/delete and radio updates only for the qualified scope. Validate existing AP VLAN attachment, regulatory support, channel/width/power choices, and the exact intended target on fresh state. Use a per-device write lock and avoid changing unrelated wireless or wired settings. Plan records the minimum necessary operations and any required wireless reload; preview does not stage or commit anything.
- [ ] Add fixture scenarios for a changed baseline, unavailable write capability, failed write, failed reload/readback, partial application, and explicit rotation. Verify persisted and running state separately where both are observable. Keep write-only secret or association verification limitations visible.
- [ ] On the authorized AP, verify positive and negative association, tagged VLAN forwarding for each credential, replacement/removal behavior, no unrelated WLAN or radio drift, and repeat/no-op behavior where observable. If safe and authorized, verify persistence after reboot. Record whether existing stations need re-association following rotation. Hardware gaps leave the relevant capability disabled.

**Gate:** One OpenWrt profile has separately evidenced read, mutation, and RF capabilities. Failures and partial results are covered by fixture tests; support claims match hardware evidence.

## Milestone 5 — Standalone Omada

**Files:** Add `internal/drivers/wireless/omada/` and fixtures; add writes only if qualification succeeds. Document model/firmware evidence in `docs/wifictl/supported-devices.md`.

- [ ] Select one standalone EAP model and firmware. Use the official emulator references in the handoff for discovery only, then compare against authorized stock hardware. Verify the public login fingerprint and authenticated model/revision before selecting the profile. Reuse `internal/transport/webmgmt` transport policy; leave auth, routing, and capabilities in wireless code.
- [ ] Implement and test evidenced WLAN, radio, and RF reads. If the UI reports only “enabled” or “unavailable” telemetry, preserve that distinction and do not invent RF values. Keep unsupported hardware operations off the capability list.
- [ ] Qualify single-credential VLAN assignment, then standalone PPSK and per-credential VLANs independently. Controller or demo UI support is insufficient. Where evidence is missing, report which standalone operation is unsupported or unqualified. Add verified writes using the same preview, live checks, and readback contract as OpenWrt.

**Gate:** A second driver either validates the shared wireless API on a standalone profile, or produces a documented capability gap. Neither result requires changing the switch API or introducing a controller.

## Milestone 6 — Ship and integrate

**Files:** Update `README.md`, `docs/wifictl/README.md`, `.github/workflows/ci.yml`, and `scripts/package-binary.sh`. Add per-tool installation documentation and CLI subprocess examples under `examples/wifictl/`. Put any adapter prototypes under `integrations/terraform/` and `integrations/ansible/`.

- [ ] Add `wifictl-linux-amd64.tar.gz`, `wifictl-linux-arm64.tar.gz`, and `wifictl-darwin-arm64.tar.gz` to the draft-release pipeline after the hardware gates. Keep the current switch artifact names and the existing source archive coordinate. If the packaging script accepts a third executable-name argument, allow only `switchctl` and `wifictl`, keep `switchctl` as the two-argument default, and verify each archive's internal checksums.
- [ ] Document `go install github.com/cavanaug/switchctl/cmd/wifictl@<tag>` alongside the existing switch installation path. Initially build both binaries from the same release tag with separate version strings and separate assets. Run smoke checks on the current runner matrix for both binaries, and verify that an end user can unpack and use either executable independently.
- [ ] Build thin Terraform/OpenTofu and Ansible prototypes only after the API review. Tests must inspect their subprocess exit/error handling, check/dry-run behavior, import/read behavior, no-change, and sensitive-input treatment. Use Terraform repetition and Ansible inventory for multi-host orchestration. Document how write-only credentials affect drift and rotation; keep passphrases out of Terraform state unless an explicitly supported workflow and state policy have been reviewed. Do not pick a combined provider or collection publication strategy yet.
- [ ] Include an external collection example that invokes one AP at a time and combines normalized observations outside the CLI. Document model/firmware support, units, unknowns, scan scope, and any effect on connected stations. Publish only after the build, subprocess, packaging, and qualification gates pass.

## Review decisions

Implementation evidence is recorded in [the wireless support matrix](../../wifictl/supported-devices.md)
and ADRs [0004](../../adr/0004-wifictl-command-and-api-boundaries.md),
[0005](../../adr/0005-openwrt-wireless-qualification.md), and
[0006](../../adr/0006-standalone-omada-emulator-replay.md). The candidate
implements scoped OpenWrt WLAN and radio writes, separate cached and
triggered RF reads, offline Omada replay, and subprocess integration
prototypes. The plan's stock Omada, PPSK, station, reboot, and wireless
publication gates remain open.

- Validate the proposed API operation names, exact SSID addressing, credential replacement semantics, and error/verification shapes at Milestone 2. These are proposals, not constraints inherited from the switch CLI.
- Determine standalone PPSK/per-credential VLAN support, write-only verification limits, and active RF capabilities from exact-model hardware. Scope reductions for an unsupported device are valid outcomes.
- Keep the current repository and module name. A future rename or separate integration/release packaging decision is outside this implementation.

**Recommended first increment:** Milestone 1 as its own reviewable change. It adds the second executable and compatibility gates without moving the existing switch CLI or waiting for wireless hardware.
