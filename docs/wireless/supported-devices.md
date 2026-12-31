# Wireless device qualification

See the [manufacturer firmware audit](../firmware-audit.md#wireless-and-openwrt)
for the current vendor and upstream releases.

## Aruba Instant

The Aruba AP-515 running Instant AOS-8 `8.13.2.0 LSR` (build `95415`)
in Standalone mode has verified SSH identity, dual-band radio, and WLAN/BSS
inventory. These operations are available under `--verified-only` through
the connected shell, one-shot commands and `wireless-v1`. The channel/width
fields are operational; BSS EIRP does not imply configured transmitter power.
Client inventory (empty on hardware, populated rows fixture-tested), cached
neighbor inventory on both radios, and the effective regulatory country
also work with `--verified-only`. Signal level and directional client rates
are not mapped from ambiguous native fields. `show survey` and `/survey`
report cached ARM channel utilization and the in-use channel on each radio.
Noise in dBm and cumulative airtime are not mapped. Neither survey nor
neighbor reads trigger scans; explicit scans and regulatory writes remain unbound.
`show interfaces status` and `switch-v1` `GET /interface-status` report
the two native Ethernet jacks on the same qualified profile. USB is excluded.
The tested uplink negotiated 2500 Mbps full duplex. Both jacks support
`show interfaces counters` (including `errors` and `discards`) and
`switch-v1` `/interface-counters` and `/interfaces/{id}/counters`. The
legacy good/bad fields report native packet and error totals respectively.
Traffic fields include low 32-bit octets, discards, and errors; native
counter width and packet-class breakdown are not established. `show vlan`
uses the shared EOS-style VLAN table. It joins configured names with
native wired datapath membership. The names are verified against the
applied native `vlan-name NAME` and `vlan NAME ID` statements. The same
parser supplies EOS `vlan ID` / `name NAME` stanzas and switch-v1
`GET /vlan-definitions`. Unnamed datapath VLANs and WLAN VLAN references
are not synthesized into named definitions. It identifies the active physical jack
of the uplink bond when unambiguous, and otherwise shows `uplink bond`.
On the default trunk it reports native/untagged VLAN 1 and tags for
configured WLAN VLANs. `(configured)` indicates no current wired datapath
entry for that VLAN, not a forwarding test. `show interfaces switchport`
adds a `Profile policy` column for native port configuration. It keeps
assigned profile settings separate from the active port role and displays
`enet-vlan` separately from management uplink tagging. Neither read exposes
effective per-jack PVID, `switch-v1` `/vlans`, switching edits, or PSE controls.
`show visual ports` draws the two physical AP-515 jacks and marks a wired
management uplink only when the native active Ethernet path resolves to
one active member. `show visual wireless` remains separate. The VLAN and
LAG overlays are not exposed without effective jack membership or a
qualified LACP reader; the WAN bond is not a configured LACP group.
The wireless pane uses the ordinary masked Local MPSK configuration to
identify `WPA2 PPSK` and list its configured role VLANs. It never requests
plaintext keys or treats those VLANs as observed client assignments.
`show lldp neighbors` and switch-v1 `GET /lldp/neighbors` read the native
per-jack neighbor detail. The uplink peer and port were cross-checked on
the upstream switch. Global LLDP configuration, local advertisement, and
LLDP writes remain unqualified.
`show logging` and switch-v1 `GET /syslog` list configured remote IPv4
collectors. The empty collector set was verified on the live AP; populated
lists are fixture-tested. Forwarding enablement, destination port, transport,
and severity are not inferred. Writes and collector delivery are unqualified.
`show system`, `show inventory`, and switch-v1 `GET /system` report the
configured system name, serial number, and uptime where applicable. The
name is the configured Instant system name, not the local AP inventory
label. `show ntp [status]` and `GET /ntp` distinguish explicit peers from
the selected runtime server; factory peers need not appear in configuration.
One-shot `PATCH /ntp` adds or removes explicit bare DNS/IPv4 peers without
a startup save. Live preview, apply, independent running readback, no-op,
and removal back to factory defaults passed under `--verified-only`.
One-shot `PATCH /system` supports the name only; hardware verified read-only
preview, apply, the EOS `hostname` line, no-op, and restoration of the original
name. Location/contact and management IPv4 are not yet bound. Wired settings
are not included in file backup.
`show running-config` uses the same credential display policy as OpenWrt:
protected `ascii 7` credentials with a configured backup key, interactive
`plaintext` for `ascii 0`, and explicit `sanitized` to omit keys. The
display covers shared WPA2 keys and Local MPSK key-to-VLAN bindings. A named
WLAN can be selected in the sanitized view; scoped credential reads are
not supported on Instant. The display shows configured WLAN bands, confirmed
WPA2-Personal, explicitly mapped numeric VLAN bindings, and `channel auto`
when the local per-AP audit confirms no channel override on an access radio.
The WLAN projection parses the native `wlan ssid-profile` stanzas and
checks the result against the independent network view. It does not use
client counts or active BSSes as configuration.
The typed radio read exposes that policy separately as `configured.channel`.
The sanitized view does not read plaintext keys. Neither view displays an
unqualified manual override or substitutes runtime RF for configured
settings. `copy running-config` separately exports qualified shared-key
WPA2 WLANs with numeric or native default VLAN policy. Restore can recreate
one missing managed 5 GHz WPA2 WLAN, merge the band policy of one existing
idle managed WLAN with matching key and numeric VLAN, or replace the key
of one idle managed 5 GHz-only WLAN with unchanged VLAN and bands. Default-VLAN
WLANs and RF settings are comparison-only. Matching numeric-VLAN WLANs
also remain comparison-only when the backup contains another WLAN change;
fixture coverage includes a multi-WLAN no-op and rejection of two changes.
All three single-WLAN changes passed protected
export, read-only preview, changing apply, independent readback, no-op
reapply and identical re-export under `--verified-only`. The protected
file remains wireless-only; system and NTP stanzas are display-only in copy.
One-shot `POST /wlans` creates a managed 5 GHz WPA2-Personal WLAN with a
numeric WLAN VLAN and one CLI-safe shared passphrase. It refuses existing
SSIDs or overlapping native profiles and access rules. Live testing
verified read-only preview and configuration readback without a startup
save. Client association and VLAN forwarding were not tested.
Without `--verified-only`, draft Local MPSK creation accepts two to four
CLI-safe WPA2 passphrases on a new managed 5 GHz WLAN, each with an explicit
VLAN and no WLAN-wide VLAN. One-shot hardware testing verified all four
running bindings and the active BSS. Staged creation is fixture-tested.
An in-process handoff from an exact-SSID OpenWrt projection also verified
all four original credentials and their role VLANs on the running Aruba.
Client assignment, forwarding, rotation, deletion and file copy remain
unqualified for Local MPSK.
The typed `PATCH /wlans/{ssid}` can change an
idle, managed WPA2 WLAN to 2.4 GHz only, 5 GHz only, or dual band, with
credentials omitted and VLAN unchanged. Hardware tests covered rejected
VLAN changes, read-only preview, apply, independent readback, no-op, and
reversal. A separate passphrase-only `PATCH` replaces one CLI-safe WPA2
shared passphrase on an idle, managed 5 GHz-only WLAN with the numeric
VLAN unchanged. Hardware testing verified the old and new loaded keys,
same-key no-op and reversal, with no startup save or change to the BSS
policy, VLAN, or access rule.
`DELETE /wlans/{ssid}` can remove an idle, managed WPA2 profile when another
secured WLAN remains active. Hardware tests verified read-only preview,
removal of the native profile, BSS and access rule, preservation of the
unrelated WLAN, and a no-op reapply. Unmanaged profiles are rejected. Other
WLAN mutations and the interactive WLAN editor are not enabled.
Under `--verified-only`, the JSONL session accepts one managed WPA2
operation: a 5 GHz creation with the same fields as one-shot create, a
band-only update, a 5 GHz passphrase-only update, or a deletion with
another secured WLAN still active. Commit requires a matching
`preview_id`. Hardware tests covered read-only preview, rejection of a
stale create after another connection created the target, running-only
apply, and duplicate creation refusal. A competing passphrase update also
invalidated the original preview. Updates and deletes passed no-op reapply;
both update types were reversed. Force and grouped edits are not accepted.
Configuration file copy is a separate operation.
Cluster and Single AP modes report diagnostic identity only, and Lancontrol
does not change the operating mode. See the [profile evidence and operation
gates](aruba-instant-intake.md).

Live `--verified-only` capability reads from the same build still show
OpenWrt-only wireless capabilities for client disconnect, scoped active scan,
radio and regulatory writes, and PPSK with per-credential VLANs. Both
advertise WLAN writes and staged changes, but Aruba's narrower contract
does not cover grouped edits or WPA2 passphrase updates on 2.4 GHz or
dual-band profiles. The wired comparison also
remains open: Ethernet status and counters, system inventory, and NTP do
not qualify bridge/VLAN, forwarding, or management IPv4 services.

## OpenWrt

| Model | Firmware | Verified on hardware |
| --- | --- | --- |
| GL.iNet GL-MT6000 | `25.12.6 r33311-981c978eff` | Host-key-verified SSH; WLAN, radio, client, cached neighbor and survey reads; scoped current-channel scan; managed 5 GHz single-credential WPA2 WLAN create/update/delete on an existing tagged VLAN; idle 5 GHz channel, width and transmit-power updates |

The fleet operator accepted `25.12.7 r33553-be3d18fc70` as verified
for all wireless operations on the Office, Family, and Master GL-MT6000s.
The driver uses the same feature checks on both builds, including with
`--verified-only`. The table above records the independent hardware tests.
By default, stable OpenWrt `25.12.x` builds on this board can use the same
operations subject to their native checks. `--verified-only` limits
profile-specific operations to the two verified builds.

Supported OpenWrt builds do not produce a firmware compatibility warning.
For other builds, `lanctl` can print a non-blocking advisory on stderr.
See the [firmware policy](../supported-devices.md#firmware-policy).

Associated-station details were read on the qualified GL-MT6000 build:
SSID, signal and noise, RX/TX link rates, and AP-local IP hints when
available. Hostname hints and absent telemetry are covered by fixtures.
On a split-VLAN 5 GHz PPSK BSS, client inventory included stations from
the AP/VLAN interfaces. The visual's SSID total matched hostapd and its
VLAN counts matched the kernel station lists during a read-only check.
The standalone `client_disconnect` operation follows the stock LuCI action:
one MAC on a specific AP interface, with a 60-second temporary block. Native
association and block-list reads were checked on hardware; applying the
action and verifying it are fixture-tested.

New WLAN creation is limited to named WPA2 sections on `radio1`.
Named active WLANs created in LuCI or UCI can be deleted or edited in
place on either band with a single personal credential. Changes among
WPA2, WPA3 and WPA2/WPA3 transition are fixture-tested; read-only delete
and security-mode previews were checked on an existing 2.4 GHz
transition WLAN. Applying those edits on hardware remains unverified.

The stock `default_radio1` BSS also supports a scoped PPSK update that keeps
its current key on Primary VLAN 1, plus restoration to that single key.
The in-place conversion, mixed tagged/access validation, and restoration
are fixture-tested. A read-only hardware preview matched the Primary,
Guest, and IoT paths; client DHCP after conversion remains untested.
Managed WPA2 PPSK follows the GL-MT6000 firmware policy above. Credentials
can share an existing tagged VLAN or use different tagged VLANs. A lab
client joined one temporary SSID with two credentials and the bridge
learned it on VLAN 70 and VLAN 1005, respectively. The wrong credential
was rejected. WLAN create, read,
no-op update, and delete were checked separately. Association after an
in-place credential rotation and persistence across reboot are unverified.
The interactive `show wlan SSID passphrase` uses the same saved-key
readback for managed WPA2 WLANs. The console command was tested with
fixtures; it reports the saved key, not an on-air authentication result.

Radio writes require an active AP-only radio and fixed-channel configuration:

| Radio | Qualified scope | Evidence |
| --- | --- | --- |
| `radio0` (2.4 GHz) | Fixed channels 1–13 where the kernel permits AP operation, 20/40 MHz, and fixed power within the kernel limits. Width changes preserve HT or HE mode and validate both frequencies of a 40 MHz channel. | Hardware preview; native apply and readback fixture-tested. |
| `radio1` (5 GHz) | Driver-permitted fixed channels, HE20/40/80/160, and fixed power within the live limits. DFS is supported when the effective domain allows AP operation. | Hardware apply on channels 36–48 with an idle radio; upper-channel apply and DFS-pending readback fixture-tested. |

The AP-wide regulatory country setting writes both radio sections and
verifies the effective kernel domain. `US` was previewed on hardware under
the `00` world domain. Country apply is fixture-tested.

Associated stations can briefly disconnect and reassociate during a
wireless reload. Their presence does not block a write; the API reports
the observed count when available. A passive scan was verified on idle `radio1`
operating at 5180 MHz. Current-channel scans on both radios and explicit
frequency lists are fixture-tested; off-channel behavior on hardware
remains unverified. `GET /capabilities` lists scan support by radio and
reports enabled frequencies when the live PHY is known. See
[ADR 0005](../adr/0005-openwrt-wireless-qualification.md) for exact evidence
and constraints.

The [API configuration session](api-v1.md#configuration-sessions) is
fixture-qualified on the exact GL-MT6000 profile above. It can group
create/update/delete operations on distinct managed single-credential WLANs
in one guarded native transaction. PPSK operations and native WLAN edits
are supported in one-step commits. Grouped PPSK and native edits, repeated
SSID edits, in-place replacement of managed WPA2 credentials, and radio
changes remain outside session coverage. Advertised as `change_set_write` on the
qualified profile; hardware qualification of grouped commits remains open.

### Running wireless configuration

`show running-config` is fixture-qualified for the GL-MT6000 on OpenWrt
`25.12.6 r33311-981c978eff`. It uses the configuration objects in stock
`network.wireless status`, not the saved UCI options or operating `iw`
values. The [stock status implementation](https://github.com/openwrt/openwrt/blob/v25.12.6/package/network/config/wifi-scripts/files/lib/netifd/wireless-device.uc)
reports the radio and BSS configurations plus whether a radio is being
reconfigured. Separate native-response fixtures verify that changes to
the loaded radio settings, SSID, security and network binding change the
corresponding output lines. The default read uses the existing GL-MT6000
stable `25.12.x` profile gate. The operation is not yet available under
`--verified-only`; it has not been independently checked on hardware.

Separate shell fixtures on the same profile verify staged WLAN VLAN and
radio edits: preview writes nothing, commit reaches the native writer,
and readback verifies the new settings. The shell rejects `channel auto`
on this write profile even though the running view can display it.

The sanitized view never retrieves keys over SSH. On the same fixture
profile, a separate, boot-bound non-PTY read covers loaded personal shared
keys and supported PPSK station keys, including per-credential VLANs.
`show running-config wlan SSID --key-profile ALIAS` in `lanctl` uses that
channel with a narrower native projection: only matching AP BSSes on any
radio can send keys, and a matching unsupported policy or pending reload
blocks all output. The scoped read has synthetic canary and CLI fixture
evidence on the admitted `25.12.x` profile, not hardware qualification.
Unsupported policies and unconfirmed loaded keys do not fall back to saved
UCI. An encrypted copy fixture exports a split-VLAN PPSK WLAN, previews and
creates it on a different baseline, checks native readback, and reapplies
without a write. Unsupported or ambiguous VLAN bindings, duplicate SSIDs
and unqualified grouped changes are rejected. Radio settings are checked,
not written, and startup configuration remains separate and unsupported.
Wireless merge verifies that committed UCI and the settled netifd radio and
WLAN settings agree, before previewing a WLAN change or no-op and again
under the write lock before staging and commit. The AP compares credential
values without returning them in this check. Restore verifies the live
attachment for each requested VLAN, even when the existing WLAN binding
needs no edit. Readback after reload independently verifies the requested
attachments, radio baseline, and saved/loaded agreement. Unsupported or
unproven state prevents the merge or, after a write, leaves the outcome
uncertain; these guards are fixture-tested.
OpenWrt's `psk-mixed` (WPA/WPA2 Personal) is displayed using its exact
native name when reported, and its single loaded ASCII key can be displayed
under the usual `show running-config` credential rules. Copy refuses this
mode because the typed WLAN writer cannot restore it. This does not change
the WLAN API or add support for legacy PPSK policies. File copy also refuses
explicit native cipher selections such as `psk2+ccmp+tkip` rather than
backing them up as the default cipher. This does not change running reads
or the scoped credential handoff.

## Omada standalone

| Model | Emulator build | Fixture-only operations |
| --- | --- | --- |
| TP-Link EAP773 v2 | `1.0.0 Build 20251203 Rel. 57193(5553)` | Device identity, WLAN status, and a 2.4 GHz radio status sample |

Use a local `--replay` directory. Live Omada authentication, management,
RF telemetry, and standalone PPSK are unavailable. Associated-station
telemetry and disconnect remain open for this profile. See
[ADR 0006](../adr/0006-standalone-omada-emulator-replay.md) for evidence.
The captured status responses do not establish a running-configuration
reader; `show running-config` is not available on this replay.
