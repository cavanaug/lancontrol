# Lancontrol

**One command for managed switches, access points, and devices that do both.**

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

**Lancontrol** — https://github.com/cavanaug/lancontrol — was built for that
gap. It talks to supported switches and APs through their native interfaces and
presents a consistent console and versioned JSON API. Start by reading
inventory across brands. Where writes are qualified, preview VLAN or
port changes before applying them, then verify them by reading the switch
back. The [supported devices guide](docs/supported-devices.md)
shows what each model, firmware revision, and transport supports in
Terraform and Ansible. The focus is core VLAN and port configuration,
rather than full coverage of any vendor's web interface.

The project is licensed under GPL-3.0-or-later. See [LICENSE](LICENSE).

- **Operators:** [Use the unified lanctl shell, running-config, and backup](docs/lanctl.md). Coming from IOS? See the [EOS CLI guide](docs/cli.md).
- **Terraform and Ansible users:** [Check your device and the features you can automate](docs/supported-devices.md).
- **Scripts, agents, and integrations:** [Automation API v1](docs/automation.md) covers requests, responses, capabilities, and dry runs.
- **Driver contributors:** See the [device support wishlist](docs/candidate-devices.md) for research leads, then start with [CONTRIBUTING.md](CONTRIBUTING.md). Coding agents should follow [AGENTS.md](AGENTS.md) and the [driver development checklist](docs/driver-development.md).
- **Standalone access points:** See the [wireless guide](docs/wireless/README.md)
  for WLANs, radios, RF observations, and the wireless v1 data contract.
- **SNMP monitoring:** [lanctl-snmpd](docs/snmpd.md) exposes supported
  switches as independent read-only SNMP endpoints.

Switch drivers live in [`internal/drivers/switching/`](internal/drivers/switching/);
AP drivers live in [`internal/drivers/wireless/`](internal/drivers/wireless/).
Shared HTTP and OpenWrt SSH code live in [`internal/transport/`](internal/transport/).

Upgrading to v0.4.11? Read the
[VLAN write compatibility note](docs/automation.md#v0411-compatibility-note)
before upgrading automation that sets untagged membership.

## Quick start

Choose the archive for your platform:

| Platform | Archive |
| --- | --- |
| Linux x86-64 (amd64, glibc) | `lanctl-linux-amd64.tar.gz` |
| Linux ARM64 (aarch64, glibc) | `lanctl-linux-arm64.tar.gz` |
| macOS on Apple Silicon | `lanctl-darwin-arm64.tar.gz` |

Extract the archive and verify it from the extracted directory with
`sha256sum -c SHA256SUMS` on Linux or `shasum -a 256 -c SHA256SUMS` on macOS.
The macOS build is not Developer ID signed or notarized; if your
environment requires a notarized download, build from source locally instead.

To build from source, use Go 1.26 or later on one of the platforms listed
above. Run these commands from the directory containing `go.mod`:

```sh
go test ./...
go build -o lanctl ./cmd/lanctl
./lanctl --help
```

Use `go install ./cmd/lanctl` or `go install ./cmd/lanctl-snmpd` to install
from the checkout. `lanctl` is the operator and automation command;
`lanctl-snmpd` is the separate read-only monitoring service.
To build both current commands at once, use `task build`;
see the [developer task list](CONTRIBUTING.md#local-verification).

On Windows amd64, build from the checkout in PowerShell:

```powershell
go build -o lanctl.exe ./cmd/lanctl
go build -o lanctl-snmpd.exe ./cmd/lanctl-snmpd
.\lanctl.exe --version
.\lanctl-snmpd.exe --version
```

For live OpenWrt access, install the Windows OpenSSH Client and make sure
`ssh.exe` is on `PATH`. Both commands use your SSH public-key credentials
and require the OpenWrt host key to be trusted in `known_hosts`.
For local JetStream replay, use a drive-qualified URL such as
`jetstream-fixture:///C:/captures/sg2008`.

Use `--version` to check the build. Both commands share one version:
release binaries report the release tag, and local builds append `+dev`.

Run `./lanctl` (or `./lanctl shell`) to start the interactive shell,
then enter `connect 192.0.2.10` at the prompt. No device type is required.
Use `?` to list the commands available on that connection. The address is a
documentation placeholder; use the management address of a switch you
administer. For a bare host, Lancontrol tries HTTPS first and retries over
HTTP if the TCP connection is refused, times out, or the endpoint responds
in plain HTTP. To force the scheme, enter `connect https://192.0.2.10` or
`connect http://192.0.2.10`.

You can pass a username after the host or let the console prompt when the
profile requires one. The password prompt does not echo.
The connected prompt shows the switch model, login username when applicable,
and management address. OpenWrt uses the short label `openwrt`, as in
`openwrt:root@192.0.2.30#`.

In a terminal, press Tab to complete commands, subcommands, and options
available at the current prompt. For example, `show vlan b` completes to
`show vlan brief` on devices that expose VLAN reads. Press Tab again to list
ambiguous matches. Command history is available for the current session.

The editor uses Emacs-style keys, including arrow-key history, by default.
If `$EDITOR` names a Vim-family editor such as `nvim`, `vim`, or `vi`, it uses
Vi keys: Esc enters Normal mode, `k` and `j` navigate history, and `i` returns
to Insert mode for typing and Tab completion. Override detection with
`lanctl shell --editing-mode vi` or `--editing-mode emacs`.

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
 counts), `show mac address-table`, `show spanning-tree`, `show port-channel dense`,
`show ip igmp snooping`, and `show loop-protection`.

On GS308T web, SODOLA, and TRENDnet REST, the shell renews a recognized expired
session once using the connection's credentials, then retries live `show`
commands or staged-change validation. The draft keeps its original baseline. A commit
can recover during validation before any write is sent; if the outcome of a
write is uncertain, read running state before attempting another change.

### NETGEAR GS308T

The web interface has a password-only login. It provides port status and
`show lldp neighbors` in addition to VLAN and switchport inventory. The port
status table reports negotiated speed and duplex for active links under
**Physical Status**. The web profile does not report a hardware revision.
Its [JSON API write path](docs/automation.md#netgear-vlan-and-interface-writes)
supports VLANs and physical port settings. VLAN and PVID output can include
the native `g1`–`g8` and `l1`–`l8` interfaces.

All Lancontrol diagnostics use web management on this model. Replace any
existing `telnet://` targets with the switch's HTTP(S) management origin.
Use the [JSON API over web management](docs/automation.md#netgear-cli-access-settings)
to enable or disable the Telnet and SSH listeners on the qualified firmware.

### OpenWrt DSA

For a bare host, the connected shell and `command` detect a public LuCI
landing page and use SSH for OpenWrt DSA. Use an explicit SSH target if LuCI
is unavailable, to select a bridge or a non-default SSH port, or with `api`.
The local `ssh` executable uses your existing public-key credentials and
requires a verified known host key.

On Linux and macOS, the OpenWrt read session uses **Scrapligo** — https://github.com/scrapli/scrapligo.
It normally downloads the matching **libscrapli 0.0.8** library —
https://github.com/scrapli/libscrapli — to the user cache on first use.
For an offline host, provision that release asset and set `LIBSCRAPLI_PATH`
to its absolute path. Windows runs `ssh.exe` directly.

```sh
./lanctl connect ssh://root@192.0.2.30
./lanctl command --host 192.0.2.30 show visual ports
./lanctl api get /snapshot --host ssh://root@192.0.2.30/br-lan
```

Choose a bridge by adding `/BRIDGE` to the target when multiple DSA bridges
qualify. `show vlan`, `show interfaces switchport`, and `show interfaces status`
cover the selected bridge's wired DSA ports. See
[verified OpenWrt systems](docs/supported-devices.md#gl-mt6000) for tested
release series and inventory limits.

## Run a stateless command

`lanctl command` connects, runs a read command or a configuration session
block, and exits. Pass the block as one multiline argument and end it with
`commit`. For example, list VLANs or preview a rename on a profile with VLAN
write support:

```sh
lanctl command --host 192.0.2.10 show vlan
lanctl command --dry-run --host 192.0.2.10 'configure session lab
vlan 42
 name Lab
 exit
commit'
```

A write command executes when `--dry-run` is omitted. Use
`lanctl command --help` for syntax.

## Stage and commit changes

The shell follows an [Arista EOS configuration-session subset](docs/cli.md).
See [Variances from Arista EOS](docs/eos-variances.md) for where and why it differs.

Qualified write-capable web profiles can stage one VLAN or physical port at a
time. For example, to preview creating unused VLAN 120 with numeric port 7
tagged, at the prompt:

```text
configure session lab
vlan 120
 name Lab
 tagged ports 7
 exit
show session-config diffs
commit --dry-run
```

Use `abort` to discard pending changes, or enter `commit` in the configuration
session to apply the draft. If you leave the session with `end`, `configure
session lab` resumes it.
Preview and commit warn if an affected port is reported up. A live link
alone does not prevent the edit.

`tagged ports` replaces the VLAN's tagged membership list.
Use a comma-separated list of native port labels (`g2,g4` on NETGEAR), ranges
on switches with numeric ports (`2,4-6`), or `none` to clear a list.
`no vlan ID` stages deletion. VLAN 1 and VLANs in use as a PVID cannot be
deleted.

On profiles that require existing untagged membership in the target VLAN,
check `show vlan` before changing a port's PVID. Select `interface PORT` and
stage `switchport pvid ID`. On profiles with frame-admission writes,
`switchport accept-frame MODE` accepts the modes qualified for that profile.
Direct edits to untagged VLAN membership are unavailable in the shell and
API; use the device's native management interface for those edits.

`commit --dry-run` validates against fresh running state. `commit` checks the
draft baseline under the driver's apply lock, submits the native change, and
verifies readback. Some edits require more than one native write. See the
[profile limits](docs/automation.md#supported-profiles) for affected links,
management VLANs, and LAG membership. If an apply returns `apply_uncertain`,
inspect running state before staging another change.

## Inspect and preview management IPv4

On the qualified GS308T web profile, `show ip interface` reports the
management interface, static or active DHCP settings, gateway, and
configured IPv4 DNS servers. The management interface is named for its
reported VLAN, such as `Vlan10`.

Use `ip address ADDRESS/PREFIX` or `ip address dhcp` under that interface in a
configuration session. Set a static gateway with `ip route 0.0.0.0/0 GATEWAY`
and add DNS servers with `ip name-server ADDRESS` at session configuration
level. Use `show session-config diffs` and `commit --dry-run` to review and
validate the draft. **Management IPv4 is preview-only**; applying it through
the shell, `command`, or the [JSON API](docs/automation.md#management-ipv4)
is unavailable.

## Export a native backup

On qualified SODOLA and TRENDnet web profiles, export the native backup from
the connected console:

```text
export config /private/path/switch_cfg.bin
```

Export creates a private file in a directory that is not group- or
world-writable and refuses to overwrite an existing path. Keep the backup
file as-is for the device's native restore procedure. The TEG-3284WS
exports the startup configuration from the slot used for the current boot.
For portable switch inventory, use `lanctl api get /snapshot --host HOST`.

## Automation API v1

Use [`lanctl api`](docs/lanctl.md#automation-contracts) for unattended reads and guarded
writes on qualified profiles. Invoke the executable with a method and a
resource path; it returns JSON on stdout. For password-authenticated targets,
provide `LANCONTROL_PASSWORD` in the process environment.

```sh
lanctl api get /capabilities --schema switch-v1 --host 192.0.2.10
lanctl api get /vlans --host 192.0.2.10
lanctl api patch /interfaces/g3 --host 192.0.2.10 -d '{"description":"Lab uplink"}' --dry-run
lanctl api openapi --schema switch-v1 > lanctl-switch-openapi.json
```

Use `--apply` in place of `--dry-run` to execute a reviewed change. The offline
OpenAPI export is self-contained and requires no switch or credentials.
See the guide for the [response contract](docs/automation.md#parse-the-response),
[Ansible and Terraform inventory examples](docs/automation.md#read-only-ansible-and-terraform-examples),
and [recovery after an uncertain apply](docs/automation.md#recover-after-an-uncertain-or-partial-apply).
The [Layer 2 model and MIB audit](docs/api-mib-alignment.md) documents field
semantics and qualification evidence.
