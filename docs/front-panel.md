# Front-panel view

The shell shows the front panel automatically after `connect`. To refresh it,
run `show visual`. For a one-shot read:

```sh
switchctl command --host SWITCH show visual
```

`show visual vlan` is a read-only prototype that shows the egress untagged
VLAN ID on the middle line inside each jack. Single digits are padded
to align with two-digit IDs. Connected jacks are green at every speed. The
VLAN legend lists IDs and names vertically centered to the right of the
chassis, or below it on narrow terminals. `—` means no untagged VLAN,
`++++` means multiple reported untagged VLANs, and `??` means the port was
not reported. Use `show vlan` to inspect the full membership lists.

The chassis header shows the reported brand and model, followed by the
management hostname or IP address in parentheses and draft qualification
when applicable. In `show visual`, hardware, firmware, and bootloader details
appear below the speed legend and share a line when they fit.
The speed legend sits below the chassis
on 48-port switches and on narrow terminals. Otherwise it is centered to the
right. It lists supported rates for known layouts and observed rates for
generic maps.

Copper jacks and SFP cages are six columns wide and three lines tall.
Copper jacks have a recessed latch in a continuous grey rim. On stacked
layouts, the upper RJ45 jacks face latch-up and the lower jacks face
latch-down. `○○` marks reported fiber, `▪▪` marks a reported DAC, and an
RJ45 module uses the copper jack shape. Reported fiber and DAC modules
keep their glyph on a black background when the link is down. In
plain text, `down` is shown underneath instead. Active SFP links with
unknown media also use `○○` as a visual default.

The chassis heading shows the device at the left and **At-A-Glance** or
**VLAN untagged View** at the right, with a blank line before the panel
details.

In `show visual`, jack color shows **negotiated** link speed. An SFP cage
reported empty has a blank black interior. `—` marks other disconnected
sockets without a known module; `na` means the port is administratively
disabled, and `??` marks an unreported link state. Active links show `up`
when the negotiated speed is unavailable.
On the TEG-3284WS, the vendor reports negotiated speed for active links
in Auto mode. Forced-mode links have no separate operational-speed reading.
On OpenWrt, the driver reads the kernel's link speed for connected DSA
ports in the selected bridge.
`NO_COLOR=1`, `TERM=dumb`, and redirected output use text labels instead
of ANSI colors.

Module detection uses the stock TRENDnet REST SFP information response
on the [qualified builds](adr/0002-trendnet-rest-and-rpc-families.md#rest-evidence)
and recognized compliance values from the NETGEAR GS324T transceiver page
on firmware `1.0.0.43`. On the TEG-3102WS `v1.00.16`, the live check
distinguished an LC module with no link from an empty cage. The GS324T
hardware check had no transceivers to identify.

`show visual` automatically marks the active RSTP uplink with `▲ 09 ▲`
around its jack label when the switch reports an unambiguous root port.
The panel refreshes the role each time it is drawn. An RSTP root bridge
has no such uplink, and a logical root port does not mark a physical jack.

Other ports still honor descriptions containing `uplink` or `downlink`
(`▼ 09 ▼`). Matching ignores case; a description containing both shows
neither. If active RSTP data is unavailable, the switch-reported management
uplink supplies a fallback arrow when its description gives no direction.
Color mode paints only the arrows amber.

The panel follows the physical jack layout for known models, including
top and bottom rows on switches with stacked jacks. Narrow terminals wrap
whole columns so stacked pairs stay together. A 48-port chassis that does
not fit is split into **Left bank** and **Right bank** frames, with any
uplink cages kept on their actual side. Copper and SFP labels appear above
the top or single row and below the bottom row. Ports 1–9 display as
`01`–`09`; use native port IDs when entering commands.

## Physical layout sources

| Supported model | Layout | Source |
| --- | --- | --- |
| NETGEAR GS308T | Two banks of four RJ45 jacks in a single row | [Hardware installation guide](https://www.downloads.netgear.com/files/GDC/GS308T/GS308T_GS310TP_HIG_EN.pdf#page=12), figure 1 |
| NETGEAR GS324T | Two banks of twelve stacked RJ45 jacks, odd above even; `25F` and `26F` to the right of the bottom row | [Hardware installation guide](https://www.downloads.netgear.com/files/GDC/GS324T/GS324T_GS324TP_GS348T_HIG_EN.pdf#page=13), figure 1 |
| TP-Link TL-SG108E v4 | Eight RJ45 jacks in a single row | [V4 user guide](https://static.tp-link.com/2018/201805/20180515/1910012413_TL-SG105E_4.0-TL-SG108E_4.0-TL-SG116E_1.0%28UN%29_UG.pdf#page=9), figure 2-2 |
| SODOLA SL-SWTGW218AS | Eight copper ports and one SFP+ cage in a single row | [Front-panel photo for SL-SWTGW218AS](https://i.ebayimg.com/images/g/lK0AAeSwamJqDP41/s-l1600.jpg), [listing identity](https://www.ebay.com/itm/206285856905) |
| GL.iNet GL-MT6000 on OpenWrt | Rear-panel WAN and WAN/LAN 1, followed by pairs of LAN jacks; a WAN socket absent from the DSA inventory has no reading | [Rear-panel photo](https://www.servethehome.com/wp-content/uploads/2025/12/GL.iNet-Flint-2-Rear-1-800x450.jpg), [OpenWrt interface mapping](https://openwrt.org/toh/gl.inet/gl-mt6000) |
| TRENDnet TEG-3102WS and TPE-3102WS | Two banks of four RJ45 jacks and two SFP+ cages in a single row | [Multi-Gig Web Smart Switch Series user guide](https://download.trendnet.com/TEG-3102WS/UG/Multi-Gig_Web_Smart_Switch_Series_Users_Guide_060723.pdf#page=6), product overview and front view |
| TRENDnet TEG-3182WS | Two banks of eight stacked RJ45 jacks, odd above even; cage `17` above `18` | [V1 datasheet](https://downloads.trendnet.com/TEG-3182WS_v1/datasheet/EN_datasheet_TEG-3182WS_%28v1.xR%29.pdf#page=2), product photo |
| TRENDnet TEG-3284WS | Three banks of eight stacked RJ45 jacks; four stacked SFP+ cages, odd above even | [V1 datasheet](https://downloads.trendnet.com/teg-3284ws_v1/datasheet/en_datasheet_teg-3284ws_%28v1.xr%29.pdf#page=2), product photo |
| TRENDnet TEG-3524S, TPE-3524S and TPE-3524SF | Four banks of twelve stacked RJ45 jacks; four stacked SFP+ cages, odd above even | [Multi-Gig Web Smart Switch Series user guide](https://downloads.trendnet.com/TPE-3524S/UG/Multi-Gig_Web_Smart_Switch_Series_Users_Guide_082322.pdf#page=11), printed pp. 6 and 10 |
| TRENDnet TEG-7124WS | Eight RJ45 jacks and four SFP+ cages in a single row | [V2 datasheet](https://downloads.trendnet.com/TEG-7124WS_v2/datasheet/EN_datasheet_TEG-7124WS_%28v2.0R%29.pdf#page=2), product photo |
| TRENDnet TEG-S80ES | Two banks of four RJ45 jacks in a single row | [V1 quick installation guide](https://downloads.trendnet.com/TEG-S50ES/QIG/English_TEG-S50ES_TEG-S80ES%28V1%29.pdf#page=4), hardware installation drawing |
| TRENDnet TEG-S50ES | Five RJ45 jacks in a single row | [TRENDnet V1 front-panel photo](https://www.trendnet.com/images/products/photos/teg-s50es_v1/TEG-S50ES_v1_d02_1.webp) |

Drawings live under `front_panels` in the
[embedded catalog](../internal/firmware/catalog.v1.json). They are selected by
vendor and model, independently of hardware revision, firmware, and bootloader.
Unknown models or incompatible port IDs fall back to a **generic port map**,
which lists reported port IDs without claiming physical order or media.

To add a template, record the exact source and revision here and add an entry
to `front_panels`. Models with the same drawing and native port IDs can share
an entry. Each bank describes an inclusive range of ports; `id_prefix`
converts a number to its native ID, while `label_prefix` and `label_suffix`
affect only the drawing. Set `rows` to `stacked` for upper/lower pairs or to
`lower` for a bank aligned with the lower row. Mark fiber cages with `sfp`.
Use `leading_jack` for an unnumbered socket next to the first bank and
`split_after_columns` for the point where a wide panel splits on a narrow
terminal.
Test the printed labels against the native port IDs. Use a generic map when
the evidence is ambiguous.
