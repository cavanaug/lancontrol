# Repository guidance

- Before adding or modifying a driver, read [CONTRIBUTING.md](CONTRIBUTING.md)
  and work through the [driver development checklist](docs/driver-development.md).
  Check the [candidate catalog](docs/candidate-devices.md) and
  [support matrix](docs/supported-devices.md) to avoid duplicating existing work.
  For operating a switch from an agent or integration, use the
  [Automation API v1 guide](docs/automation.md). Use its typed resources;
  do not automate by scraping console text or passing through native commands.
- Add an exact **profile** to an existing **family** when the login
  fingerprint and protocol match. Qualify authenticated model, hardware,
  firmware, and bootloader where relevant; record the verified port layout.
  A different protocol belongs in its own family. See
  `internal/hrui/profiles.go`, `internal/netgear/client.go`, and
  `internal/drivers/trendnet.go`.
- Wire a new web family in `internal/drivers/registry.go`; shared origin and
  HTTP policy live in `internal/webmgmt/http.go`. Probe the family before
  invoking `switches.Credentials`. Return `ErrNoMatch` only for a pre-login
  family miss. An authentication failure or unsupported authenticated
  identity must stop dispatch. Telnet has a separate explicit-origin route.
- Distinguish demo, stock firmware, fixture, and hardware evidence. Use
  `Connection.Draft` for hardware-unverified network profiles and respect
  `--verified-only`. Keep fixture-only replay off the network dispatch path.
  Never apply changes to a public emulator; use fixtures or separately
  authorized lab hardware for write testing.
- Use Scrapligo for native SSH and Telnet sessions. Define prompt and mode
  transitions in a driver profile and reuse the typed connection services.
  Verify SSH host keys and require explicit selection of plaintext Telnet.
- Bind only verified services in `Services` (`internal/switches/switch.go`).
  Leave missing services nil. `VLANEdit`/`PortEdit` enable staged console changes
  (`configure.go`); `VLANWrite`/`InterfaceWrite` enable JSON mutations
  (`switches/client.go`, `api.go`). Read or console support does not imply
  machine write support. Preserve the distinction between unsupported write
  capability and a failed capability probe (`WriteCapabilityError`).
- Keep writes in the driver, behind fresh live-state checks and explicit
  apply. Check protection for management paths, affected link/LAG state,
  and VLAN/PVID dependencies as appropriate to the profile. Under the
  driver's per-device write lock, revalidate, write the smallest supported delta,
  and verify native readback of intended and affected state. Once any write
  is attempted, report an uncertain outcome if verification fails or a
  later step stops. See `internal/hrui/write.go`, `trendnet/write.go`,
  and the TRENDnet error adapter in `internal/drivers/trendnet.go`.
- Develop against local protocol fixtures. See `internal/hrui/client_test.go`,
  `internal/hrui/write_test.go`, `internal/netgear/client_test.go`,
  `internal/netgear/cli_test.go`, and `api_test.go`. Add fixture coverage
  for the supported profile and rejection paths. Keep real credentials,
  tokens, addresses, and native backups out of fixtures and documentation.
  Run `go test -race -mod=readonly ./...` from the module root.
