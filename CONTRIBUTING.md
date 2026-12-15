# Contributing a driver or profile

Use Go 1.26 or later from the directory containing `go.mod`.
The suite uses local fixtures and does not require a physical switch or
live credentials.
Use [AGENTS.md](AGENTS.md) for repository guidance and the
[automation guide](docs/automation.md) for the public wire contract. For
operator-facing commands, follow the [EOS subset and its exceptions](docs/cli.md).

Looking for a contribution? See the [device support wishlist](docs/candidate-devices.md)
for research leads and the evidence that would help. Agents implementing or
modifying a driver should follow the [driver development checklist](docs/driver-development.md)
alongside this guide.

## 1. Qualify a read-only profile

Prioritize the [core automation resources](docs/supported-devices.md) used
by Terraform and Ansible. Start with device identity, VLAN membership,
and port settings; a driver does not need to cover every vendor UI feature.

A **family** owns connection setup, authentication, native requests, and
parsing. A **profile** binds a verified device identity and port layout to
the subset of services supported on that device. Reuse the family for a new
brand or model if its unauthenticated login fingerprint and native protocol
match. Otherwise, implement a new family and register its web opener in
[`internal/drivers/registry.go`](internal/drivers/registry.go).

1. Use the shared origin and HTTP client policy in
   [`internal/webmgmt/http.go`](internal/webmgmt/http.go). Keep public probes
   bounded and use them to identify the login surface before asking for
   credentials. Return `ErrNoMatch` only when that surface does not identify
   the family. A bare target can retry over HTTP when the initial public HTTPS
   probe gets a refused or timed-out TCP connection, or a plain HTTP response.
   After recognition, failed authentication, a transport failure, and a
   mismatched authenticated identity must stop dispatch. Arrange session
   cleanup on errors and on close. NETGEAR Telnet takes a separate
   explicit-origin path and qualifies the device after login.
2. Match on the authenticated model and applicable firmware, hardware, and
   bootloader identifiers. Refuse unknown revisions and overlapping profile
   matches. Record the actual port count and mapping instead of guessing
   from table position when the device supplies a port identifier. If the
   format depends on another UI revision or fingerprint, qualify that too.
3. Return a typed `Connection` from
   [`internal/switches/switch.go`](internal/switches/switch.go) with only the
   services qualified for that profile. Check that native tables are complete
   and consistent; reject malformed data rather than defaulting missing
   settings. Preserve port and LAG identifiers from inventory. Use
   non-nil empty slices where the JSON contract promises arrays; if an
   optional value is unknown, leave it absent instead of inventing a value.
4. Test through the public entry point the profile uses. The console
   binds services to help and dispatch in [`show.go`](show.go).
   [`switches/client.go`](switches/client.go) builds API capabilities from
   `Services` and normalizes inventory for [`api.go`](api.go). If providing
   the aggregate `Inventory` service, keep it consistent with the
   individual reader services and verify both direct reads and `snapshot`.

Existing implementations to follow:

| Case | Code to read |
| --- | --- |
| Add a profile to an HTML-based web family | [`internal/hrui/profiles.go`](internal/hrui/profiles.go), [`internal/hrui/client.go`](internal/hrui/client.go), [`internal/hrui/read.go`](internal/hrui/read.go) |
| Model, firmware, and bootloader qualification with a password-only login | [`internal/netgear/client.go`](internal/netgear/client.go), [`internal/netgear/read.go`](internal/netgear/read.go) |
| Map a device CLI to typed, read-only operations | [`internal/netgear/cli.go`](internal/netgear/cli.go), [`internal/netgear/cli_read.go`](internal/netgear/cli_read.go) |
| Adapt a shared native client to the generic API | [`internal/drivers/trendnet.go`](internal/drivers/trendnet.go), [`trendnet/client.go`](trendnet/client.go), [`trendnet/state.go`](trendnet/state.go) |

Backup support is qualified by format separately from live support. See the
backup registry in `internal/drivers/registry.go`,
[`internal/hrui/backup.go`](internal/hrui/backup.go), and
[`internal/sodola/backup.go`](internal/sodola/backup.go). Preserve the native
bytes on export and decode only fields verified for that format.

For new native CLI drivers, use **Scrapligo** — https://github.com/scrapli/scrapligo.
Define the prompts, modes, and transitions in a profile as in
[`internal/netgear/gs308t_cli.yaml`](internal/netgear/gs308t_cli.yaml). Use
verified SSH host keys for SSH and an explicit plaintext origin for Telnet.
Return typed inventory after parsing complete command results, including
handling paging, command rejection, and incomplete responses.

OpenWrt DSA qualifies read-only support by the authenticated OpenWrt identity
and its DSA bridge, UCI, and kernel VLAN data. Record successful checks by release
series, exact release/build, system, and topology in the
[OpenWrt verification table](docs/supported-devices.md#openwrt-dsa).

## 2. Qualify the write path separately

Enable a write service only after qualifying the exact profile, supported
fields, native write behavior, and verification rules. An explicit write
command cannot enable a service a profile does not expose.

- **Console:** `VLANEdit` and `PortEdit` create local, typed candidates.
  [`configure.go`](configure.go) controls staging, `commit --dry-run`, and
  `commit`. Follow [`internal/hrui/write.go`](internal/hrui/write.go) and
  [`internal/hrui/protection.go`](internal/hrui/protection.go) for the
  driver's side of this flow, including stale baseline rejection.
- **JSON API:** `VLANWrite` and `InterfaceWrite` implement the mutator in
  [`internal/switches/automation.go`](internal/switches/automation.go).
  Use the same validations and non-mutating checks for both plan and apply.
  Leave write services nil for a known unsupported profile. If a probe for
  write support fails, report `WriteCapabilityError` as in the TRENDnet
  adapter so the caller can distinguish a discovery failure from absent
  support.

Keep protocol payloads and safety checks in the driver. Check for a no-op
before sending any write. Revalidate live identity and running state under
the appropriate lock on apply, then check the affected ports, management
paths, and dependencies. Preserve unrelated fields in native requests.
After each step, verify what the device actually changed and reject any
divergence outside the intended change and explicitly qualified side
effects. An acknowledgement alone does not prove that the write succeeded.
If a write was attempted and anything later fails, use the typed uncertain
result/error instead of a pre-write conflict or a generic read failure.
Do not retry or roll back blindly. Follow
[`trendnet/write.go`](trendnet/write.go) for multi-step writes, local lock
coordination, and readback that accounts for known VLAN/PVID side effects.
Changes through this shared client also affect its direct Go callers.

## 3. Exercise the profile with fixtures and update the docs

- Use the loopback HTTP fixtures in
  [`internal/hrui/client_test.go`](internal/hrui/client_test.go),
  [`internal/netgear/client_test.go`](internal/netgear/client_test.go), or
  [`api_test.go`](api_test.go). For command transports, see the local
  diagnostics simulator in [`internal/netgear/cli_test.go`](internal/netgear/cli_test.go).
  Use synthetic or sanitized data with secrets, tokens, and device-specific
  private information removed.
- Cover unauthenticated probe misses, no credential submission on
  unrecognized surfaces, terminal login/profile failures, and malformed or
  incomplete reads. [`internal/drivers/registry_test.go`](internal/drivers/registry_test.go)
  covers dispatch fallthrough. [`switches/client_test.go`](switches/client_test.go)
  and [`main_test.go`](main_test.go) exercise missing capabilities and the
  consumer-facing behavior.
- For writes, assert request counts as well as results: plan and no-op apply
  send no writes; unsafe and stale states fail before a write; success
  requires verified readback. Test timeouts or errors after a write,
  acknowledgement without change, and failure between steps, where
  applicable. See [`internal/hrui/write_test.go`](internal/hrui/write_test.go)
  and [`api_test.go`](api_test.go).
- Update the [support matrix](docs/supported-devices.md) for the
  specific revision, transport, services, and limitations. Check
  `go run . --help` for changes to invocation. Use documentation
  addresses in examples.

## Local verification

```sh
gofmt -l .                         # Expect no output
go vet -mod=readonly ./...
go test -race -mod=readonly ./...
go build -mod=readonly -o switchctl .
./switchctl --help
```

GitHub Actions runs these checks natively on Linux amd64, Linux arm64, and
macOS arm64 and uploads a platform archive for each. Each job verifies the
SHA-256 of the matching pinned `libscrapli` asset for the loopback Telnet
fixture. For offline testing, see the
[native CLI dependency instructions](README.md#netgear-gs308t).

## Releases

The first release tag is `v0.2.0`. Use `vMAJOR.MINOR.PATCH` for later
releases. Update `baseVersion` in `main.go` to match the release tag.
Development builds report that base version with `+dev`; tagged builds
report the tag. A pushed version tag runs the same native test matrix and
creates a draft GitHub release only if all three jobs pass. Review the
draft and publish it manually. Review the release notes before publishing,
including any changes to the supported firmware or JSON API.

The draft includes all three platform archives, a release `SHA256SUMS`
file, and `switchctl-source.tar.gz` with the corresponding source and
vendored Go dependencies from that revision. Each platform archive contains
the binary, project license, and third-party notices. The separately
downloaded `libscrapli` asset is not included. To build from the source
archive without fetching Go dependencies, run `go build -mod=vendor .`
from the extracted source directory.
