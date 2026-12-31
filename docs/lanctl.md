# lanctl

Lancontrol's operator command uses the services qualified on a connection.
An inventory entry only needs to identify the management endpoint and, if
applicable, the login provider. It need not say whether the endpoint is a
switch, access point, or both.

```text
lanctl connect edge
lanctl connect hall
lanctl command --host hall show running-config sanitized
```

Run `?` after connecting to see the commands available on that connection.
The EOS-style `vlan` and `interface` stanzas and Catalyst-style `radio` and
`wlan` stanzas retain their own semantics. A WLAN's VLAN assignment is not
an instruction to create a bridge VLAN or change uplink membership.

## Aruba SSH reconnect

On Linux and macOS, the AP-515 console uses local OpenSSH; shell reconnect
requires its `KnownHostsCommand` support. On Windows, the password console
uses Lancontrol's in-process SSH client and requests a terminal on the AP.
It does not require `ssh.exe` or a local terminal for authentication.
OpenWrt still uses `ssh.exe` on Windows for key-authenticated shell streams.

Both paths verify the AP's key before requesting a password. On reconnect,
Lancontrol also checks the key from the original session, then verifies the
AP identity, firmware, and operating mode before reuse. Both CLI domains
continue to share one connection.

If the SSH connection drops, the shell retries only `show interfaces status`
and `show wlans`, once. It never replays a write or another interrupted
command. The next device command reconnects if necessary. A retained local
draft can be inspected with `show pending` or discarded with `abort` even
when the device is unreachable. If a write was interrupted, verify current
state before trying it again. One-shot commands and API requests do not use
shell reconnect.

## Visual panels

`show visual` requires a pane name and displays nothing without one. Use `?`
to discover the panes supported on the current connection. The management
hostname or address stays in the prompt instead of the panes.
On shell connect, `lanctl` automatically shows the ports pane if supported.

| Command | Panel title | Shows |
| --- | --- | --- |
| `show visual ports` | `Visual-Ports` | Ethernet ports and link status |
| `show visual poe` | `Visual-PoE` | PoE-capable jacks, live power draw, and port ratings |
| `show visual wireless` | `Visual-Wireless` | Radios, WLANs, and station counts where reported |
| `show visual vlan` | `Visual-VLAN` | Untagged VLANs on each port |
| `show visual vlan all` | `Visual-VLAN All` | Tagged and untagged VLANs on each port |
| `show visual lag` | `Visual-LAG` | Configured link aggregation members |

The older `show visual lagg` spelling still works in `lanctl`.

## Configuration and backups

`show running-config` combines the live configuration supplied by the
connection's supported readers. It is for inspection, not an import file.
`sanitized` does not read Wi-Fi passphrases. With a configured backup key, the default protects them. Without one,
plaintext display requires a terminal. An explicit `plaintext` request
also requires confirmation. Unmapped settings
are not invented; a device with both kinds of services can still have gaps
in the set of configuration fields we can read.

Select the running configuration you want to inspect:

| Command | Output |
| --- | --- |
| `show running-config interfaces` | All mapped wired interface stanzas |
| `show running-config interfaces 1/0/1` | One interface, by its rendered port ID |
| `show running-config section vlan 42` | Wired statements beginning with `vlan 42`; matching child statements retain their parent stanza |
| `show running-config wlan sanitized` | All WLAN stanzas, without keys |
| `show running-config wlan "Guest WiFi" sanitized` | WLAN stanzas matching the exact, case-sensitive SSID, without keys |
| `show running-config wlan "Guest WiFi" --key-profile migration` | Encrypted credentials for that exact SSID on OpenWrt profiles with a scoped credential reader |

Use `wlan -- SSID` if the name starts with a dash or is `sanitized` or
`plaintext`. `sanitized` does not fetch passphrases. When an SSID is named,
credential display requires a working backup key (the configured default
or `--key-profile ALIAS`) and a driver that filters on the AP before sending
keys over SSH. It never falls back to plaintext or a whole-AP credential
read. Omitting the SSID retains the full-view credential policy. These are
display selectors, not backup filters or import files.

```text
copy running-config client:./device.cfg
copy client:./device.cfg running-config --dry-run
copy client:./device.cfg running-config --apply
```

Copy exports a single `! lanctl backup v1` document. Earlier standalone
backup formats are not accepted; make a new export from the source if it
is still available. Restore validates and previews each
included part before writing. Some settings are comparisons, not writes:
for example, Wi-Fi backup restore does not apply RF settings. Where no
single qualified writer can guard the whole requested change, the restore
refuses the apply rather than sending a partial change. Existing VLAN or
network prerequisites must already be in place. A preview is not a startup
save and does not prove forwarding or persistence.

Use `configure session` for staged edits. A staged draft is owned by one
qualified writer and never crosses to another writer implicitly. Exiting a
submode does not commit. To run a staged block in one shot, pass it as one
multiline argument ending with `commit`; put `--dry-run` before the block to
preview. For any operation that can send a write, follow the qualified
readback before retrying an uncertain result.

`export config` (where advertised) is the device's opaque native backup.
`show startup-config` and `write memory` (where advertised) concern saved
state. Neither is inferred from successful running-config copy.

Protected Wi-Fi backups use the client's `backup_key` alias and stored
key; `lanctl backup-key generate` creates a new key if needed.
Protected credentials use Lancontrol `ascii 7`, not Cisco/Arista encryption.
Windows requires a backup key for Wi-Fi exports, including mixed switch and
Wi-Fi backups. Without `backup_key` or `--key-profile ALIAS`, copy refuses
the entire export and leaves any existing backup untouched. Do not commit a
plaintext export.

## Automation contracts

Install `lanctl` and `lanctl-snmpd` with `task build` (built to `dist/`) or
`go install ./cmd/lanctl ./cmd/lanctl-snmpd`. Inspect the live local API
contract before building an integration:

```sh
lanctl api openapi
lanctl api openapi --schema switch-v1
lanctl api openapi --schema wireless-v1
```

Use method-first requests (`lanctl api get /vlans --host HOST`, for
example). Put `--schema` immediately after the resource path for
`GET /device` and `GET /capabilities`, and immediately after `session`
for JSON Lines sessions. This chooses a wire contract, not a device type.
See the [switch](automation.md) and [wireless](wireless/api-v1.md) API
guides for targets, bodies, and guarded writes. An SSH URI can include a
bridge selector for wired operations; Wi-Fi operations use the same SSH
endpoint without treating that bridge as a radio selector. The SNMP daemon
remains a separate read-only service; see [daemon deployment](snmpd.md).
