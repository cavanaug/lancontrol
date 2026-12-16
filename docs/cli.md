# CLI reference: an Arista EOS subset

**switchctl** — https://github.com/cavanaug/switchctl — uses
[Arista EOS](https://www.arista.com/en/um-eos/eos-command-line-interface-cli)
as the reference for its connected shell and `switchctl command`. A supported
command should follow EOS syntax, mode, and behavior as closely as the target
switch allows. Each switch profile exposes the operations it can verify.
Use `?` and `show capabilities` in the connected shell to see what's available.

See the [shell walkthrough](../README.md#stage-and-commit-changes) and
[stateless command examples](../README.md#run-a-stateless-command).

### Shell command history

Press **Up** or **Down** in Emacs editing mode, or **Esc** followed by **k**
or **j** in vi mode, to browse commands from this and previous sessions.
When it exits, the shell saves the latest 100 entries in
`$XDG_STATE_HOME/switchctl/history.json`, or
`~/.local/state/switchctl/history.json` by default. Credential prompts and
non-interactive commands do not add entries.

### Repeat connections to a management IP

After a successful automatic fallback to HTTP, the shell and `command`
remember that result under `$XDG_CACHE_HOME/switchctl/http-fallback-v1/`
(`~/.cache/switchctl/http-fallback-v1/` by default). On repeat connections
to that IP, the initial public HTTPS TCP probe gets a shorter timeout.
The CLI still checks the live login surface, authenticates and checks the
device profile. The cache contains empty, private timestamp markers; it
stores no credentials or session data. Entries expire after seven days.
Explicit HTTP(S), SSH, Telnet, and replay targets do not use this cache.

For bare-host shell and one-shot connections, a public LuCI landing page can
identify an OpenWrt target before web authentication. The CLI switches to SSH
using public-key authentication and a verified known host key; it verifies
the OpenWrt board over that connection. An explicit scheme follows only that
transport. Use `ssh://[USER@]HOST[:PORT][/BRIDGE]` when LuCI is unavailable
or SSH needs a non-default port or bridge.

## Coming from Cisco IOS or IOS XE

Read commands such as `show version`, `show vlan`, and `show interfaces status`
will look familiar. [`show visual`](front-panel.md) adds a terminal view
of the switch's physical ports. The main adjustment is how you start, review,
and apply configuration changes.

| Task | Typical Cisco IOS / IOS XE | switchctl's EOS subset |
| --- | --- | --- |
| Start editing | `configure terminal` edits the running configuration. | `configure session [NAME]` stages edits without changing the switch. |
| Review pending edits | Ordinary configuration mode has no candidate diff. | `show session-config diffs` displays what the draft would change. |
| Apply or discard | Edits take effect as you enter them; `end` leaves configuration mode. | `commit` applies from within the session; `abort` discards the draft. Leaving a configuration submode does not apply anything. |
| Assign a management IPv4 address | On the management interface, use `ip address 192.0.2.10 255.255.255.0`. | Stage `ip address 192.0.2.10/24` or `ip address dhcp` on the management interface. IPv4 changes are preview-only. |
| Set a static management gateway | On a Layer 2 Catalyst with IP routing disabled, use `ip default-gateway 192.0.2.1`. | Stage `ip route 0.0.0.0/0 192.0.2.1`. DNS uses the familiar `ip name-server` spelling. |
| Save across a reboot | `copy running-config startup-config` saves the running configuration. | `commit` applies and verifies running state. Persistence depends on the switch; switchctl does not currently expose a separate save command. |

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
  and `switchctl command` run the same configuration commands in order.
  `commit --dry-run` checks live state without writing; in a one-shot block,
  use `switchctl command --dry-run` with the normal final `commit`.
  Use `switchctl shell --verified-only`, `switchctl --verified-only connect HOST`,
  or `switchctl command --verified-only --host HOST ...` to exclude draft
  profiles and local replay.
  The [typed JSON API](automation.md) is the contract for unattended automation.
- **A session holds one resource draft.** Edit one VLAN, physical port, or
  the management IPv4 settings at a time. A session stays in memory on the
  current connection. `exit` from a submode returns to session configuration
  mode. `end` returns to the connected prompt, where `configure session NAME`
  resumes the draft. The default session name is `switchctl`.
- **VLAN creation follows the profile's requirements.** If the device
  requires a VLAN name, add `name NAME` in VLAN configuration mode before
  committing a new `vlan ID`.

## Management IPv4 on GS308T web

Use `show ip interface` to verify the management interface name before staging
a change. This example assumes `Vlan10` and starts from DHCP mode:

```text
configure session management
interface Vlan10
 ip address 192.0.2.10/24
 exit
ip route 0.0.0.0/0 192.0.2.1
ip name-server 192.0.2.53
show session-config diffs
commit --dry-run
abort
```

Use `ip address dhcp` to preview DHCP mode. To replace a static default
gateway, remove the old one first with `no ip route 0.0.0.0/0 OLD_GATEWAY`.
Use `no ip name-server ADDRESS` to remove a configured IPv4 DNS server.
Applying management IPv4 changes is unavailable until the profile's write
and post-change verification behavior is qualified.

## Existing switchctl commands

The shell still accepts the old staged `configure terminal` workflow, which
requires `end` before `commit`. This differs from immediate live editing
under the same command in IOS and EOS. The old `show pending` command and
one-shot shortcuts such as `vlan rename ID NAME` still work. `tagged ports`,
`untagged ports`, `switchport pvid`, and `switchport accept-frame` are
switchctl extensions for profiles that expose those controls.
