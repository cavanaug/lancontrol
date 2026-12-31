# Contributing a driver or profile

Use Go 1.26 or later from the directory containing `go.mod`.
The suite uses local fixtures and does not require a physical switch or
live credentials.
Use [AGENTS.md](AGENTS.md) for repository guidance and the
[automation guide](docs/automation.md) for the public wire contract. For
operator-facing commands, follow the [EOS subset and its exceptions](docs/cli.md).

Before Lancontrol 1.0.0, CLI and backup formats may change as the design
settles; document format-breaking changes without carrying obsolete parsers
solely for compatibility. Starting at 1.0.0, review existing public CLI,
automation, and backup contracts for backwards compatibility before changing them.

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
match. Keep each implementation and its fixtures under
[`internal/drivers/switching/`](internal/drivers/switching/) for switches
or [`internal/drivers/wireless/`](internal/drivers/wireless/) for APs.
Register new switch web openers in
[`internal/drivers/switching/registry.go`](internal/drivers/switching/registry.go).
Multiple models can share a driver family; the family's profiles record which
models it supports. Discovery selects the native protocol from the transport and
login fingerprint, then qualifies the authenticated model. The per-model
[front-panel drawings](docs/front-panel.md) and the
[model/revision firmware catalog](internal/firmware/catalog.v1.json) are separate
from driver selection.

1. Use the shared origin and HTTP client policy in
   [`internal/transport/webmgmt/http.go`](internal/transport/webmgmt/http.go). Send requests through
   `webmgmt.Do` with a fixed `verb + item` description of at most 25 characters,
   such as `Read NTP` or `Read LLDP neighbors`. Name the device operation,
   including when a GET starts an action or a POST reads a table.
   Keep public probes
   bounded and use them to identify the login surface before asking for
   credentials. Return `ErrNoMatch` only when that surface does not identify
   the family. A bare target can retry over HTTP when the initial public HTTPS
   probe gets a refused or timed-out TCP connection, or a plain HTTP response.
   After recognition, failed authentication, a transport failure, and a
   mismatched authenticated identity must stop dispatch. Arrange session
   cleanup on errors and on close.
2. Match on the authenticated model, firmware, and hardware revision where
   reported. Report the bootloader as inventory. Refuse unknown revisions and
   overlapping profile matches. Record the actual port count and mapping
   instead of guessing from table position when the device supplies a port
   identifier. If the format depends on a UI revision or fingerprint,
   qualify that too.
3. Return a typed `Connection` from
   [`internal/switches/switch.go`](internal/switches/switch.go) with only the
   services qualified for that profile. Check that native tables are complete
   and consistent; reject malformed data rather than defaulting missing
   settings. Preserve port and LAG identifiers from inventory. Use
   non-nil empty slices where the JSON contract promises arrays; if an
   optional value is unknown, leave it absent instead of inventing a value.
4. Test through the public entry point the profile uses. The console
   binds services to help and dispatch in [`show.go`](internal/switchcli/show.go).
   [`internal/switchclient/client.go`](internal/switchclient/client.go) builds API capabilities from
   `Services` and normalizes inventory for [`api.go`](internal/switchcli/api.go). If providing
   the aggregate `Inventory` service, keep it consistent with the
   individual reader services and verify both direct reads and `snapshot`.

Existing implementations to follow:

| Case | Code to read |
| --- | --- |
| Add a profile to an HTML-based web family | [HRUI profiles](internal/drivers/switching/hrui/profiles.go), [client](internal/drivers/switching/hrui/client.go), and [reads](internal/drivers/switching/hrui/read.go) |
| Model and firmware qualification with a password-only login | [NETGEAR client](internal/drivers/switching/netgear/client.go) and [reads](internal/drivers/switching/netgear/read.go) |
| Map a device CLI to typed, read-only operations | [OpenWrt SSH](internal/drivers/switching/openwrt/ssh.go) and [DSA reads](internal/drivers/switching/openwrt/dsa.go) |
| Adapt a native client to the generic API | [TRENDnet adapter](internal/drivers/switching/trendnet.go) and [RPC driver](internal/drivers/switching/trendnetrpc/) |

Backup support is qualified by format separately from live support. See the
[HRUI](internal/drivers/switching/hrui/backup.go) and
[SODOLA](internal/drivers/switching/sodola/backup.go) backup code. Preserve the native
bytes on export and decode only fields verified for that format.

For new native CLI drivers, use **Scrapligo** — https://github.com/scrapli/scrapligo.
Use `internal/transport/sshmgmt` to open a device session and describe each
operation with a fixed `verb + item` phrase of at most 25 characters.
The transport writes the diagnostics; keep
device values, arguments, and payloads out of descriptions.
Define the prompts, modes, and transitions in a profile. See the
[OpenWrt shell profile](internal/transport/openwrtssh/shell.yaml) for an example. Use
verified SSH host keys for SSH and an explicit plaintext origin for Telnet.
Return typed inventory after parsing complete command results, including
handling paging, command rejection, and incomplete responses.

OpenWrt DSA qualifies read-only support by the authenticated OpenWrt identity
and its DSA bridge, UCI, and kernel VLAN data. Record successful checks by release
series, exact release/build, system, and topology in the
[entry for the tested device](docs/supported-devices.md#glinet).

## 2. Qualify the write path separately

Enable a write service only after qualifying the exact profile, supported
fields, native write behavior, and verification rules. An explicit write
command cannot enable a service a profile does not expose.

For configuration changes, a stateful exact-profile fixture that verifies
the native write and independent readback meets the minimum testing bar.
Record live configuration checks and hardware behavior tests separately
as additional evidence.

- **Console:** `VLANEdit` and `PortEdit` create local, typed candidates.
  [`configure.go`](internal/switchcli/configure.go) controls staging, `commit --dry-run`, and
  `commit`. Follow the HRUI [write](internal/drivers/switching/hrui/write.go) and
  [protection](internal/drivers/switching/hrui/protection.go) code for the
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
[the TRENDnet RPC writer](internal/drivers/switching/trendnetrpc/write.go)
for multi-step writes, local lock
coordination, and readback that accounts for known VLAN/PVID side effects.

## 3. Exercise the profile with fixtures and update the docs

- Use the loopback HTTP fixtures in
  the [HRUI](internal/drivers/switching/hrui/client_test.go) or
  [NETGEAR](internal/drivers/switching/netgear/client_test.go) client tests, or
  [`api_test.go`](internal/switchcli/api_test.go). For command transports, see
  the [OpenWrt SSH fixtures](internal/drivers/switching/openwrt/stock_reads_test.go).
  Use synthetic or sanitized data with secrets, tokens, and device-specific
  private information removed.
- Cover unauthenticated probe misses, no credential submission on
  unrecognized surfaces, terminal login/profile failures, and malformed or
  incomplete reads. [The switch registry test](internal/drivers/switching/registry_test.go)
  covers dispatch fallthrough. [`switchclient/client_test.go`](internal/switchclient/client_test.go)
  and [`cli_test.go`](internal/switchcli/cli_test.go) exercise missing capabilities and the
  consumer-facing behavior.
- For writes, assert request counts as well as results: plan and no-op apply
  send no writes; unsafe and stale states fail before a write; success
  requires verified readback. Test timeouts or errors after a write,
  acknowledgement without change, and failure between steps, where
  applicable. See [the HRUI write tests](internal/drivers/switching/hrui/write_test.go)
  and [`api_test.go`](internal/switchcli/api_test.go).
- Update the [support matrix](docs/supported-devices.md) for the
  specific revision, transport, services, and limitations. Check
  `go run ./cmd/lanctl --help` for changes to invocation. Use documentation
  addresses in examples.

## Local verification

Use [Go Task](https://taskfile.dev/docs/installation) from the module root.
Run `task --list` to discover the available tasks:

| Task | What it does |
| --- | --- |
| `task build` | Builds `lanctl` and `lanctl-snmpd` into `dist/`. |
| `task test` | Runs the full Go test suite with the race detector. |
| `task schemas` | Checks both v1 OpenAPI contracts and offline JSON responses through `lanctl`. |
| `task check` | Checks Go formatting, runs `go vet`, and runs `task test` and `task schemas`. |

`task schemas` and `task check` require `python3` with `venv` and pip. The
schema check installs its dependencies from `scripts/requirements-api-schemas.txt`
into a virtual environment under `dist/`.

You can also run the Go checks directly:

```sh
gofmt -l .                         # Expect no output
go vet -mod=readonly ./...
go test -race -mod=readonly ./...
go build -mod=readonly -o lanctl ./cmd/lanctl
./lanctl --help
```

GitHub Actions runs these checks natively on Linux amd64, Linux arm64, and
macOS arm64 and uploads a platform archive for each. Each job verifies the
SHA-256 of the matching pinned `libscrapli` asset for the OpenWrt SSH
tests. For offline testing, see the
[native CLI dependency instructions](README.md#openwrt-dsa).

CI uses the same schema checker and dependency file.

## Releases

Update `internal/version/VERSION` to the next `vMAJOR.MINOR.PATCH` version
before releasing. `lanctl` and `lanctl-snmpd` both report
that version with `+dev` in development builds. Push a matching tag to
build both with the exact release version. CI creates one draft
release after the native build and test jobs pass. Review the release notes
and publish it manually.

The draft includes platform archives for `lanctl` and `lanctl-snmpd` on
Linux amd64, Linux arm64, and macOS arm64, exported OpenAPI contracts, a
release `SHA256SUMS` file, and a source archive with vendored Go
dependencies. Each platform archive contains
the binary, project license, and third-party notices. The separately
downloaded `libscrapli` asset is not included. To build from the source
archive without fetching Go dependencies, run `go build -mod=vendor ./cmd/lanctl`
from the extracted source directory.
