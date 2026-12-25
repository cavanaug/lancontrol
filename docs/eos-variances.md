# Variances from Arista EOS

**switchctl** — https://github.com/cavanaug/lancontrol — follows
[Arista EOS](https://www.arista.com/en/um-eos/eos-command-line-interface-cli)
for operator-facing command names, modes, and behavior wherever they can be
mapped faithfully to the connected switch. The [CLI reference](cli.md) shows
how to use those commands; [supported devices](supported-devices.md) records
which operations each exact profile exposes.

## How variances are reviewed

Review each proposed variance individually before adding it. Show a concrete
example, cite the EOS convention, explain the native or client constraint, and
describe what was kept aligned. Prefer the EOS command in its usual mode when
the full operation can be verified. A familiar spelling alone does not make
two operations equivalent. Existing behavior below is recorded for review;
its presence in this document does not approve carrying it into new commands
or output formats.

## Configuration sessions and lifecycle

[EOS configuration sessions](https://www.arista.com/en/um-eos/eos-configuration-sessions-overview)
and [configuration files](https://www.arista.com/en/um-eos/eos-configuration-files)
are the references for these workflows.

| Variance | Why it exists | How the difference is limited |
| --- | --- | --- |
| A session holds one resource draft, in memory on the current connection. For example, interface configuration, storm control, and QoS are separate resources. An unnamed session uses `switchctl`. | Native management interfaces expose resource-specific changes rather than a device-wide candidate configuration. | Keep `configure terminal` for live edits and `configure session [NAME]`, `exit`, `end`, `show session-config diffs`, `commit`, and `abort` for the draft workflow. `end` leaves the draft resumable by name on the same connection. |
| `commit` rejects a stale baseline. | Replacing the full running configuration, as an EOS session can, could overwrite changes made by another operator. Native devices may also need more than one write. | Keep `commit`, apply the smallest supported change, and verify native readback. If a write was sent and the result cannot be verified, report it as uncertain. |
| `commit --dry-run` validates against fresh running state without writing. For a one-shot session block, use `switchctl command --dry-run` and a final `commit`. | Operators need to check native prerequisites before any changes are sent. | Keep preview in the existing session workflow, alongside `show session-config diffs`. |
| Affected live links can raise a warning; certain protected edits require `--force`. | The device may carry management traffic or have linked VLAN/PVID and LAG settings even when the editor can submit the change. | Use the normal command and `commit` path. A link being up is a warning by itself; `--force` only overrides supported protections and still requires native verification. |
| `write memory --apply` and `reload --apply` require explicit confirmation. | Persisting settings and rebooting are separate actions; the latter interrupts the remote session. | Keep the familiar action names in operational mode. Save reports which resources it verified; reboot does not implicitly save. See [save and reload](cli.md#saving-startup-configuration-and-reloading). |
| `boot system image2:` uses a slot name instead of an EOS image path. | Dual-image switches expose a numbered native selector. | Keep `boot system` in global configuration mode, and separate selection from reboot. |
| `boot startup-config config2:` selects a configuration slot. | Some devices expose a next-boot configuration selector independent of firmware. | Keep this extension separate from firmware selection and expose it only on [qualified profiles](cli.md#selecting-firmware-or-a-configuration-slot). |
| An [OpenWrt install](cli.md#upgrading-firmware) uses sources such as `client:PATH` or `image-latest:` and requires `reload`. | Sources can be local to the client or resolved from the release catalog. Native `sysupgrade` flashes and reboots as one operation. | Keep the `install source … destination … reload` structure and name the source and destination explicitly. |
| The shell does not offer a timed commit rollback. | A client timer cannot restore the switch after the management connection is lost. | Keep `abort` for uncommitted drafts and reserve timed rollback for a profile with verified device-side rollback. |

## Device settings and identifiers

| Variance | Why it exists | How the difference is limited |
| --- | --- | --- |
| `interface PORT` and membership lists use the connected profile's port identifiers, for example `7`, `g7`, or `l1`. | The native identifiers distinguish physical ports and logical groups; assuming an EOS numbering scheme can target a different interface. | Keep the `interface` hierarchy and use the same identifiers in inventory and configuration. |
| `tagged ports` edits tagged membership in VLAN mode. | Some switches store tagged membership as a list per VLAN. [EOS access and trunk commands](https://www.arista.com/en/um-eos/eos-virtual-lans-vlans) configure VLAN forwarding under the interface. | Keep `vlan ID`, `name NAME`, and `no vlan ID`. The former `untagged ports` extension and API write field have been removed; inventory still reports native untagged membership. |
| `switchport pvid ID` and `switchport accept-frame MODE` edit separate interface settings. | A PVID classifies incoming untagged traffic; writing it alone does not establish the VLAN membership or frame admission of an EOS access port. | Keep the settings under `interface PORT` and `switchport`. Preserve the device's VLAN/PVID dependencies instead of treating a PVID write as `switchport access vlan`. |
| Some profiles need a VLAN name at creation. | The device's create request requires a name. | Use `name NAME` in a staged `vlan ID` block. In `configure terminal`, where `vlan ID` creates a missing VLAN immediately, supply an EOS-style name such as `VLAN0042` if required. |
| `vlan dot1q enable` and `vlan dot1q disable` are one-shot commands on the TL-SG108E. | The switch exposes a device-wide 802.1Q mode switch. | Keep it separate from VLAN and interface edits, with its own [native prerequisites](automation.md#tp-link-vlan-and-interface-writes). |
| `port-channel ID mode {static\|lacp} members PORTS` specifies a whole group at once. | Fixed-slot profiles require a complete member list in one candidate. EOS assigns members with [`channel-group` under the member interfaces](https://www.arista.com/en/um-eos/eos-port-channels-and-lacp). | Keep port-channel terminology and use a single change for the native group instead of simulating a series of member changes. |
| `lldp hold-multiplier COUNT` exposes the native multiplier. | The device stores a multiplier of its advertisement interval. | Keep the global `lldp` command family and show the multiplier as reported. |
| Qualified spanning-tree mode and BPDU passthrough edits can take `expected-live-ports PORTS`. | The specified live links are a native apply prerequisite for supported maintenance workflows. | Preserve the command and configuration mode; add only the explicit link-state precondition. |
| `loop-protection mode {disabled\|detection\|prevention}` exposes vendor loop-protection modes. Some profiles instead expose a Boolean enable. | Detection and prevention have different effects, and a Boolean enable does not establish that the switch blocks a port. | Keep loop protection separate from spanning tree and BPDU passthrough. Expose only the [settings the profile reports](cli.md#layer-2-services). |
| `no monitor session ID` is rejected on profiles where disable retains destination and sources. | A native disable would leave configuration behind. | Keep the EOS-shaped monitor-session commands and reserve `no monitor session ID` for a verified clear. |
| `show management web` and `management web idle-timeout MINUTES` (`no management web idle-timeout`) configure web-management inactivity timeouts in global configuration mode. | [EOS Session Management Commands](https://www.arista.com/en/um-eos/eos-session-management-commands) place `idle-timeout MINUTES` under `management console`, `management ssh`, and `management telnet`, while `management api http-commands` serves stateless eAPI requests with no browser login session. Web-managed switches expose a stateful web session inactivity timer with per-model ranges (and some models cannot disable it). | Keep the EOS `management <channel>` + `idle-timeout MINUTES` terminology and `0` = disabled convention, reject `no management web idle-timeout` / `0` on profiles that do not support disabling timeout, and mark firmware without a configurable web timeout as `FW_Unsupported`. |

## Client commands and display

| Variance | Why it exists | How the difference is limited |
| --- | --- | --- |
| `connect`, `disconnect`, `switchctl command --host HOST`, and `--verified-only` are client controls. | The shell runs on a separate machine and selects a target and qualified profile. | Keep target and profile selection outside the device configuration. Connected commands use the same syntax in the shell and in one-shot invocations where supported. |
| `show capabilities [all]` and `show visual` report profile coverage and front-panel state. | The same console spans devices with different firmware features and physical layouts. | Discover supported operations with `?` or `show capabilities`; use the normal EOS-shaped `show` commands for the underlying data where available. |
| `show version` reports the connected profile; `show inventory` and `show system` carry other chassis and runtime fields. | Drivers qualify identity and system diagnostics separately and may report different fields. | Keep `show version` for version and model, `show inventory` for hardware, and display only reported fields. |
| `--output pretty` adds formatting to CLI tables. | It makes addresses and operational state easier to scan across devices. | `--output simple` keeps plain columns, and automation uses [typed JSON resources](automation.md) rather than console text. |
| `show pending`, `vlan rename ID NAME`, and `test cable interface PORT` remain available as older spellings. | They preserve compatibility with earlier invocations. | Prefer `show session-config diffs`, `vlan ID` with `name NAME`, and the EOS-shaped cable test in new examples. |
| Copper cable diagnostics require `--apply` and run on one port. | The native test is an action, not a configuration edit or a passive read. | Use `test l1 cable base-t interfaces PORT --apply` and report the port and pair data returned by the firmware. |
| `export config PATH` exports a native backup on supporting profiles. | Native backup formats are vendor-specific and can differ from running or next-boot settings. | Keep export separate from a human-readable configuration view. It does not imply support for `show running-config` or `show startup-config`. |
| `copy client:PATH running-config` reads a local file and takes `--dry-run` or `--apply`. | The shell runs on a client machine, and some readable settings cannot be applied in a native batch. | Follow EOS merge semantics, preserve omitted settings, and reject unsupported input on apply. Only [qualified native changes](cli.md#merging-a-local-configuration-file) are submitted. |

## Configuration display

[`show running-config`](cli.md#inspecting-the-running-configuration) reads
live configuration from the driver and uses real EOS commands for mappings
that can be qualified. Unmapped settings are omitted. In the SG2008 replay,
port `1/0/8` uses `switchport mode trunk`, `switchport trunk native vlan 1`,
and `switchport trunk allowed vlan 1,20`: the native tables also show PVID 1,
VLAN 1 as the only untagged membership, admission of tagged and untagged
frames, and ingress filtering. A tagged VLAN row alone is not sufficient.
[EOS describes these commands in interface configuration mode](https://www.arista.com/en/um-eos/eos-virtual-lans-vlans).
The replay qualifies only explicit allowed-list replacement with the same
native VLAN; it does not emulate EOS mode changes or native VLAN moves.

**Approved GS324T LACP mapping:** On firmware `1.0.0.43` / boot `B1.0.0.5`,
`channel-group 1` through `channel-group 8` correspond to native slots
`l1` through `l8`. The stock UI reports LACP membership without an activity
setting. A live capture confirmed `mode active` on `l2`; the operator
approved using it for the other LACP slots on this exact profile. File copy
checks these statements against the driver and rejects differences.

**Approved partial startup view:** [`show startup-config`](cli.md#inspecting-the-saved-startup-configuration)
uses the same EOS layout for VLAN definitions verified from saved storage.
It labels the output partial because the driver decodes only a qualified
subset of the saved image. A profile without a verified saved reader
reports the command as unsupported rather than substituting running state.

**Approved warning:** A port with multiple untagged VLANs has no exact EOS
access or trunk equivalent. For example, PVID 40 can coexist with VLANs 40
and 50 both sent untagged on some devices. The view emits a `! WARNING:`
comment naming the port and the reported VLANs, and shows other settings
for the port normally. For running state, `show vlan` and `show interfaces
switchport` provide the native membership and PVID. The saved view does
not refer to those live reads as evidence of saved state.

**Write policy:** Creating a configuration with multiple untagged VLANs on one
port is out of scope for the planned EOS VLAN editor. Replacing an existing
configuration through an explicit EOS edit, with a preview of the memberships
that would change, is pending review.

**Pending review: spanning-tree hello time.** The existing editor takes
seconds; EOS uses milliseconds for the same command spelling. The running
view omits this line and points to `show spanning-tree configuration`.
Reinterpreting existing inputs would change their meaning.
