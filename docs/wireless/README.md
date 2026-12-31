# Wireless operations

`lanctl` manages wireless resources on the connected access point. The
same command also exposes qualified wired operations on devices that
support both.

## Interactive shell

Run `lanctl` in a terminal, or run `lanctl shell` explicitly. The shell
supports Tab completion, command history, and Emacs/Vi editing.
Use `?` to see commands for the current mode and profile, and `exit` or `quit`
to leave the shell.
See [shell command history](../cli.md#shell-command-history) for search keys.
On applicable OpenWrt profiles, run `show images available` to check
the [firmware release table](../cli.md#upgrading-firmware).
Use `lanctl devices` to list [shared device aliases](../device-inventory.md).
Use `lanctl --debug 2 shell` for [network debug logging](../cli.md#network-debug-logs).

The shell defaults to [pretty tables](../cli.md#table-output) on a terminal.
Use `lanctl shell --output simple` for the classic layout. One-shot `command`
invocations default to `simple` and accept `--output pretty`. Both honor
`NO_COLOR`; redirected output uses the plain layout.

```text
connect ssh://root@ap.example
show capabilities
show running-config sanitized
show wlans
show radios
disconnect
exit
```

For local Omada fixtures, use `connect --replay DIRECTORY`. See
[RF observations](#rf-observations) for the neighbor, survey, and scan commands.

Run `connect` again to switch targets. A failed connection leaves the shell
disconnected. Finish or abort an open configuration session before
connecting to another device.

On the qualified OpenWrt profile, `show wlan "Lab Wi-Fi" passphrase`
displays the saved passphrase for a WPA2 WLAN managed by `lanctl`. This
requires an interactive terminal. `show wlans` and JSON responses omit
passphrases. `show wlans` reports `PPSK` and the configured credential
count where available. To configure multiple credentials, supply the
`credentials` array through the JSON API. On a profile that advertises
`credential_vlan`, a credential's `vlan` override sends clients using
that passphrase to the selected VLAN on the same SSID. See the
[request example](api-v1.md#configuration-and-errors).

Browse shell history with **Up/Down** or **Ctrl-P/Ctrl-N**. In vi normal mode,
**k/j** also browse history and the cursor lands on the last character of
the recalled line. Submitted command lines are available immediately and saved
on exit, even if they fail or are invalid. Start a line with a space to
omit it from history. Answers to passphrase prompts are separate from
command lines and are never recorded.

```text
configure session
radio 5ghz
   channel 44
   channel width 40
   tx-power 18
exit
show pending
commit --dry-run
commit
```

```text
configure session
wlan "Lab Wi-Fi"
   radio policy dot11 5ghz
   no security wpa akm dot1x
   security wpa wpa2
   security wpa akm psk
   vlan 50
   security wpa psk set-key
exit
commit --dry-run
commit
```

Use `abort` instead of `commit` to discard the draft. Stage one WLAN or
radio change per commit. `wlan` selects or creates an exact SSID; the display
profile name defaults to the SSID and protected WLAN IDs are derived, not
entered manually. `no wlan "Lab Wi-Fi"` stages deletion of that SSID. The
`set-key` prompt does not echo or record the passphrase. Unless credentials
are explicitly replaced, an edit leaves them alone. `radio` by band must
select exactly one radio. Width is in MHz and `tx-power` is in dBm, not a
Catalyst power level. Writes depend on the connected profile's qualified
capabilities; exiting the submode never applies the draft.
The shell does not edit PPSK sets; use the typed API or a configuration
copy with a complete replacement set. PHY mode, country, and administrative
state are displayed but not editable in these submodes.

## One-shot commands and JSON

```sh
go install ./cmd/lanctl
lanctl command --host ssh://root@ap.example show running-config sanitized
lanctl command --host ssh://root@ap.example show wlans
lanctl command --host ssh://root@ap.example show visual wireless
lanctl api get /device --schema wireless-v1 --host ssh://root@ap.example
lanctl api get /capabilities --schema wireless-v1 --host ssh://root@ap.example
lanctl api get /wlans --host ssh://root@ap.example
```

Use `command` for a human-readable observation or explicit scan. Use the
JSON API for automation and noninteractive writes.
On the GL-MT6000, stable OpenWrt `25.12.x` builds can use the same operations
whenever the native checks pass. Use `--verified-only` on shell, command,
or API invocations to require an exact verified build for those operations.

### Preexisting managed OpenWrt WLANs

`lanctl` uses `lanctl_` for the UCI section names it creates. It does not
rename or adopt sections written by a previous build. Before editing,
recreating, or deleting a preexisting managed WLAN, record its current
SSID, bands, and VLAN bindings and keep a private recovery backup. Check
which operations the exact profile qualifies for existing WLANs; a WLAN
visible in inventory is not necessarily owned by the current writer.
Stop if preview rejects ownership or the target is ambiguous. Do not run
older and current builds concurrently against the same device: their
write locks may not coordinate.

### Inspect the running wireless configuration

`show running-config` reads the configuration held by the connected AP's
wireless manager, not the saved UCI file, your `configure session` draft, or
RF measurements. It uses [Catalyst WLAN stanza and command conventions](https://www.cisco.com/c/en/us/td/docs/wireless/controller/9800/26-1/configuration-guide/wl-26-1-cg/wlans/how-to-configure-wlans.html)
with AP-local radio settings. It doesn't render an OpenWrt section name as
the portable WLAN or radio identity. `sanitized` doesn't retrieve credential
values or compute credential-dependent WLAN IDs. For example:

```text
radio 5ghz
   channel auto
   phy-mode he
   channel width 80
   country US
!
wlan "Guest"
   radio policy dot11 5ghz
   no security wpa akm dot1x
   security wpa wpa2
   security wpa akm psk
   network "guest"
   vlan 50
   security wpa psk set-key <redacted>
!
```

`radio policy dot11` selects the WLAN's band; `channel` configures a radio,
not the WLAN. In Lancontrol display and backup files, multiple
`radio policy dot11` lines in one native WLAN profile's stanza form an
explicit band set with one credential policy. This is not Catalyst import
syntax or an interactive editor command for multiple bands.
RF settings aren't encoded as a Catalyst RF profile or
allowed-channel list. The radio stanza records known PHY and width
separately, and `country` or `shutdown` when observed. Copy can compare RF
settings; it does not apply them as part of the WLAN merge.

`vlan` appears only for an unambiguous single static binding that can be
correlated with the active AP-side network and kernel VLAN device. A logical
network name alone doesn't establish its VLAN; neither line verifies client
forwarding. Other unmapped settings are omitted. Use `show radios`,
`show wlans`, and `show rf` for observations. The output is a partial,
read-only view, not a native backup, a startup-config view, an import
format, or a JSON API endpoint.

With a configured backup key, bare `show running-config` prints protected
`ascii 7 siv-v1:…` credential values. Without one, it prints `ascii 0`
plaintext in an interactive terminal only. `show running-config plaintext`
also requires a terminal and asks for confirmation. A configured key that
cannot be read is an error, not a fallback to plaintext. Unavailable loaded
keys are not silently replaced with saved UCI values. If a WLAN policy
blocks credential export, the error names its native WLAN section and the
reason without showing keys or native option values. Use `sanitized` to
inspect configuration without fetching the keys.

Protected output uses `wlan <name> <id> <ssid>`. The ID represents the
normalized non-RF WLAN configuration, including shared/PPSK credentials
and VLAN mappings. Identical WLANs use the same ID when inspected with the
same client config, backup key, and registry. RF changes, AP identity,
native section IDs, and credential row order do not change it. A different
passphrase or VLAN mapping is a different configuration and gets a different
ID. A Lancontrol `security wpa wpa2 ppsk` block
preserves per-key VLANs without inventing Catalyst MPSK priorities. Its
entries use `key 1`, `key 2`, and so on in the order reported by the AP.
These are row numbers, not persistent IDs or priorities. The AP may report
a different order after an edit; that can change row numbers and protected
tokens without changing the WLAN ID.

The client records assignments in a private file named by appending
`.wlan-ids.v1` to its config path. IDs are reserved from 1 through 512;
collisions resolve in this shared registry, not independently per AP.
Changing the backup key or comparing from a different registry scope can
change IDs. The registry can be exhausted; it does not silently reuse IDs.
`show running-config` does not write to the AP.

The [support matrix](supported-devices.md#running-wireless-configuration)
records the profile and evidence. Omada status replay and qualified OpenWrt
profiles in `--verified-only` do not expose this view. The Standalone Aruba
AP-515 exposes a sanitized display under `--verified-only`. Its file copy
path is separate and does not enable credential display.

### Copy a wireless configuration for backup or merge

Create a client-side key once with `lanctl backup-key generate` (send its
output directly to your secret store). Each provider must return the same
generated key for export and restore. Do not use a human-chosen password or
reuse the AP login credential. For example, in the local Lancontrol file
`~/.config/lancontrol/config.yaml`:

```yaml
secrets:
  office-wifi:
    command: [gopass, show, -o, example/office/wifi-backup]
backup_key: office-wifi
```

```text
copy running-config client:./office.cfg
copy client:./office.cfg running-config --dry-run
copy client:./office.cfg running-config --apply
```

`secrets` defines local aliases; `backup_key` selects the one used by default.
An alias under `secrets` is not selected automatically, even when it is the only
one. Use `--key-profile ALIAS` after the copy operands or after
`show running-config` to override the selection. A backup cannot select or
supply a provider. The file remains text;
only the key values are protected with deterministic authenticated AES-SIV,
bound to the SSID and, for PPSK, the row number. This is Lancontrol's `ascii 7`,
not Cisco or Arista type 7. Neither an extra encryption program nor a previous
backup is needed to reproduce tokens when credentials and their row positions
are unchanged. Changes in a token remain
visible in Git history. Review the file before committing it; non-secret
configuration, including SSIDs and VLAN bindings, remains visible.

On Unix, copy warns on stderr before writing `ascii 0` values with no key
configured. It creates a private file and replaces the destination only after
the whole backup is written. On Windows, copy refuses plaintext exports
before creating or replacing any backup file. Configure `backup_key` or use
`--key-profile ALIAS` instead. Do not commit plaintext backups. If the key
provider fails or running credentials are unavailable, copy does not write a
backup.

To migrate from `backup_keys` / `backup_key_profile`, move the same provider
definitions under `secrets` and set `backup_key` to the existing alias. If you
previously relied on a sole backup profile, name it explicitly in `backup_key`.
Do not mix the two forms. Keep the same stored key; renaming the provider
configuration alone does not change encrypted tokens.

The backup starts with `! lanctl backup v1` and wraps the supported
configuration in named sections. Earlier standalone wireless backups
are not accepted; make a new export from the AP. This format is not a
native Catalyst import file.

Restore authenticates every protected credential and validates the whole
file before any AP write. It merges qualified WLANs through the guarded
change-set service; unrelated WLANs are preserved, radio settings must already
match, and VLANs must use existing qualified AP-side attachments. A multi-band
stanza restores as one typed WLAN operation only where the driver qualifies it.
Distinct native profiles that happen to share an SSID are not merged. Network
names in the backup describe the source bindings; copy does not provision
wired networks. A one-step PPSK restore is available wherever the underlying
driver allows that transition; unqualified grouped changes are rejected
before any write. Restore does not request a startup save.

On OpenWrt, restore with WLAN intents refuses to proceed when committed
wireless UCI and the settled netifd configuration differ or cannot be
compared. This includes saved-only radio changes and different loaded
passphrases, even when the requested WLAN looks unchanged in saved UCI.
Resolve the discrepancy on the AP before retrying; restore will not activate
unrelated saved wireless changes on your behalf.

On the qualified Standalone AP-515, copy can recreate one missing managed
5 GHz WPA2 WLAN with its numeric VLAN and supported shared passphrase, or
restore the band policy of one existing idle managed WPA2 WLAN when the
key and numeric VLAN already match. Copy can also restore just the
passphrase of an existing idle managed 5 GHz-only WLAN with unchanged
numeric VLAN. Unchanged WLANs do not count toward the one-change limit.
`vlan default` is comparison-only, not VLAN 1 or a request to change a VLAN.
Multiple WLAN changes, combined band/passphrase changes,
missing dual-band creation, and VLAN replacement are refused. The AP-515
file covers qualified wireless settings, not its system or NTP settings.

### Visual summary

Run `show visual wireless` to display the wireless pane. On connect,
`lanctl` automatically shows only the ports pane, if the connection
supports it.
Each radio's reported state, channel and width appear above SSID cards
with security, station totals and nested VLAN destinations, formatted as
`VLAN 8 - admin` when a name is known and fits. Radios also show transmit
power and current-channel utilization when reported. Depending on the
driver, utilization is calculated from airtime counters or reported by
the AP's RF survey cache.
A `?` means the profile did not report that value. When the SSID has one
known VLAN destination, its VLAN row repeats the station total, including
zero. Split-VLAN PPSK cards show counts on the VLAN rows when all associated
stations can be attributed. Unavailable VLAN counts stay blank. The bays
run from 6 GHz to 5 GHz to 2.4 GHz. They
share one width sized for the widest card. When the terminal is too narrow,
whole bays move to the next row.

### RF observations

| Shell command | JSON operation | What it tells you |
| --- | --- | --- |
| `show clients [detail]` | `GET /clients` | One table for all associated stations, sorted by radio and then SSID. The first column shows `interface/SSID`. `detail` includes all available host addresses and link-rate parameters. |
| `show neighbors` | `GET /neighbors` | Which nearby Wi-Fi networks are in the radio's cache, with frequency and signal when reported. Reading it does not start a scan. |
| `show survey` | `GET /survey` | Which channels the driver has survey data for, with utilization, noise, active time, and busy time when reported. OpenWrt derives utilization from airtime counters; Aruba Instant reports cached ARM utilization without those counters. |
| `scan RADIO [frequency MHZ ...]` | `POST /scan --radio RADIO [--frequency MHZ ...]` | Fresh neighbor observations from a passive scan. With no frequencies specified, scan the radio's operating channel. |

The `SIGNAL/NOISE/SNR` column shows signal and noise in dBm and SNR in dB,
for example `-65 / -92 / 27`. SNR is signal minus noise. The colors use
these rules of thumb:

| Measurement | Green | Yellow | Red |
| --- | --- | --- | --- |
| Signal (dBm) | −67 or higher | −75 to −68 | Below −75 |
| Noise (dBm) | −90 or lower | −89 to −81 | −80 or higher |
| SNR (dB) | 25 or higher | 15 to 24 | Below 15 |

An unavailable measurement is shown as `-`. Use `--output pretty` with
`command` to see the colors on a terminal.
The Link column shows RX/TX rates in Mb/s, for example `72.2 / 65`.
`show clients detail` expands those rates onto separate lines.

On profiles supporting client disconnect, use the MAC and interface shown in
`show clients` with `disconnect client MAC interface IFACE --dry-run`.
Use `--apply` to disconnect the station and block it from rejoining that AP
interface for 60 seconds.

The GL-MT6000 profile supports scan requests on both radios. List enabled
frequencies with `show radios` or `GET /capabilities`. Explicit off-channel
scans can briefly interrupt clients; only the original 5180 MHz scan has
been verified on hardware.

A neighbor on a channel tells you a network was heard there. It does not
tell you the channel's airtime load. A channel with no survey sample has
unknown utilization.

`show rf` summarizes operating channel, survey airtime, associated clients
and their signal distribution, and nearby networks per radio. Use
`show rf RADIO detail` for the selected radio's survey rows, cached
neighbors, and individual clients. `GET /rf` returns the same source
observations as JSON. The report does not start a scan.

Use `show regulatory` to compare the saved country of each radio with the
kernel's effective regulatory domain. Use `PATCH /regulatory` to configure
the country where the AP is installed; the change reloads wireless.

```sh
lanctl command --output pretty --host ssh://root@ap.example show clients
lanctl command --host ssh://root@ap.example show clients detail
lanctl api get /clients --host ssh://root@ap.example
lanctl command --host ssh://root@ap.example show rf
lanctl command --host ssh://root@ap.example show rf radio1 detail
lanctl api get /rf --host ssh://root@ap.example
lanctl api get /neighbors --host ssh://root@ap.example
lanctl api get /survey --host ssh://root@ap.example
lanctl api get /regulatory --host ssh://root@ap.example
lanctl command --host ssh://root@ap.example scan radio0 frequency 2412 2437 2462
```

## Installation

Use the [Lancontrol installation instructions](../../README.md#quick-start)
to install `lanctl`; there is no separate wireless executable.

OpenWrt uses local SSH public-key authentication and a known host key. A
bare hostname uses SSH on port 22. Use an explicit port in the SSH URL
when needed. On Windows, [build from the checkout](../../README.md#quick-start)
and install the Windows OpenSSH Client (`ssh.exe` on `PATH`) for OpenWrt.
For an offline Omada example, run from the checkout:

```sh
lanctl api get /wlans --replay internal/drivers/wireless/omada/testdata/eap773-v2
lanctl command --replay internal/drivers/wireless/omada/testdata/eap773-v2 show visual wireless
```

- [API v1](api-v1.md): machine commands, input, errors and verification
- [Supported devices](supported-devices.md): evidence and limits by profile
