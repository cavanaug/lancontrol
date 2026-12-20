# Repository guidance

- Use `task build` to build both commands, `task test` for the full Go race
  suite, and `task check` for formatting, vet, tests, and schema validation.
  See [local verification](CONTRIBUTING.md#local-verification) for prerequisites.

- Before adding or modifying a driver, read [CONTRIBUTING.md](CONTRIBUTING.md)
  and work through the [driver development checklist](docs/driver-development.md).
  Check the [candidate catalog](docs/candidate-devices.md) and
  [support matrix](docs/supported-devices.md) to avoid duplicating existing work.
  For operating a switch from an agent or integration, use the
  [Automation API v1 guide](docs/automation.md). Use its typed resources;
  do not automate by scraping console text or passing through native commands.
- Implement each new device capability across every registered driver for
  that device class. For example, a switch reboot capability covers every
  switch driver. Use a shared typed contract, test each driver's native
  implementation, and track coverage by profile. Keep the capability open
  until driver coverage is complete. List verified firmware limitations as
  `FW_Unsupported` in the support matrix and return `unsupported` for them
  at runtime. Missing evidence or driver implementation remains open.
- Add an exact **profile** to an existing **family** when the login
  fingerprint and protocol match. Qualify authenticated model, hardware,
  firmware, and bootloader where relevant; record the verified port layout.
  A different protocol belongs in its own family. Switch drivers and fixtures
  live in `internal/drivers/switching/`; AP drivers and fixtures live in
  `internal/drivers/wireless/`.
- Wire a new switch web family in `internal/drivers/switching/registry.go`.
  Shared connection code lives in `internal/transport/webmgmt/` and
  `internal/transport/openwrtssh/`. Probe the family before invoking
  `switches.Credentials`. Return `ErrNoMatch` only for a pre-login
  family miss. An authentication failure or unsupported authenticated
  identity must stop dispatch.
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
  (`internal/switchcli/configure.go`); `VLANWrite`/`InterfaceWrite` enable JSON mutations
  (`internal/switchclient/client.go`, `internal/switchcli/api.go`). Read or console support does not imply
  machine write support. Preserve the distinction between unsupported write
  capability and a failed capability probe (`WriteCapabilityError`).
- Keep writes in the driver, behind fresh live-state checks and explicit
  apply. Check protection for management paths, LAG state, and VLAN/PVID
  dependencies as appropriate to the profile. Link-up alone must not block
  ordinary VLAN or physical-interface changes. Under the
  driver's per-device write lock, revalidate, write the smallest supported delta,
  and verify native readback of intended and affected state. Once any write
  is attempted, report an uncertain outcome if verification fails or a
  later step stops. See `internal/drivers/switching/hrui/write.go`,
  `internal/drivers/switching/trendnetrpc/write.go`, and the TRENDnet error
  adapter in `internal/drivers/switching/trendnet.go`.
- Develop against local protocol fixtures. See
  `internal/drivers/switching/hrui/client_test.go`,
  `internal/drivers/switching/netgear/client_test.go`, and
  `internal/switchcli/api_test.go`. Add fixture coverage
  for the supported profile and rejection paths. Keep real credentials,
  tokens, addresses, and native backups out of fixtures and documentation.
  Run `go test -race -mod=readonly ./...` from the module root.
