# Management IPv4 Writes Implementation Plan

> **For agentic workers:** Execute in independently verifiable batches. Steps use checkbox syntax for tracking.

**Goal:** Ship typed static IPv4 and DHCP writes on every registered switch profile whose native operation can be qualified.

**Architecture:** Extend the existing management IPv4 intent and `PATCH` route. Each writer owns its native transaction and readback; the shared contract distinguishes verified, acknowledged, and uncertain results.

**Tech Stack:** Go 1.26, loopback HTTP and SSH fixtures, offline OpenAPI validation.

**Spec:** `docs/superpowers/specs/2026-12-20-management-ipv4-writes-design.md`

## 1. Shared API and console

- [ ] Add a `switches.ManagementIPv4Writer` to `Services`; dispatch apply to it and leave existing preview planners intact. Put `VerifyAddress` on the Go intent with `json:"-"`, accepting `--verify-address` only on the management IPv4 apply route. Keep the flag out of the request schema.
- [ ] Keep `/management/ipv4` out of JSON Lines staging. Publish an optional `verification` value on the one-shot change response and distinguish verified from acknowledged in console output. Preserve known readback only in `after`.
- [ ] Exercise one-shot route, typed apply dispatch, missing service, no-op, verified response, acknowledged response with null `after`, and rejection of a verification target on a preview or unrelated operation. Run `go test ./internal/switches ./internal/switchcli ./internal/switchclient` and the offline contract validator.

## 2. TP-Link Easy Smart and HRUI/SODOLA

- [ ] In `internal/drivers/switching/tplink`, pin the stock `IpSettingRpm.htm` form shape, `ip_setting.cgi` query, enabled fields, and native response. Use the existing device write lock; validate a fresh identity before sending. Reconnect with the existing HTTP policy and compare the authenticated MAC.
- [ ] In `internal/drivers/switching/hrui`, qualify the authenticated `/ip.cgi` form, request and response independently. Reuse the per-device write lock and validate the exact profile and MAC on reconnect. Bind the operation only to exact profiles backed by the same evidence.
- [ ] Test static/DHCP forms, omitted fields, no-op, no acknowledgment, wrong MAC, contradictory readback and acknowledged unreachable DHCP. Run the package tests with `-race`; do not expose fixture-only writes under `--verified-only`.

## 3. Remaining switch families

- [ ] NETGEAR JSON and HTML: qualify `sys_ip` and the GS324T XUI IPv4 form independently. Preserve the management VLAN plus DNS options and verify both chassis identity and new settings. Keep DNS writes separate when firmware uses multiple native commands.
- [ ] TRENDnet RPC, REST and EdgeSmart: qualify native address-mode and route transactions per exact build. Verify MAC and management-interface identity; leave any profile with an unqualified transaction open.
- [ ] TP-Link Easy Managed and Omada Agile: qualify the stock IPv4 form on both protocol generations. Preserve resolver mode and management VLAN. Keep JetStream scoped to local replay until there is a native network driver.
- [ ] OpenWrt DSA: qualify the stock UCI and running interface transition. Verify the same host using the existing SSH trust policy and authenticated board identity.
- [ ] Add stateful fixtures in each driver package for both modes, the exact native request, no-op and rejected cases, and post-write evidence.

## 4. Coverage and lab verification

- [ ] Record per-profile support in `docs/supported-devices.md` and CLI/API behavior in `docs/cli.md` and `docs/automation.md`. Keep missing evidence and implementation open in `TODO.md`.
- [ ] Run `task check`. On each authorized lab switch, record its baseline, move to a conflict-checked temporary address, verify its identity and readback, and restore its original settings. Use the DHCP lease table by MAC after restoring DHCP on the TP-Link. Record acknowledgment separately from confirmed state.
