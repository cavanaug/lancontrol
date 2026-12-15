# Front-panel view

The shell shows the front panel automatically after `connect`. To refresh it,
run `show front-panel`. For a one-shot read:

```sh
switchctl command --host SWITCH show front-panel
```

The chassis header shows the reported brand and model, followed by the
management hostname or IP address in parentheses and draft qualification
when applicable. Hardware, firmware, and bootloader details appear below
the speed legend and share a line when they fit. The legend sits below the chassis
on 48-port switches and on narrow terminals. Otherwise it is centered to the
right. It lists supported rates for known layouts and observed rates for
generic maps.

Jack color shows **negotiated** link speed. A black socket means the driver
reports no link; `na` means the port is administratively disabled, `??` means
no reading, and `up` means the link is up but the speed cannot be shown.
On the TEG-3284WS, the vendor reports the current speed this way for ports
with an active link in Auto mode. The panel shows `up` for a forced-mode
link when the driver has no separate operational-speed reading.
On OpenWrt, the driver reads the kernel's link speed for connected DSA
ports in the selected bridge.
`NO_COLOR=1`, `TERM=dumb`, and redirected output use text labels instead
of ANSI colors.

`▲` marks a port whose description is `uplink` or whose profile supplies a
management-uplink reading. On the TRENDnet TEG-3102WS and TPE-3102WS running
`v1.00.16`, this is the same management-uplink value used by the web UI.
To mark a native port ID just for the current display, use
`show front-panel uplink PORT`. This does not change the switch.

On narrow terminals the panel continues left to right in sections, keeping
each pair of stacked jacks together. The top-row copper latches face up and
the bottom-row latches face down on the stacked layouts shown here. Port
numbers sit above the top row and below the bottom row.

## Physical templates

| Supported model | Layout | Source |
| --- | --- | --- |
| NETGEAR GS308T | Two banks of four RJ45 jacks in a single row | [Hardware installation guide](https://www.downloads.netgear.com/files/GDC/GS308T/GS308T_GS310TP_HIG_EN.pdf#page=12), figure 1 |
| NETGEAR GS324T | Two banks of twelve stacked RJ45 jacks; `25F` and `26F` aligned with the lower bank | [Hardware installation guide](https://www.downloads.netgear.com/files/GDC/GS324T/GS324T_GS324TP_GS348T_HIG_EN.pdf#page=13), figure 1 |
| TP-Link TL-SG108E v4 | Eight RJ45 jacks in a single row | [V4 user guide](https://static.tp-link.com/2018/201805/20180515/1910012413_TL-SG105E_4.0-TL-SG108E_4.0-TL-SG116E_1.0%28UN%29_UG.pdf#page=9), figure 2-2 |
| SODOLA SL-SWTGW218AS | Eight copper ports and one SFP+ cage in a single row | [Front-panel photo for SL-SWTGW218AS](https://i.ebayimg.com/images/g/lK0AAeSwamJqDP41/s-l1600.jpg), [listing identity](https://www.ebay.com/itm/206285856905) |
| GL.iNet GL-MT6000 on OpenWrt | Rear-panel WAN and WAN/LAN 1, followed by pairs of LAN jacks; a WAN socket absent from the DSA inventory has no reading | [Rear-panel photo](https://www.servethehome.com/wp-content/uploads/2025/12/GL.iNet-Flint-2-Rear-1-800x450.jpg), [OpenWrt interface mapping](https://openwrt.org/toh/gl.inet/gl-mt6000) |
| TRENDnet TEG-3102WS and TPE-3102WS | Two banks of four RJ45 jacks and two SFP+ cages in a single row | [Multi-Gig Web Smart Switch Series user guide](https://download.trendnet.com/TEG-3102WS/UG/Multi-Gig_Web_Smart_Switch_Series_Users_Guide_060723.pdf#page=6), product overview and front view |
| TRENDnet TEG-3182WS | Two banks of eight stacked RJ45 jacks and two vertically stacked SFP+ cages | [V1 datasheet](https://downloads.trendnet.com/TEG-3182WS_v1/datasheet/EN_datasheet_TEG-3182WS_%28v1.xR%29.pdf#page=2), product photo |
| TRENDnet TEG-3284WS | Three banks of eight stacked RJ45 jacks and four stacked SFP+ cages | [V1 datasheet](https://downloads.trendnet.com/teg-3284ws_v1/datasheet/en_datasheet_teg-3284ws_%28v1.xr%29.pdf#page=2), product photo |
| TRENDnet TEG-3524S, TPE-3524S and TPE-3524SF | Four banks of twelve stacked RJ45 jacks and four stacked SFP+ cages | [Multi-Gig Web Smart Switch Series user guide](https://downloads.trendnet.com/TPE-3524S/UG/Multi-Gig_Web_Smart_Switch_Series_Users_Guide_082322.pdf#page=11), printed pp. 6 and 10 |
| TRENDnet TEG-7124WS | Eight RJ45 jacks and four SFP+ cages in a single row | [V2 datasheet](https://downloads.trendnet.com/TEG-7124WS_v2/datasheet/EN_datasheet_TEG-7124WS_%28v2.0R%29.pdf#page=2), product photo |
| TRENDnet TEG-S80ES | Two banks of four RJ45 jacks in a single row | [V1 quick installation guide](https://downloads.trendnet.com/TEG-S50ES/QIG/English_TEG-S50ES_TEG-S80ES%28V1%29.pdf#page=4), hardware installation drawing |
| TRENDnet TEG-S50ES | Five RJ45 jacks in a single row | [TRENDnet V1 front-panel photo](https://www.trendnet.com/images/products/photos/teg-s50es_v1/TEG-S50ES_v1_d02_1.webp) |

Other profiles, including other OpenWrt boards and JetStream replay, use a
**generic port map** until their physical layouts and native interface
mappings can be matched to the exact profile. It lists reported port IDs
without claiming physical order or media.

To add a template, record the exact source and revision here. Match it
against the supported identity and test the printed label to native port
mapping—including fiber cages, stacked row numbering, and shared-media
ports where applicable. Use a generic map when the evidence is ambiguous.
