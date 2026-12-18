# Manufacturer firmware audit

Checked on 2026-12-17 Pacific time. The
[embedded catalog](../internal/firmware/catalog.v1.json) records the latest
public stock releases found for hardware revisions of the listed switch
models, alongside any already qualified versions. This includes revisions
with no driver support and models supported only through offline replay.

The sources are the vendors' U.S. English support pages and global English
pages. The catalog prefers a U.S. listing when both are present. The source
link identifies the listing or archive; verify the device's region against
the vendor's release notes. A vendor release does not qualify a build for
live management. Older vendor pages sometimes publish only a build date
rather than the full version shown on the device.

## Newer releases for live profiles

| Model and hardware revision | Qualified build | Latest vendor release |
| --- | --- | --- |
| NETGEAR GS324T v1 | `1.0.0.43` | [`1.0.0.44`](https://kb.netgear.com/000066439/GS324T-GS324TP-Firmware-Version-1-0-0-44) |
| TP-Link ES208G v2.0 | `2.0.0 Build 20260421 Rel.25651` | [`2.0.1 Build 20260820 Rel.22034`](https://support.omadanetworks.com/us/download/firmware/es208g/v2/) |
| TP-Link ES208GP v2.0 | `2.0.0 Build 20260516 Rel.11815` | [`2.0.1 Build 20260820 Rel.22034`](https://support.omadanetworks.com/us/download/firmware/es208gp/v2/) |
| TRENDnet TEG-082WS v2.5R | `3.01.015` | [`3.01.029`](https://www.trendnet.com/support/support-detail.asp?prod=215_TEG-082WS#firmware) |
| TRENDnet TEG-284WS v1.5R | `3.01.015` | [`3.01.029`](https://www.trendnet.com/support/support-detail.asp?prod=265_TEG-284WS#firmware) |
| TRENDnet TEG-524WS v1.5R | `3.01.015` | [`3.01.029`](https://www.trendnet.com/support/support-detail.asp?prod=250_TEG-524WS#firmware) |

NETGEAR's hardware revision comes from its product and firmware archive
labels. The GS308T and GS324T web protocols do not report a hardware revision.
TRENDnet RPC hardware revisions in the catalog are likewise vendor labels.
The catalog does not infer a hardware revision from firmware or bootloader.

## Listing discrepancies and separate release lines

- **SODOLA SL-SWTGW218AS V1.1:** The indexed
  [vendor update page](https://www.sodola-network.com/pages/firmware-updated-for-sodola-managed-switch)
  says “No update (1.9 and above).” It does not identify the newest build for
  V1.1. The catalog retains qualified `V1.9` without a latest-vendor claim.
- **TP-Link TL-SG208PE:** The
  [U.S. page](https://support.omadanetworks.com/us/download/firmware/tl-sg208pe/v1.60/)
  labels the release v1.6. The linked archive explicitly contains a v1.0
  image named `TL-SG208PE(UN) 1.0_1.0.0 Build 20250610 Rel.54994_up.bin`.
  Both observations are recorded for their respective revisions.
- **TP-Link TL-SG3428MP v6.0/v6.6:** The
  [U.S. page](https://support.omadanetworks.com/us/download/firmware/tl-sg3428mp/v6/)
  lists `6.0.5 Build 20230829`. The
  [global page](https://support.omadanetworks.com/en/download/firmware/tl-sg3428mp/v6/)
  also lists a `6.20.0 Build 20231019` migration image; its notes say the
  image changes the reported model to `SG3428MP` and the reported hardware
  revision to v6.20/v6.26. Later releases for that identity have
  [their own page](https://support.omadanetworks.com/us/download/firmware/sg3428mp/v6.20/).
- **TP-Link TL-SG3428X-M2 v1.0/v1.6:** The
  [U.S. page](https://support.omadanetworks.com/us/download/firmware/tl-sg3428x-m2/v1/)
  lists `1.20.2 Build 20240528` under the original name. The
  [migration notes](https://support.omadanetworks.com/en/document/8729/)
  describe a change to the reported hardware revision v1.20/v1.26. The
  [SG3428X-M2 v1.20 page](https://support.omadanetworks.com/en/download/firmware/sg3428x-m2/v1.20/)
  lists `1.20.26 Build 20260804 Rel.2730` for the resulting identity.
- **TRENDnet TPE-7124SBF:** The
  [retail V1 page](https://www.trendnet.com/support/support-detail.asp?prod=105_TPE-7124SBF#firmware)
  lists `1.00.05`. The read-only demo reports `1.00.07` and hardware `v2.0.0`;
  that demo identity is not evidence of a newer retail download.

## Wireless and OpenWrt

- **TP-Link EAP773:** The latest on the U.S. pages is
  [`1.4.2 Build 20261112 Rel.25479` for v1.0/v1.6](https://support.omadanetworks.com/us/download/firmware/eap773/v1/)
  and [`1.5.6 Build 20261112 Rel.09703` for v2.0/v2.6](https://support.omadanetworks.com/us/download/firmware/eap773/v2/).
  The [global v2 page](https://support.omadanetworks.com/en/download/firmware/eap773/v2/)
  lists the EU release `1.5.5 Build 20260831 Rel.07521`. The project supports
  only the recorded standalone v2 emulator, so these are reference releases.
- **GL.iNet GL-MT6000:** The vendor's
  [stock stable channel](https://dl.gl-inet.com/router/mt6000/stable)
  lists `4.11.4`. The supported driver uses upstream OpenWrt, whose
  [latest stable release](https://downloads.openwrt.org/releases/) is `25.12.6`.
  The [upstream target index](https://downloads.openwrt.org/releases/25.12.6/targets/mediatek/filogic/)
  includes the GL-MT6000 image. The OpenWrt advisory compares releases across
  boards independently of the manufacturer's stock channel.
