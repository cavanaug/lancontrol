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

The WLAN write scope is `radio1` and named sections created by `wifictl`.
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

Radio writes require idle `radio1`, fixed channels 36/40/44/48, HE20/40/80,
and a power value within the kernel's limits. A triggered scan requires
idle `radio1` already operating at 5180 MHz. Network reloads may interrupt
wireless clients. See [ADR 0005](../adr/0005-openwrt-wireless-qualification.md)
for exact evidence and constraints.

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
RF telemetry, and standalone PPSK are unavailable. See
[ADR 0006](../adr/0006-standalone-omada-emulator-replay.md) for evidence.
