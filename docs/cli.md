# CLI reference: an Arista EOS subset

**lanctl** — https://github.com/cavanaug/lancontrol — uses
[Arista EOS](https://www.arista.com/en/um-eos/eos-command-line-interface-cli)
as the reference for its connected shell and `lanctl command`. A supported
command should follow EOS syntax, mode, and behavior as closely as the target
switch allows. Each switch profile exposes the operations it can verify.
Use `?` and `show capabilities` in the connected shell for the grouped list
of available commands and edits. `show capabilities all` compares the
connected profile against EOS-style commands and operations implemented by
at least one driver. A vendor UI menu item does not create a new row.
Reads, configuration changes, and previews are listed separately.

| Status | Meaning |
| --- | --- |
| **Available (vX.Y.Z)** | Supported on this connection. The version is the first named lanctl source version supporting that operation on the profile. |
| **Available (?)** | Supported on this connection; the introduction is untraced or newer than the last named source version. |
| **FW_Unsupported** | The exact stock firmware was confirmed not to support the operation. |
| **Unavailable** | Lancontrol has not implemented this operation for the profile; it could be added later. A connection, login, or read failure is not this status. |
| **Unknown** | Evidence is missing, or an existing implementation is not bound on this connection (for example under `--verified-only`). |

The full view reports profile support even while in configuration mode;
operational-only commands such as `reload` still require leaving that mode.
The [Automation API](automation.md) continues to expose capability booleans.

See the [shell walkthrough](../README.md#stage-and-commit-changes) and
[stateless command examples](../README.md#run-a-stateless-command).

Set `LANCONTROL_USERNAME` for the default login in the shell and one-shot
commands. An explicit username in `connect HOST USERNAME`, the `--username`
flag for `lanctl command`, or an SSH URL takes precedence.
Set `LANCONTROL_PASSWORD` for password-authenticated web connections.
See [Shared device inventory](device-inventory.md) for aliases and saved
web passwords.

On stock TRENDnet TEG-3284WS, adding tagged membership to a protected port
that isn't already in the VLAN raises a warning. Other VLAN or port changes
on listed ports require `commit --force` in the connected shell.
Preview using `commit --dry-run --force` to check the same operation.

### Network debug logs

Put `--debug LEVEL` before the command to troubleshoot a device connection,
including in the shell, one-shot mode, or Automation API.

```sh
lanctl --debug 2 api get /ntp --host switch.example
lanctl --debug 3 --debug-output stderr api get /ntp --host switch.example
lanctl --debug 2 --debug-output ./debug-logs shell
lanctl --debug 3 command --host ssh://ap.example show wlans
lanctl --debug 2 --debug-output stderr command --host AP --verified-only show running-config section vlan
```

| Level | What is logged |
| --- | --- |
| `1` | Connection attempts, selected driver, qualified model and revisions, and failures |
| `2` | Also completed device HTTP requests and SSH operations, with a short purpose and timing |
| `3` | Also HTTP redirects, retries, and transport fallback |
| `4` | Also HTTP DNS, TCP, and TLS timing and per-request connection acquisition and reuse |

By default, each invocation with `--debug` creates a private, timestamped file in
`$XDG_STATE_HOME/lancontrol/logs/`, falling back to
`~/.local/state/lancontrol/logs/`. Use `--debug-output DIRECTORY` to write
the file there instead, or `--debug-output stderr` to stream the log without
creating a file. Put both debug options before the command. In file mode,
the path is printed to stderr. JSON and JSON Lines stay on stdout.

Each line begins with severity (`ERROR`, `WARN`, `INFO`, or `DEBUG`) and
local time in 24-hour `HH:mm:ss` format. Severity is separate from the
`--debug` verbosity setting. On interactive stderr, severity is colored
unless `NO_COLOR` is set to a nonempty value or `TERM` is `dumb`. Files and
redirected stderr use plain text.

Network lines combine the protocol and action in the third column, such as
`ssh/command`, `http/post`, or `https/get`, followed by a description of
up to 25 characters, such as `Read NTP`, and result details.
Device discovery summaries leave the transport column blank.
Network logs omit target hostnames and addresses. HTTP lines show
the relative URL. Only validated, non-secret query selectors are included,
such as `?p=2` on the GS324T LAG membership page. Logs omit credentials,
tokens, headers, payloads, raw SSH
transcripts, and device-generated backup filenames.
For Aruba Instant, level 2 records each native CLI command sent over the SSH
session, with its outcome and timing. Fixed syntax such as `show version` and
`commit apply no-save` is shown verbatim. Dynamic arguments and filter text
are omitted (`<args>` and `<filter>`), and an unrecognized command is logged
as `<unclassified>`. No echoed input, prompt, response or configuration body
is part of the trace. Level 1 also shows connection and reconnect events and
failed command attempts.

OpenWrt traces also include a `command` field. Known fixed commands such as
`ubus call system board` appear in full. Recognized commands with dynamic
arguments or inline programs show `<args>` or `<script>`; other compound
operations show `<shell script>`. Transactions show `exec sh -s` without
the script sent on stdin.

### Table output

The shell defaults to `pretty` on a terminal, with bordered tables,
right-aligned numbers, and color for selected addresses, interfaces, and
status values. Use `--output simple` to force the classic plain column layout.
One-shot `command` invocations default to `simple` and can opt in to `pretty`.
Text values keep any quotes they contain and display control characters as
escapes.

```sh
lanctl shell --output simple
lanctl command --output pretty --host switch.example show mac address-table
```

Pretty tables use standard Unicode and do not require a Nerd Font. Set
`NO_COLOR=1` to disable ANSI styling. On narrow terminals, wide tables
stack labeled fields for each record. IPv4 addresses are magenta, IPv6
addresses are bright blue, and MAC addresses are muted yellow. CIDR prefix
lengths, routine port IDs, and configured on/off values stay neutral.
Redirected output and `TERM=dumb`
use the plain layout. This option affects tables only; use
`lanctl api get /bridge/fdb --host switch.example` for the typed JSON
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
`$XDG_STATE_HOME/lanctl/history.json`, or
`~/.local/state/lanctl/history.json` by default. A submitted command
line is recorded as typed, even if it fails or is invalid. Start the
line with a space to omit it. Credential prompts and non-interactive
commands do not add entries.

### Repeat connections to a management IP

From a connected shell, `connect HOST [USERNAME]` closes the current session
and opens the requested target. If the new connection fails, the shell is
disconnected. Finish or abort an open configuration session before
connecting to another device.

After a successful automatic fallback to HTTP, the shell and `command`
remember that result under `$XDG_CACHE_HOME/lanctl/http-fallback-v1/`
(`~/.cache/lanctl/http-fallback-v1/` by default). On repeat connections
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

| Task | Typical Cisco IOS / IOS XE | lanctl's EOS subset |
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

## Where lanctl differs from EOS

See [Variances from Arista EOS](eos-variances.md) for syntax, output, and
behavior differences, the device or workflow constraint behind each one,
and the EOS convention retained where possible.

### Inspecting the running configuration

Use `show running-config` in the connected shell, or run it as a one-shot
command:

```sh
lanctl command --host switch.example show running-config
```

The view starts with comment lines identifying the vendor, model, and available
hardware, firmware, and bootloader revisions. It reads live settings through
the connected driver and shows VLAN definitions and names, interface descriptions
and administrative state, qualified access VLAN assignments, management IPv4
settings, and available EOS representations of system metadata, LLDP, spanning
tree, time servers, remote logging, and mirroring. On qualified writable
profiles it also shows supported PoE,
port CoS, IGMP and DHCP snooping, and ARP inspection settings. Operational
data such as link status and acquired DHCP addresses are excluded. Staged
changes are shown separately by `show session-config diffs`.

The management interface contains `ip address dhcp` or its configured static
address. A reported management VLAN uses `interface Vlan<ID>`; `interface
management` is the label for a device-wide IP setting without a reported
interface binding. The TL-SG108E still accepts its older `management` label
when staging or comparing an IP setting. A reported mode without an address
command, such as BOOTP, appears in a comment. NTP client mode, polling
interval, and native peer details appear in comments when reported.
Representable unicast peers also use EOS `ntp server` lines, even on read-only
profiles. Copy checks matching `ntp server` lines; it does not apply NTP edits
or interpret the comments as settings.

LAG membership comes from the configured member list. Static groups with
representable numeric IDs use EOS `channel-group … mode on` under the member
interfaces. The GS324T `1.0.0.43` / boot `B1.0.0.5` uses
`channel-group … mode active` for LACP, mapping native slots `l1`–`l8` to
EOS groups 1–8. A live capture verified `l2`; the operator approved the
same role for the other LACP slots on this profile. Qualified TRENDnet REST
profiles with a single LACP mode that initiates negotiation also use
`mode active`. TRENDnet TEG-3182WS and TEG-3284WS `1.00.003` use the reported
active or passive role. Groups with an unknown role show their configured
ports in a comment. File copy can check matching `channel-group` lines;
LAG edits are outside its write scope.

This is a partial configuration view. Switch port identifiers are reported
using the connected profile's labels. A device label or VLAN name containing
spaces remains available in `show system` or `show vlan` and is omitted
from the configuration view. VLAN egress membership and a PVID alone do not
establish an EOS access or trunk mode. Where qualified, the interface stanza
uses `switchport mode trunk`, `switchport trunk native vlan`, and
`switchport trunk allowed vlan`. Otherwise the VLAN port settings are omitted,
not printed as reference values. A port with multiple
untagged VLANs is flagged in a `! WARNING:` line, and its other settings
are still shown. Use `show vlan` and `show interfaces switchport` for the
native membership and PVID.

### Inspecting the saved startup configuration

`show startup-config` reads the independently verified next-boot
configuration. The output is labeled partial: it shows saved VLAN IDs and
names where qualified, and warns about multiple saved untagged memberships.
It does not convert saved membership or PVID values into access or trunk
commands. On a switch with configuration slots, the view names the slot.

The command is available on the NETGEAR GS308T (`1.0.5.12`, boot `1.0.0.1`)
and TRENDnet TEG-3284WS (`1.00.003`, boot `2.00.001`). The TRENDnet's current
and next configuration slots must match. A profile without a qualified
reader reports that startup configuration reading is unsupported. The
command does not save changes or substitute live settings.

### Merging a local configuration file

On profiles with a native change-set writer, `copy client:PATH running-config`
merges settings from a local `lanctl` backup. Start with an export; the
merged settings use EOS stanzas. In the connected shell, use:

```text
copy running-config client:./switch.cfg
copy client:./switch.cfg running-config --dry-run
copy client:./switch.cfg running-config --apply
```

For a one-shot invocation, use
`lanctl command --host HOST copy client:./switch.cfg running-config --dry-run`.
Choose exactly one of `--dry-run` and `--apply`. Preview lists line numbers and
before/after values. Apply previews the complete file again, checks that
baseline under the driver's apply lock, and verifies each change. Settings
omitted from the file stay as they are. Copy does not invoke a startup save;
some profiles persist particular settings automatically.
When copy reports no changes, only the settings specified by configuration
commands were compared; omitted settings were not checked.

Copy uses only the operations and fields qualified for the destination's
native batch writer. For example, copying to a GS308T or TEG-3284WS checks
readable interface settings for equality rather than sending them to the
VLAN-only batch. OpenWrt's syslog batch likewise does not write VLAN or
interface settings. A separate single-command writer does not expand copy
scope. Copy reports unmatched or unrecognized lines by number and refuses
apply before writing. When a file combines comparisons with changes, the
driver must be able to recheck those settings under its write lock; if not,
copy refuses the mixed apply. A device error during apply
can still leave some changes in place;
the result identifies the steps that were verified or remain uncertain.

The SG2008 JetStream replay fixture verifies export and restore of VLAN
names, physical interface descriptions, administrative state, and explicit
trunk allowed VLAN lists, including an unchanged second apply. On this
replay, copy accepts a complete trunk stanza on an equivalent physical port
with the same native VLAN. It adds and removes tagged memberships without
changing PVID, admission, or untagged memberships. Native VLAN changes and
direct editing with these trunk commands are not qualified. Copy rejects
files that mix these stanzas with the legacy per-VLAN `tagged ports` syntax.
This is fixture coverage only, not network or hardware support.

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
`end` leaves configuration mode. Live edits also apply when commands come
from stdin. Use `configure session` if you want to
review a draft, preview the change, or explicitly override a supported
port protection with `commit --force`.

On profiles with native batch support for port administrative state, use
`shutdown` or `no shutdown` in the physical interface submode. A
configuration session stages that change separately from switchport edits.
Port protections still apply; `commit --force` is unavailable for this edit.

### Moving an access port to another VLAN

On the TEG-3102WS `v1.0R` / `v1.00.16`, move a physical port with a single
untagged VLAN and matching PVID to another existing, eligible VLAN:

```text
configure session
interface 4
 switchport access vlan 300
commit --dry-run
commit
```

The driver adds the destination membership, changes the PVID, and removes
the source membership, verifying native readback. The edit preserves the
port's admission and ingress filtering. It rejects tagged or ambiguous
membership and protected ports or VLANs rather than converting them to
access mode. `configure terminal` applies the same edit immediately.

To preview the same change in one shot, pass a complete staged block:

```sh
lanctl command --host HOST --dry-run 'configure session
interface 4
 switchport access vlan 300
exit
commit'
```

The exact profile's access VLAN path is operator-attested and available with
`--verified-only`. With that flag, the driver's change set accepts access VLAN
edits only; other fixture-qualified batch operations remain excluded.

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
`boot startup-config` is a lanctl extension. Both change the selection
for a later reboot.

For a one-shot preview or apply, use the [boot selection API](automation.md#next-boot-selection) with an explicit mutation mode.

See the [boot selection support matrix](supported-devices.md#boot-selection-qualification)
for profile and firmware coverage.

## Saving startup configuration and reloading

Use `write memory --apply` or `reload --apply` from the connected shell
outside configuration mode, or run either as a standalone command:

```sh
lanctl command --host HOST write memory --apply
lanctl command --host HOST reload --apply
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
checks the public release catalog from the machine running `lanctl`.
The table shows firmware version, revision, and kernel version where reported.
It reports a newer stable release for the board on the installed series
and lists any newer supported stable series separately. The catalog does
not check installed packages. Use `show images available detail` for the
package-aware Attended Sysupgrade check on the appliance. Neither check
builds or downloads a firmware image. `image-latest:` resolves within the
installed release series; `image:` is the device's firmware destination.
Run `show images available` explicitly from the connected shell to
check the catalog.

```text
connect ssh://root@ap.example
show images
show images available
show images available detail
install source image-latest: destination image: reload
```

For a firmware file on the machine running `lanctl`, use `client:`:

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
a private local directory named for the device and timestamp
before handing off the exact reviewed image to `sysupgrade`.
An absolute `firmware_backup_directory` in the [shared inventory](device-inventory.md#firmware-upgrade-backups)
selects the parent directory for these backups.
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

Stage one server edit at a time in `configure session`. Use
`ntp server HOST version N` to specify a version on profiles that can set it,
and `no ntp server HOST` to remove the matching entry. The same forms are
available as one-shot edits.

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
one collector, or `logging host HOST add PORT protocol udp` on profiles that
support an explicit UDP destination port. The older `logging host HOST port
PORT` spelling remains an alias. OpenWrt enables forwarding as part of the
change; on GS308T enable Server Log in the switch's web UI first. Use
`no logging host HOST` to remove that collector without changing the global
forwarding setting.

```text
configure session
logging host collector.example add 5140 protocol udp
show session-config diffs
commit --dry-run
commit
show logging
```

The host is a bare IP address or DNS name without a trailing dot, subject to
profile support. An existing destination must be removed explicitly to change
its host or port. Configurations with multiple destinations are read-only.
A new destination uses native severity behavior. The switch sends the logs
directly to the collector.
See [Automation API v1](automation.md#remote-syslog) for typed reads and writes.

### Copper cable diagnostics

From the connected shell, run a cable diagnostic on one enabled, idle copper
port using the port identifier from `show interfaces status`:

```text
test l1 cable base-t interfaces Ethernet 7 --apply
```

For a one-shot command, use
`lanctl command --host switch.example test l1 cable base-t interfaces 7 --apply`.
`test cable interface 7` remains an alias. The action requires `--apply` and
cannot be staged or previewed. The result shows the firmware's reported
cable status, distances, and pair details when available.

### Native SNMPv3 on TRENDnet TEG-3102WS

`show snmp` reports the native agent's state, engine ID, users, group
memberships, access rules, views, and community and notification-target counts.
It omits passphrases and community strings.

On the TEG-3102WS v1.0R stock web profile (`v1.00.16`, protocol `v3.01.347`),
provision a new read-only SNMPv3 account over verified HTTPS using an existing
read view. Supply
the two distinct alphanumeric passphrases through the lanctl process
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
separate from `lanctl-snmpd`, which uses SHA-256/AES-128. A native web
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

For a one-shot edit, use `lanctl api patch /interfaces/8 --host HOST
--force --dry-run -d '{"description":"uplink Core"}'`. To apply the reviewed
change, replace `--dry-run` with `--apply`. The override is fixture-tested and excluded by `--verified-only`. It doesn't bypass LAG,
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
| `show loop-protection configuration` | `[no] loop-protection enable` or `loop-protection mode {disabled\|detection\|prevention}` on mode-aware profiles | Global |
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

Staged MLD edits also accept the full `[no] ipv6 mld snooping` spelling
shown in the running configuration, including in a one-shot session block.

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
`show spanning-tree` uses [EOS role and state terms](https://www.arista.com/en/um-eos/eos-spanning-tree-protocol),
such as `root`, `designated`, `forwarding`, and `discarding`, wherever the
driver has port-level spanning-tree data. The typed API retains the switch's
reported role and state strings.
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
in the same session. The TRENDnet EdgeSmart `1.01.020` profiles reject
`no monitor session ID`: it means clear, not disable. Use
`PATCH /mirror-sessions/{id}` with `{"enabled":false}` to disable mirroring
without clearing the destination or source mask.
QoS scheduling, MSTP region and instance edits, and PoE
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

## Existing lanctl commands

The TL-SG108E supports the one-shot commands `vlan dot1q enable` and
`vlan dot1q disable`. See the [802.1Q mode prerequisites](automation.md#tp-link-vlan-and-interface-writes)
before changing the switch-wide mode. `vlan rename ID NAME` is also available
as a one-shot shortcut on profiles with a VLAN writer.

```sh
lanctl command --host HOST vlan dot1q enable --dry-run
lanctl command --host HOST vlan rename 42 Lab --dry-run
```

Omit `--dry-run` to apply and verify the change. These shortcuts are not
staged block commands. To stage a rename, use `vlan ID` followed by
`name NAME` in a configuration session.

`show pending` still displays a staged draft. `tagged ports`, `switchport pvid`,
and `switchport accept-frame` are lanctl extensions for profiles that expose
those controls. `show vlan` uses the EOS `VLAN`, `Name`, `Status`, and
`Ports` columns across drivers. Ports combine reported tagged and untagged
members; `-` means the driver did not report a VLAN status. Use the VLAN
API or `show visual vlan all` (where supported) for tagging details. The
`untagged ports` edit command has been removed.
