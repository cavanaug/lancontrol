# Pinned GoSNMPServer package

Upstream: **GoSNMPServer** — https://github.com/slayercat/GoSNMPServer

Fork: **GoSNMPServer** — https://github.com/cavanaug/GoSNMPServer

This directory contains the library files and BSD-2-Clause license from
upstream `2b62a5c`, with the following fork commits applied:

- `bd3bcb2615df2f93537f9b12c1e34da0c894fec7`: missing-instance GET exceptions
  ([upstream PR #52](https://github.com/slayercat/GoSNMPServer/pull/52)).
- `bcd13febdbf25821b5cc99c0a482f2b492e0e00e`: request-scoped views and strict
  read-only authoritative SNMP.
- `4d68d2774c913af7e8c4b778f37a9f50e49637b0`: no v3 engine state for strict
  v2c-only listeners.
- `d6b63b8bb63d49631b0aaab0fce51cec1e5e2b2c`: enforce read-view and context
  limits on both entry points and report unexpected listener errors.
- `a74fae03714b2bd07040ff3bfae48568dc45da93`: format the UDP response error log.

The snapshot normalizes `logger.go` with gofmt and includes a local
read-view retry hook for bounded, on-demand cache refreshes. It builds as part of the
switchctl module so versioned installation of any of the commands works
without a `replace` directive. Switch the daemon to a reviewed, published
module revision once that revision contains the necessary behavior.
