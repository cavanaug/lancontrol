# switchctl

**One automation interface for smart and web-managed switches.**

Enterprise platforms such as Cisco Catalyst typically offer extensive,
documented CLIs and other automation interfaces. The more affordable
switches sold as *smart managed* or *web managed* can still have the VLAN
and port features a homelab, small business, or school needs. But each
vendor or model may have its own web UI and a different way to set tagged
and untagged membership, assign a port's PVID, or save a change.

A CLI on the spec sheet doesn't necessarily solve that problem. It may
expose diagnostics but few configuration commands, or only be available
after enabling a poorly documented setting. In a mixed-brand network,
the same routine change can mean maintaining several click-through
runbooks and one-off scripts.

**switchctl** — https://github.com/cavanaug/switchctl — was built for that
gap. It talks to each supported switch through its native interface and
presents a consistent console and versioned JSON API. Start by reading
inventory across brands. Where writes are qualified, preview VLAN or
port changes before applying them, then verify them by reading the switch
back. The [supported devices and automation matrix](docs/supported-devices.md)
shows what each model, firmware revision, and transport supports in
Terraform and Ansible. The focus is core VLAN and port configuration,
rather than full coverage of any vendor's web interface.

The project is licensed under GPL-3.0-or-later. See [LICENSE](LICENSE).

- **Operators:** [Connect and inspect](#quick-start), [stage and commit SODOLA changes](#stage-and-commit-sodola-changes), or [inspect a saved backup](#inspect-a-saved-backup).
- **Terraform and Ansible users:** [Check your device and the features you can automate](docs/supported-devices.md).
- **Scripts, agents, and integrations:** [Automation API v1](docs/automation.md) covers requests, responses, capabilities, and the read → plan → apply workflow.
- **Driver contributors:** Start with [CONTRIBUTING.md](CONTRIBUTING.md) and the repository guidance in [AGENTS.md](AGENTS.md).

## Quick start

Choose the archive for your platform:

| Platform | Archive |
| --- | --- |
| Linux x86-64 (amd64, glibc) | `switchctl-linux-amd64.tar.gz` |
| Linux ARM64 (aarch64, glibc) | `switchctl-linux-arm64.tar.gz` |
| macOS on Apple Silicon | `switchctl-darwin-arm64.tar.gz` |

Extract the archive and verify it from the extracted directory with
`sha256sum -c SHA256SUMS` on Linux or `shasum -a 256 -c SHA256SUMS` on macOS.
The macOS build is not Developer ID signed or notarized; if your
environment requires a notarized download, build from source locally instead.

To build from source, use Go 1.26 or later on one of the platforms listed
above. Run these commands from the directory containing `go.mod`:

```sh
go test ./...
go build -o switchctl .
./switchctl --help
```

Run `./switchctl connect 192.0.2.10` for a web connection. The address is a
documentation placeholder; use the management address of a switch you
administer. A bare host uses HTTPS by default. If the switch only supports
HTTP, opt in on a trusted management network:

```sh
./switchctl --allow-http connect http://192.0.2.10
```

You can pass a username after the host or let the console prompt when the
profile requires one. The password prompt does not echo. Alternatively, start
`./switchctl` and enter `connect HOST [USERNAME]` at the prompt. An explicit
`https://` origin still uses HTTPS with `--allow-http`.

At the connected prompt:

```text
?
show version
show capabilities
show vlan brief
show interfaces switchport
disconnect
exit
```

`show capabilities` lists available commands and indicates when `commit`
requires `--apply`. On the SODOLA profile, additional diagnostics include
`show interfaces status`, `show interfaces counters` (native good/bad packet
counts), `show mac address-table`, `show spanning-tree`, `show etherchannel summary`,
`show ip igmp snooping`, and `show loop-protection`.

### NETGEAR GS308T

The web interface has a password-only login. It provides port status and
`show lldp neighbors` in addition to VLAN and switchport inventory. The web
profile does not report a hardware revision or negotiated speed in its port
status table. VLAN and PVID output can include the native `g1`–`g8` and
`l1`–`l8` interfaces.

If **Maintenance → Troubleshooting → Remote Diagnostics** is already enabled,
an explicit Telnet origin selects the separate read-only diagnostics profile
(default port `60000`):

```sh
./switchctl connect telnet://192.0.2.20 admin
```

Telnet sends credentials in plaintext. Its typed commands include
`show mac address-table` along with the identity, VLAN and switchport reads.

**Scrapligo** — https://github.com/scrapli/scrapligo — handles Telnet sessions,
prompts, and mode transitions. The pinned version loads
**libscrapli 0.0.8** — https://github.com/scrapli/libscrapli — and normally
downloads the host's shared library to the user cache on first use.
For an offline host, provision the matching release asset and set
`LIBSCRAPLI_PATH` to its absolute path. Web connections do not load it.

## Stage and commit SODOLA changes

The qualified SL-SWTGW218AS profile can stage a change to one VLAN or physical
port at a time. For example, to preview creating VLAN 120 with port 7 tagged,
first confirm the VLAN is unused and port 7 is disconnected. At the prompt:

```text
configure terminal
vlan 120
 name Lab
 tagged ports 7
end
show pending
commit check
```

Use `abort` to discard pending changes. To write an authorized change, start
the console with `--apply` (before `connect`), stage and check the candidate
in that session, then enter `commit`. For example, on an HTTP-only switch:

```sh
./switchctl --allow-http --apply connect http://192.0.2.10 admin
```

`tagged ports` and `untagged ports` replace their respective membership lists.
Use a comma-separated list or ranges (`2,4-6`), or `none` to clear a list.
`no vlan ID` stages deletion. VLAN 1 and VLANs in use as a PVID cannot be
deleted.

To change a port's PVID, first commit its untagged membership in the target
VLAN. Then select it with `interface port NUMBER` and stage
`switchport pvid ID`. `switchport accept-frame MODE` accepts `all`,
`tagged-only`, or `untagged-only`. After changing the PVID, you can remove
the port from its former untagged VLAN as a separate change.

`commit check` validates against fresh running state. `commit` repeats the
checks, sends one native write, and verifies VLAN membership, PVIDs, and
frame-admission settings by reading them back. Affected links must be down,
and port-affecting changes require an empty link aggregation table. Commits
on the same controller and user account are serialized. If a write was
attempted and could not be verified, inspect running state before staging
another change. The console does not save changes to flash.

## Inspect a saved backup

For the qualified SODOLA profile, download `switch_cfg.bin` from
**Tools → Configuration Backup → Backup**, or export the native bytes from
the connected console:

```text
export config /private/path/switch_cfg.bin
```

Export creates a private file in a directory that is not group- or
world-writable and refuses to overwrite an existing path. To inspect a backup
offline, select its model explicitly:

```sh
./switchctl show config --model SL-SWTGW218AS --file "$HOME/Downloads/switch_cfg.bin"
```

The decoder checks the observed 2,626-byte layout and renders VLAN membership
and all nine physical port PVIDs. It does not identify the source model or
verify a checksum. The file is read without changing it.

## Automation API v1

Use [`switchctl api`](docs/automation.md) for unattended reads and for guarded
writes on the qualified TRENDnet profile. The guide is the reference for the
JSON contract, credential injection, and recovery after an uncertain apply.
