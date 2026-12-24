# wifictl

`wifictl` manages wireless resources on one standalone AP per invocation.
It is a separate command in **lancontrol** — https://github.com/cavanaug/lancontrol.

## Interactive shell

Run `wifictl` in a terminal, or run `wifictl shell` explicitly. It shares
Tab completion, command history, and Emacs/Vi editing with `switchctl`.
Use `?` to see commands for the current mode and profile, and `exit` or `quit`
to leave the shell.
See [shell command history](../cli.md#shell-command-history) for search keys.
When a newer release supports the connected OpenWrt board, the shell
shows the [firmware release table](../cli.md#upgrading-firmware) after the visual.
Run `show images available` to check again. Use `switchctl` to perform firmware upgrades.
Use `wifictl devices` to list [shared device aliases](../device-inventory.md).
Use `wifictl --debug 2 shell` for [network debug logging](../cli.md#network-debug-logs).

The shell defaults to [pretty tables](../cli.md#table-output) on a terminal.
Use `wifictl shell --output simple` for the classic layout. One-shot `command`
invocations default to `simple` and accept `--output pretty`. Both honor
`NO_COLOR`; redirected output uses the plain layout.

```text
connect ssh://root@ap.example
show capabilities
show wlans
show radios
disconnect
exit
```

For local Omada fixtures, use `connect --replay DIRECTORY`. See
[RF observations](#rf-observations) for the neighbor, survey, and scan commands.

Run `connect` again to switch targets. A failed connection leaves the shell
disconnected. With pending changes, `connect` requires an explicit `disconnect`;
run `commit` or `abort` before disconnecting.

On the qualified OpenWrt profile, `show wlan "Lab Wi-Fi" passphrase`
displays the saved passphrase for a WPA2 WLAN managed by `wifictl`. This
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
radio radio1 channel 44 width 40 tx-power 18
show pending
commit --dry-run
commit
```

Use `abort` instead of `commit` to discard the draft. Stage one WLAN or
radio change per commit. `wlan create "Lab Wi-Fi" wpa2-personal 5ghz 50`
prompts for a passphrase without echoing or recording it. `wlan update`
uses the same fields and preserves the current passphrase unless you append
`replace-key` for a new prompt. `wlan delete "Lab Wi-Fi"` selects that exact
SSID. Writes depend on the connected profile's qualified capabilities.

## One-shot commands and JSON

```sh
go install ./cmd/wifictl
wifictl command --host ssh://root@ap.example show wlans
wifictl command --host ssh://root@ap.example show visual
wifictl api device --host ssh://root@ap.example
wifictl api capabilities --host ssh://root@ap.example
wifictl api wlans --host ssh://root@ap.example
```

Use `command` for a human-readable observation or explicit scan. Use the
JSON API for automation and noninteractive writes.
On the GL-MT6000, stable OpenWrt `25.12.x` builds can use the same operations
whenever the native checks pass. Use `--verified-only` on shell, command,
or API invocations to require an exact verified build for those operations.

The shell displays the visual automatically after connecting to an AP
that reports radio or WLAN inventory. Run `show visual` to refresh it.
Each radio's reported state, channel and width appear above SSID cards
with security, station totals and nested VLAN destinations, formatted as
`VLAN 8 - admin` when a name is known and fits. Radios also show transmit
power and airtime busy when reported. Busy is the percentage of the AP's
current-channel survey time spent busy, as measured by its counters.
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
| `show survey` | `GET /survey` | Which channels the driver has survey data for, with noise, active time, and busy time when reported. Busy percentage is calculated over the driver's counter window. |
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
wifictl command --output pretty --host ssh://root@ap.example show clients
wifictl command --host ssh://root@ap.example show clients detail
wifictl api get /clients --host ssh://root@ap.example
wifictl command --host ssh://root@ap.example show rf
wifictl command --host ssh://root@ap.example show rf radio1 detail
wifictl api get /rf --host ssh://root@ap.example
wifictl api get /neighbors --host ssh://root@ap.example
wifictl api get /survey --host ssh://root@ap.example
wifictl api get /regulatory --host ssh://root@ap.example
wifictl command --host ssh://root@ap.example scan radio0 frequency 2412 2437 2462
```

## Installation

Install from the repository checkout with Go 1.26 or later. Candidate CI
archives follow `wifictl-<os>-<arch>.tar.gz`; verify the extracted package
using `SHA256SUMS`. The existing switchctl archive and install path are separate.

OpenWrt uses local SSH public-key authentication and a known host key. A
bare hostname uses SSH on port 22. Use an explicit port in the SSH URL
when needed. On Windows, [build from the checkout](../../README.md#quick-start)
and install the Windows OpenSSH Client (`ssh.exe` on `PATH`) for OpenWrt.
For an offline Omada example, run from the checkout:

```sh
wifictl api wlans --replay internal/drivers/wireless/omada/testdata/eap773-v2
wifictl command --replay internal/drivers/wireless/omada/testdata/eap773-v2 show visual
```

- [API v1](api-v1.md): machine commands, input, errors and verification
- [Supported devices](supported-devices.md): evidence and limits by profile
- [Collect RF observations](../../examples/wifictl/collect-rf.sh): example local orchestration

The [Ansible prototype](../../integrations/ansible/read-wlans.yml) and
[Terraform/OpenTofu observation prototype](../../integrations/terraform/main.tf)
invoke `wifictl api` as a subprocess. Keep device inventory and orchestration
in those tools. The Terraform example does not accept WLAN credentials or
manage mutations; the Ansible module supports explicit mutating requests and
maps check mode to `--dry-run`.
