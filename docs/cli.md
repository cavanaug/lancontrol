# CLI reference: an Arista EOS subset

**switchctl** — https://github.com/cavanaug/switchctl — uses
[Arista EOS](https://www.arista.com/en/um-eos/eos-command-line-interface-cli)
as the reference for its connected shell and `switchctl command`. A supported
command should follow EOS syntax, mode, and behavior as closely as the target
switch allows. Each switch profile exposes the operations it can verify.
Use `?` and `show capabilities` in the connected shell for the grouped list
of available commands and edits. Use `show capabilities all` to include
unavailable features for the connected profile. Action labels distinguish
configuration changes, enable/disable controls, and preview-only operations.

See the [shell walkthrough](../README.md#stage-and-commit-changes) and
[stateless command examples](../README.md#run-a-stateless-command).

Set `SWITCHCTL_USERNAME` for the default login in the shell and one-shot
commands. An explicit username in `connect HOST USERNAME`, the `--username`
flag for `switchctl command`, or an SSH URL takes precedence.
Set `SWITCHCTL_PASSWORD` for password-authenticated web connections.
See [Shared device inventory](device-inventory.md) for aliases and saved
web passwords.

On stock TRENDnet TEG-3284WS, adding tagged membership to a protected port
that isn't already in the VLAN raises a warning. Other VLAN or port changes
on listed ports require `commit --force` or `switchctl command --force`.
Use `--force` on the preview as well to check the same operation.

### Network debug logs

Put `--debug LEVEL` before the command to troubleshoot a device connection,
including in the shell, one-shot mode, or Automation API.

```sh
switchctl --debug 2 api get /ntp --host switch.example
switchctl --debug 3 --debug-output stderr api get /ntp --host switch.example
wifictl --debug 2 --debug-output ./debug-logs shell
wifictl --debug 3 command --host ssh://ap.example show wlans
```

| Level | What is logged |
| --- | --- |
| `1` | Connection attempts, destination, selected driver, qualified model and revisions, and failures |
| `2` | Also device HTTP methods, URLs, response status and timing, and SSH operation names and timing |
| `3` | Also available HTTP DNS, TCP and TLS timing, redirects, retries, and transport fallback |

By default, each invocation with `--debug` creates a private, timestamped file in
`$XDG_STATE_HOME/lancontrol/logs/`, falling back to
`~/.local/state/lancontrol/logs/`. Use `--debug-output DIRECTORY` to write
the file there instead, or `--debug-output stderr` to stream the log without
creating a file. Put both debug options before the command. In file mode,
the path is printed to stderr. JSON and JSON Lines stay on stdout.

Logs retain device addresses and paths but
omit credentials, tokens, headers, payloads, raw SSH commands, and
device-generated backup filenames. Query parameters are omitted except for
known device command selectors.

### Table output

The shell defaults to `pretty` on a terminal, with bordered tables,
right-aligned numbers, and color for selected addresses, interfaces, and
status values. Use `--output simple` to force the classic plain column layout.
One-shot `command` invocations default to `simple` and can opt in to `pretty`.
Text values keep any quotes they contain and display control characters as
escapes.

```sh
switchctl shell --output simple
switchctl command --output pretty --host switch.example show mac address-table
```

Pretty tables use standard Unicode and do not require a Nerd Font. Set
`NO_COLOR=1` to disable ANSI styling. On narrow terminals, wide tables
stack labeled fields for each record. Redirected output and `TERM=dumb`
use the plain layout. This option affects tables only; use
`switchctl api get /bridge/fdb --host switch.example` for the typed JSON
forwarding table.

### Shell editing and history

Use `--editing-mode vi` for vi keys or `--editing-mode emacs` for Emacs keys.
The default `auto` selects vi keys when `$EDITOR` names a Vim-family editor.
In vi mode, **Esc** enters Normal mode, where **D** deletes from the cursor
through the end of the line. **Ctrl-D** exits from an empty prompt in either
editing mode; on a nonempty line it deletes the character under the cursor.

In Normal mode, **u** undoes the last edit and **U** restores the line before
Normal-mode editing. Use **C** to change through the end of the line, **X**
to delete backward, and **y** with a motion (for example, **yw**) to copy
text. **yy** copies the whole line, **Y** copies through the end, and **p**
or **P** puts the text after or before the cursor.

Use **f**/**F** and **t**/**T** to find a character on the line, then **;**
to repeat the find or **,** to reverse it. Counts and operators combine
(for example, **3w** or **2dw**); **.** repeats the last change on the
current line, including inserted text.

#### Shell command history

Press **Up** or **Ctrl-P** for older commands and **Down** or **Ctrl-N**
for newer commands. In vi normal mode, **k** and **j** also browse
history, and the cursor lands on the recalled command's last character.
In vi normal mode, **/** searches older entries and **?** searches newer
entries. Type part of a command, then press **Enter** to recall it for editing
or **Esc** to cancel. Use **n** to repeat an accepted search in the same
direction or **N** to reverse it. In Emacs or vi insert mode, use **Ctrl-R**
or **Ctrl-S** for incremental search.
When it exits, the shell saves the latest 100 entries in
`$XDG_STATE_HOME/switchctl/history.json`, or
`~/.local/state/switchctl/history.json` by default. A submitted command
line is recorded as typed, even if it fails or is invalid. Start the
line with a space to omit it. Credential prompts and non-interactive
commands do not add entries.

### Repeat connections to a management IP

From a connected shell, `connect HOST [USERNAME]` closes the current session
and opens the requested target. If the new connection fails, the shell is
disconnected. If there are pending changes, `connect` requires an explicit
`disconnect`; run `commit` or `abort` before disconnecting.

After a successful automatic fallback to HTTP, the shell and `command`
remember that result under `$XDG_CACHE_HOME/switchctl/http-fallback-v1/`
(`~/.cache/switchctl/http-fallback-v1/` by default). On repeat connections
to that IP, the initial public HTTPS TCP probe gets a shorter timeout.
The CLI still checks the live login surface, authenticates and checks the
device profile. The cache contains empty, private timestamp markers; it
stores no credentials or session data. Entries expire after seven days.
Explicit HTTP(S), SSH, and replay targets do not use this cache.

For bare-host shell and one-shot connections, a public LuCI landing page can
identify an OpenWrt target before web authentication. The CLI switches to SSH
using public-key authentication and a verified known host key. When it detects
OpenWrt this way, the SSH login defaults to `root`; use the command's explicit
username to select a different account. The CLI verifies the OpenWrt board over
that connection. An explicit scheme follows only that transport. Use
`ssh://[USER@]HOST[:PORT][/BRIDGE]` when LuCI is unavailable or SSH needs a
non-default port or bridge.

## Coming from Cisco IOS or IOS XE

Read commands such as `show version`, `show vlan`, and `show interfaces status`
will look familiar. [`show visual`](front-panel.md) adds a terminal view
of the switch's physical ports. The main adjustment is how you start, review,
and apply configuration changes.

`show interfaces status` includes configured LAGs on profiles that report
LAG membership. It shows the reported logical interface state when available
and leaves unknown fields blank. Numeric group IDs without a separate logical
interface identifier appear as `Po1`, `Po2`, and so on. `show port-channel
dense` shows the configured and active members.

| Task | Typical Cisco IOS / IOS XE | switchctl's EOS subset |
| --- | --- | --- |
| Start editing | `configure terminal` edits the running configuration. | `configure terminal` applies supported commands immediately; `configure session [NAME]` stages edits. |
| Review pending edits | Ordinary configuration mode has no candidate diff. | In a configuration session, `show session-config diffs` displays what the draft would change. |
| Apply or discard | Edits take effect as you enter them; `end` leaves configuration mode. | In live configuration, each command applies immediately. In a named session, `commit` applies and `abort` discards the draft. |
| Assign a management IPv4 address | On the management interface, use `ip address 192.0.2.10 255.255.255.0`. | Stage `ip address 192.0.2.10/24` or `ip address dhcp` on the management interface. Commit on profiles with a qualified writer. |
| Set a static management gateway | On a Layer 2 Catalyst with IP routing disabled, use `ip default-gateway 192.0.2.1`. | Stage `ip route 0.0.0.0/0 192.0.2.1`. DNS uses the familiar `ip name-server` spelling. |
| Save across a reboot | `copy running-config startup-config` saves the running configuration. | Live edits and session commits apply to running state. Use `write memory --apply` on profiles that can independently verify startup state. |

See the [EOS configuration-session guide](https://www.arista.com/en/um-eos/eos-configuration-sessions-overview),
the [EOS IPv4 reference](https://www.arista.com/en/um-eos/eos-ipv4), and the
[Catalyst setup guide](https://www.cisco.com/c/en/us/td/docs/switches/lan/catalyst9300/software/release/17-15/configuration_guide/sys_mgmt/b_1715_sys_mgmt_9300_cg/performing_device_setup_configuration.html)
for the native workflows.

## Where switchctl differs from EOS

- **Stale drafts are rejected.** EOS can replace running configuration with
  the session configuration. switchctl checks the original baseline against
  live state before writing. If relevant state has changed, restage from the
  current configuration. On apply, the driver writes the smallest supported
  change and verifies readback. A commit can require multiple native writes.
  If the connection drops after a write and readback is unavailable, the
  outcome is uncertain; check running state before retrying.
- **Switch capabilities determine the subset.** For example, a PVID setting
  alone cannot implement `switchport access vlan` if the profile cannot also
  enforce the required membership and admission behavior. A management
  interface name must come from a qualified profile. Timed rollback should
  only be exposed when the device can perform it even after the connection
  is lost.
- **Connection and invocation are switchctl commands.** `connect`,
  `disconnect`, and options such as `--host` belong to switchctl. The shell
  runs live commands immediately in `configure terminal`, including when
  reading commands from stdin. `switchctl command` accepts one-shot writes
  and staged `configure session` blocks. `commit --dry-run` checks live
  state without writing; in a one-shot session block, use
  `switchctl command --dry-run` with the normal final `commit`.
  Use `switchctl shell --verified-only`, `switchctl --verified-only connect HOST`,
  or `switchctl command --verified-only --host HOST ...` to exclude draft
  profiles and local replay.
  For unattended automation, use the [method/path JSON API](automation.md).
- **Pretty tables use color for addresses and operational state.** IPv4
  addresses are magenta, IPv6 addresses are bright blue, and MAC addresses
  are muted yellow, all in regular weight. CIDR prefix lengths stay
  neutral. Live links stand out; routine port IDs and configured on/off
  values stay neutral.
- **Live ports can be edited.** VLAN membership and traffic-affecting interface
  changes warn when an affected port is reported up, both on preview and on
  execution. The warning requires no acknowledgement. Profile-specific
  management, LAG, and VLAN/PVID protections still apply.
- **A session holds one resource draft.** Edit one VLAN, interface resource,
  LLDP configuration, or management IPv4 configuration at a time. Interface
  configuration, storm control, and QoS are separate resources. A session stays in memory on the
  current connection. `exit` from a submode returns to session configuration
  mode. `end` returns to the connected prompt, where `configure session NAME`
  resumes the draft. The default session name is `switchctl`.
- **VLAN creation follows the profile's requirements.** If the device
  requires a VLAN name, add `name NAME` in VLAN configuration mode before
  committing a new `vlan ID` in a configuration session. In
  `configure terminal`, `vlan ID` creates a missing VLAN immediately, using
  an EOS-style default name such as `VLAN0042` when the driver needs a name.

### Editing running configuration directly

```text
configure terminal
vlan 42
 name Guest
exit
end
```

`vlan 42` creates the VLAN if it is missing, and `name Guest` renames it
immediately. `exit` returns from the VLAN submode to global configuration;
`end` leaves configuration mode. Use `configure session` if you want to
review a draft, preview the change, or explicitly override a supported
port protection with `commit --force`.

## Selecting firmware or a configuration slot

`show boot-config` lists firmware image versions, the current image, and
the next-boot image. On a switch with native configuration slots,
`show configuration slots` lists the slots and both selections.

The trailing colon marks a complete device storage name. These names do
not take a path: `image2:` is valid; `image2:/firmware.bin` is not.
Numbered names identify selectable slots: `image1:` and `image2:` for
firmware, and `config1:` and `config2:` for startup configuration. On
devices with a single image or startup configuration, the storage names
are `image:` and `config:`, respectively. A single storage location has
no next-boot selector.

Use `boot system image2:` or `boot startup-config config2:` in global
`configure terminal` mode. `boot system` follows EOS's firmware selection
syntax, using a device slot name in place of a file path.
`boot startup-config` is a switchctl extension. Both change the selection
for a later reboot.

Standalone commands require an explicit mode:

```sh
switchctl command --host HOST --dry-run boot system image2:
switchctl command --host HOST --apply boot startup-config config2:
```

See the [boot selection support matrix](supported-devices.md#boot-selection-qualification)
for profile and firmware coverage.

## Saving startup configuration and reloading

Use `write memory --apply` or `reload --apply` from the connected shell
outside configuration mode, or run either as a standalone command:

```sh
switchctl command --host HOST --apply write memory
switchctl command --host HOST --apply reload
```

`write memory` persists running settings and lists the resources verified
in the next-boot configuration. `reload` performs a normal reboot without
implicitly saving and checks that the same switch has booted again.
See the [save and reboot support matrix](supported-devices.md#save-and-reboot-qualification)
for profile coverage.

## Upgrading firmware

`show images` lists the firmware the connected device reports, including
the running image and any known next-boot slot. Build dates are shown only
when reported. On supported OpenWrt appliances, `show images available`
checks the public release catalog from the machine running `switchctl`.
The table shows firmware version, revision, and kernel version where reported.
It reports a newer stable release for the board on the installed series
and lists any newer supported stable series separately. The catalog does
not check installed packages. Use `show images available detail` for the
package-aware Attended Sysupgrade check on the appliance. Neither check
builds or downloads a firmware image. `image-latest:` resolves within the
installed release series; `image:` is the device's firmware destination.
On connect, the interactive `switchctl` and `wifictl` shells check the
catalog in the background. If a newer release supports the connected
OpenWrt board, they display the release table after the visual or at the
next prompt after the check finishes. Press Enter at an empty prompt to
display a result without running a command.

```text
connect ssh://root@ap.example
show images
show images available
show images available detail
install source image-latest: destination image: reload
```

For a firmware file on the machine running `switchctl`, use `client:`:

```text
install source client:./sysupgrade.bin destination image: reload
```

`install ?` shows the available sources and options. `flash:` would name
persistent storage on the connected device; it is not an OpenWrt install
source. The required `reload` acknowledges that OpenWrt flashes and reboots
in one operation. The shell displays the prepared build and checksum and
warns that the connection will drop when the device reboots. Use `now reload`
to skip the confirmation prompt. Settings are kept by default; add
`reset-settings` before `reload` (or before `now`) to reset them.

Installation saves the backup as
`$XDG_DATA_HOME/switchctl/backups/switchctl-upgrade-<hostname>/YYYY-MM-DD-HH-MM/config.tar.gz`
before handing off the exact reviewed image to `sysupgrade`. The default
data directory is `~/.local/share` if `XDG_DATA_HOME` is unset or relative.
An absolute `firmware_backup_directory` in the [shared inventory](device-inventory.md#firmware-upgrade-backups)
takes precedence over that backup root.
The timestamp uses the client's local time. If the directory already
exists, the shell adds a suffix such as `-2`. The shell prints the backup directory,
reports the native handoff and disconnects. On dual-image switches, image
deployment, next-boot selection with `boot system`, and reboot are separate
operations. For machine automation and separate prepare/deploy operations,
use the [firmware API](automation.md#firmware-maintenance).

## Management IPv4

Use `show ip interface` to verify the management interface name before staging
a change. This example assumes `Vlan10` and starts from DHCP mode:

```text
configure session management
interface Vlan10
 ip address 192.0.2.10/24
 exit
ip route 0.0.0.0/0 192.0.2.1
show session-config diffs
commit --dry-run
```

Use `commit` to apply or `abort` to discard the draft. An address change
prints a reconnect advisory with the new static address or instructions
to find the DHCP lease. Use `ip address dhcp` to switch to DHCP. To replace a static default
gateway, remove the old one first with `no ip route 0.0.0.0/0 OLD_GATEWAY`.
DNS support varies by profile. See the
[management IPv4 support matrix](supported-devices.md#management-ipv4-write-qualification)
for qualified writes and limitations.

## System information and settings

EOS uses [`show version`](https://www.arista.com/en/um-eos/eos-command-line-interface-cli)
for software, serial number, MAC address, uptime, and memory, and
[`show inventory`](https://www.arista.com/en/um-eos/eos-session-management-commands)
for hardware inventory. Use `show version` for the connected profile,
`show inventory` for its chassis identity, and `show system` for the
identity, live diagnostics, and configured system settings that the
profile reports. Uptime is displayed as an elapsed duration, for example
`2d 3h 4m 5s`. `show ip interface` shows management IPv4 and its default
gateway; `show ipv6 interface` shows management IPv6 where supported.

Configuration uses `hostname NAME` and the EOS
[`snmp-server contact` and `snmp-server location` commands](https://www.arista.com/en/um-eos/eos-snmp).
Where the profile permits blank values, `no hostname`, `no snmp-server contact`,
and `no snmp-server location` clear their respective fields. These commands
change system metadata; they do not enable SNMP or change access settings.

```text
configure session site
hostname rack-switch
snmp-server location Building 1 Rack 12
snmp-server contact noc@example.test
show session-config diffs
commit --dry-run
commit
```

Use `show capabilities` for the settings available on the connected profile.

### Time synchronization

`show ntp` reports the configured time source, polling interval, and upstream
servers on qualified switches, including those that call the service SNTP.
`show ntp status` displays native last-attempt and last-update data when
reported. A past successful update does not prove the clock is synchronized now.

Stage one server edit at a time in `configure session`. Use `no ntp server HOST`
to remove the matching entry.

```text
configure session
ntp server time.example
show session-config diffs
commit --dry-run
commit
show ntp
```

An edit preserves the device's clock mode. Server limits and accepted options
depend on the profile. Use `show capabilities` to check for server writes.
For explicit activation and per-server options, use the
[Automation API](automation.md#time-synchronization).
See the [profile coverage](supported-devices.md#ntp-and-sntp).

### Remote syslog

`show logging` lists the configured remote destinations and reported forwarding
settings. Use `logging host HOST` in global configuration mode to configure
one collector. OpenWrt enables forwarding as part of the change; on GS308T
enable Server Log in the switch's web UI first. Use `no logging host HOST` to remove
that collector without changing the global forwarding setting.

```text
configure session
logging host collector.example
show session-config diffs
commit --dry-run
commit
show logging
```

The host is a bare IP address or DNS name without a trailing dot, subject to
profile support. An existing different host must be removed explicitly.
Configurations with
multiple destinations are read-only. A new destination uses native severity
behavior. The physical switch sends the logs directly to the collector.
See [Automation API v1](automation.md#remote-syslog) for typed reads and writes.

### Native SNMPv3 on TRENDnet TEG-3102WS

`show snmp` reports the native agent's state, engine ID, users, group
memberships, access rules, views, and community and notification-target counts.
It omits passphrases and community strings.

On the TEG-3102WS v1.0R stock web profile (`v1.00.16`, protocol `v3.01.347`),
provision a new read-only SNMPv3 account over verified HTTPS using an existing
read view. Supply
the two distinct alphanumeric passphrases through the switchctl process
environment: 8–32 characters for authentication and 8–40 for privacy.

```text
show snmp
configure session monitoring
snmp-server group monitor v3 priv read iso
snmp-server user labpoll monitor v3 auth sha env:NATIVE_SNMP_AUTH priv aes env:NATIVE_SNMP_PRIV
show session-config diffs
commit --dry-run
abort
```

Use `commit` in place of `abort` to apply an approved change to running
configuration. The driver verifies the user, group membership, and read-only
access through the native web interface. If the agent is disabled, the driver
enables it last and only when there is no existing user, group, access rule,
community, or notification target to activate. The view must already exist
with an included subtree; `iso` is an example, not a built-in assumption.
The stock REST API has no conditional SNMP write in the qualified protocol;
avoid editing SNMP through another management session during commit.

This provisioning path is fixture-qualified and excluded by `--verified-only`.
The switch uses native SHA-1 authentication and AES-128 privacy. This is
separate from `switchctl-snmpd`, which uses SHA-256/AES-128. A native web
readback verifies configuration, not SNMP packet interoperability or startup
persistence.

### Port descriptions

On the matched TRENDnet TEG/TPE-3102WS web profile, stage a description under
`interface PORT`. Description-only edits on ordinary ports don't require
`--force` and don't issue a live-traffic warning. To edit a description on a
standalone management uplink, pass `--force` explicitly to each check and
apply:

```text
configure session label
interface 8
 description uplink Core
 exit
commit --dry-run --force
commit --force
```

For a one-shot edit, use `switchctl command --force --host HOST interface 8
description "uplink Core"`; add `--dry-run` to preview. The override is
fixture-tested and excluded by `--verified-only`. It doesn't bypass LAG,
VLAN membership, or readback validation.

On the stock TEG-3102WS `v1.00.16`, select `interface t1` through `interface t8`
in a configuration session to stage `description TEXT` or `no description`.
Preview with `commit --dry-run` and apply with `commit`. Only descriptions
can be staged in that submode. The slot must be disabled and memberless;
`--force` cannot override that requirement and `--verified-only` excludes
these writes.

On the TEG-3284WS `1.00.003`, select a configured LAG by its logical ID,
for example `interface po1`. `description TEXT` sets the trailing
`lag.desc-TEXT` field on all configured member ports; `no description`
removes that field. `commit --dry-run` shows the member port description
edits. `show interfaces description` only shows a LAG description when
every member has the same nonempty suffix value. Port descriptions must
still fit 32 characters. These writes are excluded by `--verified-only`.

On the GS324T `1.0.0.43`, select `interface l1` through `interface l8` in a
configuration session for `description TEXT` or `no description`. Preview
with `commit --dry-run` and apply with `commit`. This edits the native
LAG description without changing its name or membership. Applies are
fixture-tested and excluded by `--verified-only`.

## Layer 2 services

Use `show capabilities` to see what the connected switch exposes. The
stock TRENDnet profiles support the commands below where indicated by the
connected profile. NETGEAR GS308T also supports global IGMP enable/disable.
`--verified-only` excludes the fixture-tested writes that are awaiting hardware
qualification. The connected profile's port, LAG and session IDs are used as-is.

| Read | Configuration command | Mode |
| --- | --- | --- |
| `show lldp configuration` | `lldp run`, `no lldp run`, `lldp timer SECONDS`, `lldp hold-multiplier COUNT` | Global |
| `show storm-control` | `storm-control CLASS level kbps RATE`, `no storm-control CLASS` | Physical interface |
| `show interfaces switchport` | `switchport isolated`, `no switchport isolated` | Physical interface |
| `show qos interfaces` | `qos cos PRIORITY`, `qos trust enable`, `no qos trust` | Physical interface |
| `show spanning-tree configuration` | `spanning-tree mode {rstp\|mstp\|none}`, `spanning-tree priority N`, `spanning-tree hello-time SECONDS` | Global; MSTP, priority, and timer settings require supporting profiles. Qualified maintenance profiles accept `expected-live-ports PORTS` on mode commands. |
| `show spanning-tree ports configuration` | `spanning-tree cost COST`, `spanning-tree port-priority N`, `spanning-tree portfast edge`, `spanning-tree link-type {point-to-point\|shared\|auto}` | Physical interface |
| `show spanning-tree bpdu-passthrough` | `[no] spanning-tree bpdu-passthrough [expected-live-ports PORTS]` | Global targets all physical ports; interface mode targets one. Spanning tree must be disabled. Omit the live-port list to require all physical links down. |
| `show loop-protection configuration` | `[no] loop-protection enable` | Global |
| `show port-channel configuration` | `port-channel ID mode {static\|lacp} members PORTS`, `no port-channel ID`, `lacp system-priority N`, `lacp load-balance POLICY` | Global |
| `show port-channel configuration` | `lacp timeout {long\|short}` | Physical interface |
| `show ip igmp snooping configuration` / `show mld snooping` | `[no] ip igmp snooping [vlan ID]`, `[no] mld snooping [vlan ID]` | Global |
| `show ip igmp snooping fast-leave` / `show mld snooping fast-leave` | `[no] ip igmp snooping fast-leave`, `[no] mld snooping fast-leave` | Physical interface |
| `show ip dhcp snooping` | `[no] ip dhcp snooping [vlan ID\|mac verification]`, `[no] ip dhcp snooping trust` | Global; trust is per interface |
| `show monitor session` | `monitor session ID source PORTS [rx\|tx\|both]`, `monitor session ID destination PORT`, `no monitor session ID` | Global |
| `show poe` | `poe disabled`, `no poe disabled`, `poe limit WATTS watts`, `poe priority {low\|medium\|high\|critical}` | Physical PoE interface |
| `show qos configuration` | `[no] qos global enable`, `qos global trust MODE`, `qos global scheduler MODE` | Global |
| `show spanning-tree mst configuration` | `spanning-tree mst configuration name NAME`, `... revision N`, `... instance ID vlan VLANS [priority N]`, `no spanning-tree mst configuration instance ID` | Global |
| `show ip arp inspection` | `[no] ip arp inspection vlan ID`, `[no] ip arp inspection trust`, `ip arp inspection validate FIELDS` | Global; trust is per interface |

For example:

```text
configure session storm-rates
interface 4
 storm-control broadcast level kbps 320
 storm-control unknown-unicast level kbps 640
show session-config diffs
commit --dry-run
commit
```

Reuse the switch's port IDs. Storm control meters ingress in kbps; the
classes are `broadcast`, `unknown-multicast`, and `unknown-unicast`. The
`hold-multiplier` extension configures the multiplier of the advertisement
interval. `qos cos` changes default CoS (0–7). `qos trust enable` makes the
port use the configured global trust mode; `no qos trust` disables trust on
that port. Read neighbor, spanning-tree, aggregation, and loop
state with `show lldp neighbors [detail]`, `show spanning-tree`,
`show port-channel dense`, and `show loop-protection` where available.
On the GS324T, `show port-channel dense` includes the vendor's LAG name.
`show interfaces description` lists the logical LAG interfaces by ID with
their descriptions alongside the physical ports.
`show lldp local-info` reports the local chassis ID and system capabilities.
`show jumbo-frames` reports a switch-wide Ethernet frame limit on supporting
switches. It is separate from an interface L2 MTU.
On the matched TEG-3102WS stock profile, `spanning-tree mode rstp` and
`spanning-tree mode mstp` select and enable either protocol. To switch
protocols, first commit `spanning-tree mode none`; the MSTP region must be
the default and there must be no configured instances. On
TEG-3284WS firmware `1.00.003` / boot `2.00.001`, it enables an existing
RSTP selection. The shell requires a quiescent topology; use `commit --dry-run`
to check the connected switch. The typed API also supports explicitly
confirming live ports during [a maintenance window with local recovery access](adr/0019-trendnet-rstp-enablement.md).
Fixed-slot port channels require the full member
list in one candidate. A new mirror session requires a source and destination
in the same session. QoS scheduling, MSTP region and instance edits, and PoE
settings retain their native scope and hardware limits. See
[driver coverage and evidence](adr/0013-layer2-cross-driver-qualification.md).

## Interface traffic counters

`show interfaces counters` displays the device's original good/bad packet
totals and, where reported, a breakdown of octets and packet classes.
`show interfaces counters errors` displays separate inbound and outbound
errors, or the native bad-packet totals under their own labels on profiles
with only those counters. `show interfaces counters discards` is available
where the driver supplies separate discard totals. A dash means the driver
did not report that counter. These commands fetch one snapshot on demand.
Throughput, packet rates, and utilization require successive samples.

## Existing switchctl commands

The TL-SG108E supports the one-shot commands `vlan dot1q enable` and
`vlan dot1q disable`. See the [802.1Q mode prerequisites](automation.md#tp-link-vlan-and-interface-writes)
before changing the switch-wide mode.

`show pending` still displays a staged draft. One-shot shortcuts such as
`vlan rename ID NAME` still work. `tagged ports`,
`untagged ports`, `switchport pvid`, and `switchport accept-frame` are
switchctl extensions for profiles that expose those controls.
