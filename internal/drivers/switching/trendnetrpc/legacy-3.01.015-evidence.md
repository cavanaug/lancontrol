# TRENDnet legacy RPC: stock `3.01.015` evidence

TRENDnet publishes separate downloads for these hardware revisions. Each
archive contains a byte-identical `TRENDNET-3-01-015-FW.hex`, an upgrade
procedure, and release notes. The archives do not include standalone stock
web assets or an RPC reference. Each revision's published MIB directory
contains `3.00.001`, `3.00.002`, and `3.01.029`, with no `3.01.015` MIB.
TRENDnet's [GPL source catalog](https://www.trendnet.com/support/gpl-source-codes.asp)
lists older `1.00.010` sources for this hardware series.

| Registered draft | Exact stock archive | Published MIBs | Documented port layout |
| --- | --- | --- | --- |
| TEG-082WS v2.5R | [3.01.015 firmware](https://downloads.trendnet.com/TEG-082WS_%28v2.5R%29/firmware/TEG-082WS_FW_3-01-015.zip) | [Vendor MIB directory](https://downloads.trendnet.com/TEG-082WS_%28v2.5R%29/MIB/) | [Eight copper and two SFP](https://www.trendnet.com/support/support-detail.asp?prod=215_TEG-082WS) |
| TEG-284WS v1.5R | [3.01.015 firmware](https://downloads.trendnet.com/TEG-284WS_%28v1.5R%29/firmware/TEG-284WS_FW_3-01-015.zip) | [Vendor MIB directory](https://downloads.trendnet.com/TEG-284WS_%28v1.5R%29/MIB/) | [24 copper and four copper/SFP combo](https://www.trendnet.com/support/support-detail.asp?prod=265_TEG-284WS) |
| TEG-524WS v1.5R | [3.01.015 firmware](https://downloads.trendnet.com/TEG-524WS_%28v1.5R%29/firmware/TEG-524WS_FW_3-01-015.zip) | [Vendor MIB directory](https://downloads.trendnet.com/TEG-524WS_%28v1.5R%29/MIB/) | [48 copper and four copper/SFP combo](https://www.trendnet.com/support/support-detail.asp?prod=250_TEG-524WS) |

The [vendor family guide](https://downloads.trendnet.com/TEG-082WS_%28v2.5R%29/UG/Web_Smart_Switch_Series_User_Guide_11122020.pdf)
documents loopback detection, port mirroring, cable diagnostics, and remote
syslog. It describes testing copper pairs; SFP ports and the fiber side of
combo ports are outside that operation. None of these four capabilities is
established to be absent from the exact firmware.

## Driver coverage

| Registered draft | Global loop detection | Port mirroring | Cable diagnostics | Remote syslog |
| --- | --- | --- | --- | --- |
| TEG-082WS v2.5R `3.01.015` | Existing draft global read; per-port read and global write open | Read and configuration open | Action open | Read and configuration open |
| TEG-284WS v1.5R `3.01.015` | Existing draft global read; per-port read and global write open | Read and configuration open | Action open, including combo media selection | Read and configuration open |
| TEG-524WS v1.5R `3.01.015` | Existing draft global read; per-port read and global write open | Read and configuration open | Action open, including combo media selection | Read and configuration open |

The vendor demos for [082WS](https://www.trendnet.com/emulators/TEG-082WS_v2.5R/main.html),
[284WS](https://www.trendnet.com/emulators/TEG-284WS_v1.5R/main.html), and
[524WS](https://www.trendnet.com/emulators/TEG-524WS_v1.5R/main.html) serve
the same module revisions for these four pages. They identify candidates to
verify against a stock endpoint, with the following evidence still missing:

- **Loop detection:** The demo's `chunk-2d23773d.05331b4f.js` uses
  `lbdGlobal`, `lbdCtrlEntry`, and `LBDGlobal_Set`. Confirm the exact stock
  port table, global apply behavior, and management/VLAN/LAG guard inputs.
- **Mirroring:** `chunk-1d46bba2.92a5f5a5.js` uses `sysMirror` and
  `MirrGlob_Set`. Confirm stock mask widths, source and destination limits,
  the applicability of management and LAG guards, and whether replacing or
  disabling a session preserves the old configuration.
- **Cable diagnostics:** `chunk-2d0e51fd.d8d269d7.js` reads `sysCableDiag`
  and `cableDiagEntry` and uses `cableDiagLengthinRange`. The vendor's
  `3.00.002` MIBs also use that field; `3.01.029` instead documents
  `cableDiagLengthValue`. Confirm the exact stock result fields, active
  copper media on combo ports, and attribution of the pair results to a
  single requested trigger.
- **Remote syslog:** `chunk-fafeb548.4217d759.js` uses `syslogLogSrv` and
  `SyslogSetViaWeb`. Confirm the exact stock row, including retained
  destinations, and qualify native deletion and restoration separately.
  The demo form does not expose port or transport.

## LACP role

The vendor family guide lists both Active and Passive for trunks. All three
demos use the same
[Trunk Settings module](https://www.trendnet.com/emulators/TEG-082WS_v2.5R/static/js/chunk-2d0e53b0.9cd60487.js).
It labels `laPortChannelMode` `1` Active, `2` Passive, `3` Manual, and `4`
Disabled. The legacy driver reports configured LACP membership but leaves
the role unknown pending exact-stock evidence for that field.
