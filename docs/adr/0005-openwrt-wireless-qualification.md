# ADR 0005: Qualify OpenWrt wireless capabilities independently

- Status: Proposed for owner review
- Date: 2026-12-16

## Evidence

The authorized GL.iNet GL-MT6000 lab AP identified as
`glinet,gl-mt6000`, OpenWrt `25.12.6 r33311-981c978eff`
(`mediatek/filogic`), with `wpad-basic-mbedtls` package
`2025.08.26~ca266cc2-r7`. The runtime status reported two radios, one
2.4 GHz and one 5 GHz, with four AP BSS instances. This is separate from
the existing wired DSA qualification.

The stock `network.wireless` status, `hostapd` client status, and `iw`
radio/survey reads were available. `iw ... scan dump` is treated only
as a cached observation. A separate, explicitly triggered passive scan
was verified on the idle 5 GHz radio at its current frequency of 5180 MHz.
Scope it to that radio and channel and reject scans with associated stations.
The configured WPA1/WPA2 `psk-mixed` setting is kept as a native read
value and must not be mistaken for WPA2/WPA3 transition mode.

The lab WLAN round trip used a temporary 5 GHz WPA2 AP on the existing
guest VLAN 50. Preview made no change; apply and delete passed persisted
and runtime checks. An identical update was a no-op. Credential
replacement verified the saved key and runtime BSS metadata. That does
not establish which key hostapd would accept from a station.

A separate radio round trip changed idle 5 GHz `radio1` from channel 36
at 80 MHz and 20 dBm to channel 44 at 40 MHz and 18 dBm. Both the saved
settings and operating values were verified. In both lab tests the
wireless file was restored byte-for-byte, the original running state was
confirmed, and the wired configuration matched its original digest.

A second lab AP of the same board, firmware, and package ran a temporary
5 GHz WPA2 SSID with separate `wifi-vlan` bindings to existing tagged
VLANs 70 and 1005. A real station associated with each synthetic
passphrase; the Linux bridge forwarding table learned the station
exclusively on the corresponding VLAN in each trial. An incorrect
passphrase failed to associate. VLAN 70 completed DHCP; VLAN 1005 was
verified at Layer 2. A separate `wifictl` dry-run/create/inventory/no-op
update/delete round trip verified native readback. The original wireless
and network files matched their initial digests after each trial.
Association after rotation, host-to-host isolation, and reboot
persistence remain unverified.

## Decision

Treat admin state, runtime carrier, native encryption, and effective
VLAN attachment as distinct observations. Keep passphrases out of
inventory, the JSON API, and diffs. Allow explicit interactive display of
the saved key for one qualified, single-credential managed WPA2 WLAN.
Use named, BSS-scoped `wifi-station` sections for PPSK, with no shared
fallback key. For distinct VLANs, set the effective `vid` per station
credential and bind named BSS-scoped `wifi-vlan` sections to existing
AP-side network attachments. Require per-station VLAN selection on the
BSS (`dynamic_vlan=2`) with no fallback network. Stage these in the same
wireless UCI transaction and verify the generated hostapd lists and
running netifd bindings. Recheck the original generated lists under the
device lock. The installed reload path can discard hostapd's reload
result, so in-place credential changes report an uncertain outcome when
only saved settings and generated lists are confirmed. The board,
firmware, package and installed generator must match before advertising
the independently tested `ppsk` and `credential_vlan` capabilities.
Resolve a requested VLAN only to an unambiguous existing local AP-side
attachment. Never create a wired VLAN, modify DHCP, or replace the
network configuration to make a WLAN request fit.
Manage named 5 GHz WLAN sections created by this tool. The exact stock
`default_radio1` WPA2 BSS can also be updated in place when the existing
Primary key stays on VLAN 1 of `lan` (`br-lan.1`). Map that key explicitly
during split PPSK and return to the base attachment when only the Primary
key remains. Existing wired access memberships are checked alongside the
tagged path; the transaction never edits them. Other unmanaged sections
remain conflicts. Hold a device-side lock from pre-commit checks through
native verification. Check the boot ID, saved configuration, and runtime
attachments before committing through the private transport.
Report an observed VLAN only when an active netifd attachment maps to a VLAN
device in the running kernel table and the WLAN is operating as an AP.
A logical interface name or numeric suffix alone is not proof of tagging.
A VLAN-zero priority tag is not a VLAN attachment. A WLAN spanning
conflicting attachments does not get a synthesized common VLAN.

Keep RF observations as source data, including the originating radio
and the available counters. No channel planning or inference of a zero
measurement from an absent field. Channel listings preserve the kernel's
disabled, DFS, and no-initiating-radiation restrictions separately.
A triggered scan reports an abort as incomplete and returns only
current-channel BSS rows with kernel timestamps newer than the trigger.
The radio read can report the PHY's permanent MAC from sysfs independently
of the AP's BSSID. Neighbor rows include unambiguous operating widths
decoded from `iw` 6.17 VHT, HE 6 GHz and EHT operation fields. Missing or
ambiguous native values stay unset. The lab read reported both PHY MACs
and widths for 25 of 27 cached neighbors.

The original radio write qualification covered country-unset `radio1`,
fixed channels 36/40/44/48, and HE20/40/80. The writer also supports
fixed-channel HT/HE 20/40 MHz on `radio0`. The stock GL-MT6000 scripts
choose the upper secondary channel below channel 7 and the lower
secondary channel otherwise unless HT40+ or HT40- is explicit. Check
both frequencies, directional restrictions, and the requested fixed
power against the kernel, and repeat the checks under the device lock.
Associated-station counts are advisory. The `radio0` writer is covered
by fixtures and a hardware preview; a hardware apply is still unverified.

The regular transport uses the existing Scrapligo-framed session. A private
write script uses a noninteractive, host-key-verified SSH exec channel. The
second channel checks the original session's boot ID before it receives any
credential-bearing input. The AP's minimal image does not include `stty`;
avoiding the PTY prevents the write payload from entering terminal echo or
shell history. Native stderr does not become a user-facing error.

For lab writes, avoid connected client bands where practical. Save the
original wireless config on the AP itself in a mode-restricted temporary
directory, with no credential-bearing backup copied into the repo or
logged. Restore and compare the original afterward. Do not assume
`wifi reload RADIO` isolates a radio: on this image the script calls
`ubus call network reload` even when passed a radio name.
