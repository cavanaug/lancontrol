# Shared Transport Logging Implementation Plan

**Goal:** Make SSH and HTTP/S transport logs describe the purpose and result
of device operations in a common, severity-first format.

**Architecture:** Keep protocol policies in their transports and expose SSH
through a common driver-facing package. Both transports use the invocation
logger for formatting and redaction-safe event metadata.

**Tech stack:** Go, existing local transport fixtures.

## Constraints

- Keep `--debug 1/2/3` as verbosity, separate from severity.
- Use local `HH:mm:ss`; color severity only on interactive stderr.
- Drivers supply short fixed descriptions. Keep native input, output, and
  credentials out of logs. Keep existing protocol and write policies.

## Tasks

- [x] Test and implement the formatter in `internal/debuglog`. Check the
  output prefix and that redirected stderr remains plain.
- [x] Add the shared SSH entry point in `internal/transport/sshmgmt`. Wire
  OpenWrt and Aruba through it. Check SSH connection, command, transaction,
  binary stream, and redaction behavior with local fixtures.
- [x] Add a description-bearing `webmgmt.Do` request entry point and migrate
  native HTTP callers. Check that descriptions reach the trace with peer
  pinning and that private URL components stay out of the trace.
- [x] Check transport boundaries and update the debug-level documentation.
  Capture lines from fixture runs for format review.
- [x] Run `go test -race -mod=readonly ./...` and `task build`.
