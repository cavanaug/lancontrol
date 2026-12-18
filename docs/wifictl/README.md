# wifictl

`wifictl` manages wireless resources on one standalone AP per invocation.
It is a separate command in the **switchctl** repository — https://github.com/cavanaug/switchctl.

## Interactive shell

Run `wifictl` in a terminal, or run `wifictl shell` explicitly. It shares
Tab completion, command history, and Emacs/Vi editing with `switchctl`.
Use `?` to see commands for the current mode and profile, and `exit` or `quit`
to leave the shell.
See [shell command history](../cli.md#shell-command-history) for search keys.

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

For local Omada fixtures, use `connect --replay DIRECTORY`. The shell's
`show neighbors` reads cached data. Use `scan RADIO` to request a scan
explicitly on a profile that supports it.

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

The shell displays the visual automatically after connecting to an AP
that reports radio or WLAN inventory. Run `show visual` to refresh it.
Each radio's reported state, channel and width appear above SSID cards
with security, station totals and nested VLAN destinations, formatted as
`VLAN 8 - admin` when a name is known and fits. Radios also show transmit
power and airtime busy when reported. Busy is the percentage of the AP's
current-channel survey time spent busy, as measured by its counters.
A `?` means the profile did not report that value. PPSK cards list known destination VLANs without
showing passphrases; the current profiles do not attribute stations to
individual PPSK VLANs. The bays run from 6 GHz to 5 GHz to 2.4 GHz. They
share one width sized for the widest card. When the terminal is too narrow,
whole bays move to the next row.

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
