# Shared transport operations and logging

**Lancontrol** — https://github.com/cavanaug/lancontrol

## Driver contract

Every driver-initiated SSH operation or HTTP request takes a fixed description
of at most 25 characters. Use a verb and an item, such as `Identify device`,
`Stage firmware`, or `Verify NTP`. Put the description at the call site. A description
must never include values from the user, device, request, or response.
The transport supplies the action and writes the log. A separate operation
ID is unnecessary.

## SSH

Give drivers one shared SSH entry point for connecting and running native
commands. Expose binary I/O as a separate capability so a command-only
session does not advertise it. Keep boot-checked transactions
distinct from commands and file operations: a transaction can change state
and coordinate independent readback.

Keep the OpenWrt and Aruba session behavior behind that entry point. Preserve
host-key and authentication policy, prompt and output framing, timeout and
output bounds, stream data, and reconnect identity checks. Device
qualification, write guards, and readback policy stay with the drivers. A
possibly sent write must never be retried by the transport.

The shared transport logs connect and reconnect attempts and results, command
results, stream transfers, and transaction results. A call rejected or
canceled locally should be distinguishable from a command rejected by the
device. A completed exchange does not imply that a configuration change was
independently verified.

## HTTP/S

Require the description at the shared web management request boundary and
carry it through to the existing HTTP trace. The request supplies the verb
and URL; the driver supplies only the description. Keep the current client
policies for TLS, peer pinning, cookies, redirects, fallback, and
single-attempt requests.

Log a sanitized relative URL, without the scheme or host. Omit query
parameters by default, retaining only known
safe selectors for the specific route, such as the NETGEAR command selector.
Mask dynamic path segments that carry secrets or device-generated filenames.
The request status and elapsed time describe the HTTP exchange; some native
protocols can still report an operation failure inside a successful HTTP
response.

## Log format

Use a shared formatter in the debug logger. Write one line per event:
severity, local 24-hour time (`HH:mm:ss`), `protocol/type`, short description, and
`key=value` details. No date, time-zone suffix, or target host appears on
the line.

```text
INFO  22:41:05 ssh/connect      Connect
DEBUG 22:41:05 https/get        Read link status          url=/status status=200 elapsed=42ms
DEBUG 22:41:05 ssh/command      Verify NTP                command="show ntp status" outcome=ok elapsed=18ms
WARN  22:41:05 http/fallback    Try HTTP fallback         from=https
ERROR 22:41:06 ssh/reconnect    Reconnect                 outcome=timeout elapsed=1s
```

Severity is independent of `--debug` verbosity. Level 1 includes connection
events and failures; level 2 adds completed requests and commands; level 3
adds available network diagnostics. Color only the severity label on
interactive stderr, honoring `NO_COLOR` and `TERM=dumb`. Log files and
redirected stderr use the same plain-text layout. Standard output remains
available for command and Automation API results.

SSH logs include fixed command syntax or a redacted command summary.
Never log credentials, dynamic command arguments, script bodies, command
output, headers, request or response bodies, or transferred content. Report
classified outcomes rather than raw errors that could include those values.

## Rollout and verification

1. Add the shared formatter and SSH boundary, then migrate the OpenWrt
   switch and AP callers and Aruba Instant callers. Cover reconnect,
   transfers, and transactions as well as ordinary commands.
2. Apply the description contract across HTTP/S callers, including discovery,
   login, binary transfers, and verification. Keep a repository check for
   driver calls that bypass the shared SSH or HTTP request boundary.
3. Verify with local fixtures: successful operations, transport failures
   and local rejections, same-peer reconnect, pinned and single-attempt
   HTTP requests, and readback after transactions. Use canary values to check
   redaction at every debug level. Check severity-first local time, terminal
   color, plain-text redirection, and unchanged machine-readable stdout.
