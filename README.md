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

- **Operators:** [Connect and inspect](#quick-start), [stage and commit changes](#stage-and-commit-changes), or [inspect a saved backup](#inspect-a-saved-backup).
- **Terraform and Ansible users:** [Check your device and the features you can automate](docs/supported-devices.md).
- **Scripts, agents, and integrations:** [Automation API v1](docs/automation.md) covers requests, responses, capabilities, and dry runs.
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

Run `./switchctl --version` to check the CLI build. Release binaries report
their release tag; local builds report `dev` by default.

Run `./switchctl` (or `./switchctl shell`) to start the interactive shell,
then enter `connect 192.0.2.10` at the prompt. The address is a
documentation placeholder; use the management address of a switch you
administer. For a bare host, `switchctl` tries HTTPS first and retries over
HTTP if the TCP connection is refused, times out, or the endpoint responds
in plain HTTP. To force the scheme, enter `connect https://192.0.2.10` or
`connect http://192.0.2.10`.

You can pass a username after the host or let the console prompt when the
profile requires one. The password prompt does not echo.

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

`show capabilities` lists available commands for the connected shell. On the
SODOLA profile, additional diagnostics include
`show interfaces status`, `show interfaces counters` (native good/bad packet
counts), `show mac address-table`, `show spanning-tree`, `show etherchannel summary`,
`show ip igmp snooping`, and `show loop-protection`.

### NETGEAR GS308T

The web interface has a password-only login. It provides port status and
`show lldp neighbors` in addition to VLAN and switchport inventory. The web
profile does not report a hardware revision or negotiated speed in its port
status table. Its [JSON API write path](docs/automation.md#netgear-vlan-and-interface-writes)
supports VLANs and physical port settings. VLAN and PVID output can include
the native `g1`–`g8` and `l1`–`l8` interfaces.

If **Maintenance → Troubleshooting → Remote Diagnostics** is already enabled,
an explicit Telnet origin selects the separate read-only diagnostics profile
(default port `60000`):

```sh
./switchctl connect telnet://192.0.2.20 admin
```

Telnet sends credentials in plaintext. Its typed commands include
`show mac address-table` along with the identity, VLAN and switchport reads.
Use the [JSON API over web management](docs/automation.md#netgear-cli-access-settings)
to enable or disable the Telnet and SSH listeners on the qualified firmware.

**Scrapligo** — https://github.com/scrapli/scrapligo — handles Telnet sessions,
prompts, and mode transitions. The pinned version loads
**libscrapli 0.0.8** — https://github.com/scrapli/libscrapli — and normally
downloads the host's shared library to the user cache on first use.
For an offline host, provision the matching release asset and set
`LIBSCRAPLI_PATH` to its absolute path. Web connections do not load it.

## Run a stateless command

`switchctl command` connects, runs one complete command, and exits. For
example, list VLANs or preview a rename on a profile with VLAN write support:

```sh
switchctl command --host 192.0.2.10 show vlan
switchctl command --dry-run --host 192.0.2.10 vlan rename 42 Lab
```

A write command executes when `--dry-run` is omitted. Use
`switchctl command --help` for syntax.

## Stage and commit changes

Qualified write-capable web profiles can stage one VLAN or physical port at a
time. For example, to preview creating VLAN 120 with a numeric port 7 tagged,
first confirm the VLAN is unused and port 7 is disconnected. At the prompt:

```text
configure terminal
vlan 120
 name Lab
 tagged ports 7
end
show pending
commit --dry-run
```

Use `abort` to discard pending changes, or enter `commit` to apply the draft
in the same session. `commit check` remains an alias for `commit --dry-run`.

`tagged ports` and `untagged ports` replace their respective membership lists.
Use a comma-separated list of native port labels (`g2,g4` on NETGEAR), ranges
on switches with numeric ports (`2,4-6`), or `none` to clear a list.
`no vlan ID` stages deletion. VLAN 1 and VLANs in use as a PVID cannot be
deleted.

To change a port's PVID, first commit its untagged membership in the target
VLAN. Then select it with `interface port PORT` and stage
`switchport pvid ID`. On profiles with frame-admission writes,
`switchport accept-frame MODE` accepts the modes qualified for that profile.
After changing the PVID, you can remove
the port from its former untagged VLAN as a separate change.

`commit --dry-run` validates against fresh running state. `commit` checks the
draft baseline under the driver's apply lock, submits the native change, and
verifies readback. Some edits require more than one native write. See the
[profile limits](docs/automation.md#supported-profiles) for affected links,
management VLANs, and LAG membership. If an apply returns `apply_uncertain`,
inspect running state before staging another change.

## Inspect a saved backup

On qualified SODOLA and TRENDnet web profiles, export the native backup from
the connected console:

```text
export config /private/path/switch_cfg.bin
```

Export creates a private file in a directory that is not group- or
world-writable and refuses to overwrite an existing path. The TEG-3284WS
exports its selected startup configuration. For offline inspection, select
the model explicitly:

```sh
./switchctl show config --model SL-SWTGW218AS --file "$HOME/Downloads/switch_cfg.bin"
```

The SODOLA decoder checks the observed 2,626-byte layout and renders VLAN
membership and all nine physical port PVIDs. The TEG-3284WS inspector verifies
the model marker and payload checksum. For portable inventory rather than a
native backup, use `switchctl api snapshot`.

## Automation API v1

Use [`switchctl api`](docs/automation.md) for unattended reads and for guarded
writes on qualified profiles. The guide is the reference for the
JSON contract, credential injection, and recovery after an uncertain apply.
