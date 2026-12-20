# Wireless device qualification

See the [manufacturer firmware audit](../firmware-audit.md#wireless-and-openwrt)
for the current vendor and upstream releases.

## OpenWrt

| Model | Firmware | Verified on hardware |
| --- | --- | --- |
| GL.iNet GL-MT6000 | `25.12.6 r33311-981c978eff` | Host-key-verified SSH; WLAN, radio, client, cached neighbor and survey reads; scoped current-channel scan; managed 5 GHz single-credential WPA2 WLAN create/update/delete on an existing tagged VLAN; idle 5 GHz channel, width and transmit-power updates |

`wifictl` warns on stderr when any OpenWrt device reports a release other than
the latest stable version tracked by this build. The advisory does not block
access. See the [firmware policy](../supported-devices.md#firmware-policy).

Associated-station details were read on the qualified GL-MT6000 build:
SSID, signal and noise, RX/TX link rates, and AP-local IP hints when
available. Hostname hints and absent telemetry are covered by fixtures.
On a split-VLAN 5 GHz PPSK BSS, client inventory included stations from
the AP/VLAN interfaces. The visual's SSID total matched hostapd and its
VLAN counts matched the kernel station lists during a read-only check.

The WLAN write scope is `radio1` and named sections created by `wifictl`.
The stock `default_radio1` BSS also supports a scoped PPSK update that keeps
its current key on Primary VLAN 1, plus restoration to that single key.
The in-place conversion, mixed tagged/access validation, and restoration
are fixture-tested. A read-only hardware preview matched the Primary,
Guest, and IoT paths; client DHCP after conversion remains untested.
With `wpad-basic-mbedtls` `2025.08.26~ca266cc2-r7`, this profile supports
managed WPA2 PPSK with either a shared existing tagged VLAN or different
tagged VLANs assigned by passphrase. A lab client joined one temporary SSID
with two credentials and the bridge learned it on VLAN 70 and VLAN 1005,
respectively. The wrong credential was rejected. `wifictl` create, read,
no-op update, and delete were checked separately. Association after an
in-place credential rotation and persistence across reboot are unverified;
WPA3 writes are unavailable.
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
in one guarded native transaction. Qualified PPSK operations are supported
as individual session steps in a one-step commit. Grouped PPSK, repeated
SSID edits, in-place single-credential replacement, and radio changes
remain outside session coverage. Advertised as `change_set_write` on the
qualified profile; hardware qualification of grouped commits remains open.

## Omada standalone

| Model | Emulator build | Fixture-only operations |
| --- | --- | --- |
| TP-Link EAP773 v2 | `1.0.0 Build 20251203 Rel. 57193(5553)` | Device identity, WLAN status, and a 2.4 GHz radio status sample |

Use a local `--replay` directory. Live Omada authentication, management,
RF telemetry, and standalone PPSK are unavailable. Associated-station
telemetry remains open for this profile. See
[ADR 0006](../adr/0006-standalone-omada-emulator-replay.md) for evidence.
