# Front-panel view

The `lanctl` shell shows the Ethernet front panel after `connect` when
supported. To refresh it, use `show visual ports`. To see the wireless pane,
use `show visual wireless`. Bare `show visual` requires a pane name.
For a one-shot read:

```sh
lanctl command --host SWITCH show visual ports
```

`show visual vlan` shows the egress untagged
VLAN ID on the middle line inside each jack. Single digits are padded
to align with two-digit IDs. The legend lists VLAN IDs and names to the
right of the chassis, or below it on narrow terminals. The speed key goes
below the chassis. `none` means no untagged VLAN
(the port may still carry tagged VLANs), `++++` means multiple reported
untagged VLANs, and `??` means the port was not reported. Use `show vlan`
to inspect the full membership lists.

`show visual vlan all` keeps the untagged VLAN in the jack face and adds
one line per tagged VLAN in a tail opposite the latch, sorted by VLAN ID
from top to bottom in both rows. SFP tails follow the direction of their row:
downward on the upper row, upward on the lower row. Tagged rows use a dark
slate background in color mode. Jacks without tags don’t grow.
The legend labels the two sections `port-body: untagged` and
`port-tail: tagged`. It appears at the right when it fits, or centered
below the panel on narrower terminals. Below the panel, the section labels
share a row with the speed key when space allows. The right-side layout
separates the legend groups with blank lines.

`show visual lag` shows the LAG group ID inside every configured member
jack, including members that aren't forwarding. Jacks without a group ID
stay blank and use the same link-speed colors as `show visual ports`. The legend
pairs each group ID with its logical interface description when the profile
reports one. Groups without a reported description appear by ID alone.
The legend sits to the right of the chassis when it fits, or below it on
narrower terminals.

The chassis header shows the reported brand and model and draft qualification
when applicable. In `lanctl`, the management hostname or IP address is in
the prompt, not the chassis header. In the port view, hardware, firmware, and bootloader details
appear below the speed legend and share a line when they fit.
The ports pane puts the speed key to the right when space permits, or below
the chassis. It lists supported rates for known layouts. The PoE, VLAN, and
LAG panes and generic layouts list only the rates in use.

Copper jacks and SFP cages are six columns wide and three lines tall.
Copper jacks have a recessed latch in a continuous grey rim. On stacked
layouts, the upper RJ45 jacks face latch-up and the lower jacks face
latch-down, with a blank line separating the two rows. `○○` marks reported
fiber, `▪▪` marks a reported DAC, and an RJ45 module uses the copper jack
shape. Reported fiber and DAC modules
keep their glyph on a black background when the link is down. In
plain text, `down` is shown underneath instead. Active SFP links with
unknown media also use `○○` as a visual default.

The chassis heading shows the device identity at the left and the panel title
(`Visual-Ports`, `Visual-PoE`, `Visual-VLAN`, `Visual-VLAN All`, or `Visual-LAG`)
at the right, with a blank line before the panel details.

In all Ethernet panes, jack color shows **negotiated** link speed. In
`show visual ports`, empty SFP cages and disconnected sockets without a
fiber or DAC glyph have a blank black interior. `na` means the port is
administratively disabled, and `??` marks an unreported link state. Active
links show `up` when the negotiated speed is unavailable.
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

When a known SFP cage has no reported module type, a port description can
hint at its drawing: `sfp-rj45`, `sfp-lc`, or `sfp-dac`. Use a
space-separated word, for example `uplink sfp-dac Core`. Matching ignores
case. Conflicting media hints are ignored. A reported module type or
confirmed-empty cage takes precedence, and link state still comes from the
switch. Use `show interfaces description` to see the configured description text
alongside the current administrative and link states.

All Ethernet panes put a single direction triangle to the right of the port
number and reserve the left side for PoE. An unambiguous active RSTP root
port is marked as an uplink (`09 ▲`).
An RSTP root bridge has no such uplink, and a logical root port does not
mark a physical jack.

With a known physical root port or on the root bridge itself, a port that
reports an LLDP neighbor and is designated and forwarding is marked as a
downlink (`09 ▼`). These arrows describe the local switch's
view of the tree; LLDP does not report the neighbor's spanning-tree state.

In all Ethernet panes, a gray outline PoE marker marks a capable jack that
isn't supplying power. A solid marker marks delivery even when the data link
is down. Yellow means draw is at or below 80% of the port's limit; red means
it's over 80%. Manual and class modes use the configured limit. Auto mode
uses the rated per-port maximum when known. A solid white marker means
delivery is reported but the draw or limit is unavailable. Non-PoE jacks
have no marker. The PoE glyphs require a Nerd Font.

In `show visual poe`, the numbered box to the left of the port label replaces
the bolt when the IEEE type is known. Numbered boxes use a bold yellow
outline regardless of draw. The legend shows `󰎦 802.3af 15W PoE`,
`󰎩 802.3at 30W PoE+`, `󰎬 802.3bt 60W PoE++`, and `󰎮 802.3bt 90W PoE++`.
A capable port with an unknown type keeps its bolt.
The jack contains the live draw, for example `7W`, and stays blank when idle.
The type and speed legends form two columns to the right when space
permits. They stack vertically when only one column fits and move below
the chassis on narrower terminals.
Draw is rounded to whole watts, with `<1W` for positive draw below 1 W and
`?W` for active PoE without a usable wattage reading. Use `show poe` for
the reported wattage and status.

The panel refreshes direction each time it is drawn. Outside the RSTP
root port, an explicit `uplink` or `downlink` in the port description
takes precedence over automatic arrows. Matching ignores case; a
description containing both shows neither. If active RSTP data is
unavailable, the switch-reported management uplink supplies a fallback
arrow when its description gives no direction.
In color mode, the heading, port numbers, and main jack contents are bold.
Tagged VLAN IDs in the tails use regular weight. The direction arrows are amber.

On a port description with a trailing `lag.desc-` field, only the text
before that field is used for direction and SFP hints.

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
| Aruba AP-515 | E0 and E1 side by side (`eth0`, `eth1`); USB is not an Ethernet jack | [510 Series installation guide](https://arubanetworking.hpe.com/techdocs/hardware/aps/ap510/ig/AP-510_Install_Guide_EN.pdf#page=6), Figure 4; native port status |
| NETGEAR GS308T | Two banks of four RJ45 jacks in a single row | [Hardware installation guide](https://www.downloads.netgear.com/files/GDC/GS308T/GS308T_GS310TP_HIG_EN.pdf#page=12), figure 1 |
| NETGEAR GS324T | Two banks of twelve stacked RJ45 jacks, odd above even; `25F` and `26F` to the right of the bottom row | [Hardware installation guide](https://www.downloads.netgear.com/files/GDC/GS324T/GS324T_GS324TP_GS348T_HIG_EN.pdf#page=13), figure 1 |
| TP-Link TL-SG108E v4 | Eight RJ45 jacks in a single row | [V4 user guide](https://static.tp-link.com/2018/201805/20180515/1910012413_TL-SG105E_4.0-TL-SG108E_4.0-TL-SG116E_1.0%28UN%29_UG.pdf#page=9), figure 2-2 |
| SODOLA SL-SWTGW218AS | Eight copper ports and one SFP+ cage in a single row | [Front-panel photo for SL-SWTGW218AS](https://i.ebayimg.com/images/g/lK0AAeSwamJqDP41/s-l1600.jpg), [listing identity](https://www.ebay.com/itm/206285856905) |
| SODOLA SL-SWTGW215AS | Five copper ports and one SFP+ cage in a single row | [SWTG115AS port map](https://github.com/RTLPlayground/firmware/blob/main/doc/devices/PCB-SWTG115AS-V2.0-16030.md#port-overview) |
| Horaco ZX-SWTG124AS | Four copper ports and two SFP+ cages in a single row | [SWTG024AS port map](https://github.com/RTLPlayground/firmware/blob/main/doc/devices/PCB-SWTG024AS-V2.0-17452.md#port-overview) |
| Horaco ZX-SWTGW218AS | Eight copper ports and one SFP+ cage in a single row | [SWTG118AS port map](https://github.com/RTLPlayground/firmware/blob/main/doc/devices/PCB-SWTG118AS-V2.1-17462.md#port-overview) |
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
affect only the drawing. Banks may start at zero; `label_unpadded` preserves
single-digit printed labels such as E1. Set `rows` to `stacked` for upper/lower pairs or to
`lower` for a bank aligned with the lower row. Mark fiber cages with `sfp`.
Use `leading_jack` for an unnumbered socket next to the first bank and
`split_after_columns` for the point where a wide panel splits on a narrow
terminal.
Test the printed labels against the native port IDs. Use a generic map when
the evidence is ambiguous.
