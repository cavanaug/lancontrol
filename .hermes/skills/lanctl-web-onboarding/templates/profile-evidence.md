# Web-device intake and evidence record

Copy this for each exact device revision/build. Keep private target and credential references in authorized lab notes only. Public notes should have a friendly device name or documentation address; do not retain raw captures, user or client data, secrets, vendor binaries, or native backups here.

## Identity and scope

- Candidate and device class:
- Chassis label/SKU/revision/region vs authenticated vendor/model/hardware/firmware/build:
- UI and bootloader revisions as observed (metadata):
- Standalone, controller, cloud or other mode; documented native CLI and missing core operations:
- Exact port IDs mapped to physical copper/SFP/combos, logical LAG IDs, PoE-capable ports, or radios/bands as applicable:
- Authorized boundary: research only / stock reads / specific reversible configuration / specific lifecycle action:
- Management dependency, spare test port/device, and private recovery/restore reference (if later applying):
- Sources and observed dates: official manual, release notes, exact firmware/support page, demo/stock UI distinction:
- Qualified firmware vs separately checked latest vendor release:

## Protocol and boundary

| Area | Observed stock behavior | Exact profile and evidence | Closest family and match/mismatch |
| --- | --- | --- | --- |
| Public fingerprint/origin and redirect shape | | | |
| Legitimate login, session success/expiry/teardown; field names only | | | |
| Authenticated model/hardware/build | | | |
| Identity, inventory and ID encoding | | | |
| Main native configuration/operational read shapes; empty, missing, error and paginated cases | | | |
| Documented write semantics observed without applying (or separately authorized lab evidence) | | | |

Decision: reuse admitted profile / exact new profile / separate family / evidence only. Alternatives rejected and why:

## Per-operation coverage

| Operation and public surface | Exact native stock source | Read / preview / apply / action status | Fixture transition and independent readback | Live configuration or attestation | Measured behavior / startup / fresh boot | Limitation, dependency or next proof |
| --- | --- | --- | --- | --- | --- | --- |
| Identity / core inventory | | | | | | |
| One representative reversible edit (separate authorization) | | | | | | |
| Lifecycle: image discovery, upload, selection, save, reboot (separate rows) | | | | | | |
| Distinctive capability (e.g. PoE per-port state, edit and delivery: separate rows) | | | | | | |

Use `Unknown` for insufficient evidence, `Not-Implemented` for proved native support without an implementation, and `FW_Unsupported` for evidenced exact-profile absence per repo convention. Explain whether the cause is hardware, firmware, or an unavailable operation on the qualified management surface. List disabled prerequisites separately; don't label a blocked attempt unsupported.

## Closure checks

- [ ] Fixture dispatch, auth, identity/layout and read-only request accounting exercised.
- [ ] Public CLI/API, advertised capabilities and `--verified-only` match exact tested scope.
- [ ] If writes are in scope: changed baseline, zero-write preview, independent readback, untouched state, stale/protected/uncertain cases and idempotence exercised.
- [ ] If separately authorized: live verification, restoration and discrete lifecycle outcomes recorded.
- [ ] Support matrix, candidate catalog, relevant ADR, open work, and changed public contracts updated. No secrets in the artifacts.
- [ ] Focused checks and `task check` recorded; build/help examples verified where relevant.
