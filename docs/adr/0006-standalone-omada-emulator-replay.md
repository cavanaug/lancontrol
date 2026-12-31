# ADR 0006: Use an offline replay for standalone Omada

- Status: Proposed for owner review
- Date: 2026-12-16

## Evidence

The [official Omada emulator catalog](https://support.omadanetworks.com/us/emulator/)
lists standalone AP emulators. The
[EAP773 v2 emulator](https://emulator.tp-link.com/EAP773-V2-Emulator/index.html)
serves static browser samples from its `data/` directory. `status.device.json`
reports EAP773 hardware `2.0` and `1.0.0 Build 20251203 Rel. 57193(5553)`.
That is the emulator's advertised identity. EAP610 and EAP245 emulator
assets use different formats and do not qualify for the same parser.

The EAP773's `status.wireless.ssid.json` gives SSID, radio selector, a
security enum and a VLAN field. Its `status.wireless.radio.json` is a
single 2.4 GHz status sample, even though the WLAN table covers three
bands. Preserve ambiguous WPA-Personal and channel-width values as
native observations. A positive VLAN ID is a reported setting; VLAN 0
does not establish a tagged VLAN. The samples do not establish stock login,
session renewal, device writes, read-back, or RF behavior.
The replay uses the emulator's locale dictionary for the reported radio
country and rejects a conflicting radio selector. It preserves native
security labels such as PPSK without inferring credential capabilities.

TP-Link's [standalone/controller feature comparison](https://support.omadanetworks.com/en/document/13322/)
and [PPSK guidance](https://support.omadanetworks.com/us/document/13289/)
do not establish standalone PPSK support. No authorized standalone EAP
was available for association, VLAN forwarding, or negative tests.

## Decision

Use the exact EAP773 v2 emulator identity with small synthetic local
fixtures. Expose typed device identity, WLANs, and the radio status
sample when available through `lanctl api get /radios --replay DIRECTORY`.
Reject a simultaneous `--host`. Expose no mutation, client, scan, survey,
PPSK or per-credential VLAN capability from this replay.

Qualify authenticated stock equipment and the profile's request and
response formats before adding a live Omada connector. Leave controller,
adoption and cloud paths out of scope.
