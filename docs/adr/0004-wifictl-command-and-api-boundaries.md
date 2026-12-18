# ADR 0004: Separate command entry points in one module

- Status: Proposed for owner review
- Date: 2026-12-16

## Context

Before the wireless work, the module root was an installed switch command
and `switches/` was the public vendor-neutral Go client.

## Decision

Use `cmd/switchctl` and `cmd/wifictl` as the only executable entry points.
The switch command uses `internal/switchcli`. Provide a root `Taskfile.yml`
for building both commands and running local checks.
Keep the switch automation client in `internal/switchclient/`. Both
commands expose their JSON APIs through subprocesses.
Use resource-first API commands with `--method` (`-X`) and `--input -` for
typed JSON mutations. This form requires explicit preview or apply on both
commands. Keep the v1 payload schemas independent.

Give both commands interactive shells and one-shot human-readable commands.
Share the terminal editor, completion matching, and history implementation
in `internal/shellio/`, with separate history files. Keep command dispatch
and domain-specific configuration in each CLI. Wireless configuration stages
one WLAN or radio change and uses the existing typed mutation backend on
preview or commit.

Use the same Go module, with a separate wireless model and versioned JSON
API. Group driver families by function under `internal/drivers/switching/`
and `internal/drivers/wireless/`, with fixtures beside their implementations.
Keep the TRENDnet RPC driver internal. The separate
**terraform-provider-trendnet** — https://github.com/cavanaug/terraform-provider-trendnet —
has its own copy of the driver it previously imported from `v0.2.0`.

Keep shared connection code in `internal/transport/webmgmt/`
and `internal/transport/openwrtssh/`. Share the existing OpenWrt SSH
transport below board and domain qualification.
The switch adapter still proves DSA topology; a wireless connection can
qualify on a device without any usable DSA bridge.

Start the wireless CLI at `v0.1.0+dev`. Build both executables on the
existing CI matrix. Preserve the switch release assets and do not publish
wireless assets automatically before qualification and owner review.

Use one host per API invocation. Reads are named operations; mutations
are strict JSON documents on stdin and require one explicit mode,
`--dry-run` or `--apply`. An absent credential array on update preserves
credentials; an explicit nonempty array is a replacement. An unreadable
credential is unknown, not drift; do not add a credential hash cache.
Use exact SSID addressing at the API boundary. If native observations
conflict across bands, report that conflict rather than choosing a
preferred instance. Keep active scans separate from cached observations.
For the initial common credential format, use 8–63 printable ASCII
bytes and reject raw PSKs and control characters. A backend still
validates its own constraints; the common format does not imply support.

## Consequences

Module-root `go build .` and `go install` are no longer supported. Build
or install either command independently from `cmd/`, or use `task build`
to build both. The public Go import `github.com/cavanaug/switchctl/switches`
is removed; callers can use `switchctl api`. The switch CLI and JSON
contracts are unchanged. The first Terraform/
OpenTofu adapter is intentionally read-only: the external data source
keeps WLAN secrets out of IaC state. The local Ansible module consumes
the same CLI and converts check mode to preview.
