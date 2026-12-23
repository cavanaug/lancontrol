# 0019: TRENDnet global RSTP enablement

Status: Stock browser protocol and local fixtures. The hardware result below
records which directions were exercised on the exact devices.

## TEG-3102WS

On stock `v1.00.16`, the **Network → Spanning Tree → Global Settings → STP**
form has independent **STP State** and **Force Version** controls. Selecting
Enabled unlocks the version selector. Apply sends a single `PATCH /api/stp`
with `enable: true`, `protocol: "rstp"`, and the bridge priority and timers.
The browser omits the MSTP-specific region fields when selecting RSTP and
refreshes the globals and the newly selected protocol's ports on acknowledgement.
The stock bundle hash and official firmware provenance are in
[ADR 0008](0008-trendnet-layer2-qualification.md).

The matched TEG-3102WS also accepts selecting MSTP with the same PATCH
and the form's `configurationName` and `configurationRev` fields. The
driver switches in either direction only from a disabled protocol with the
default MSTP region and no configured instances. It reads the region and
instance table before enabling MSTP and verifies them again after Apply.
When the hardware reports only the configured region, the matched stock
profile recognizes the bridge MAC and revision zero as its default.
The driver retains unedited global settings and compares the configured RSTP
port priority, cost, edge and point-to-point settings before and after Apply.
The exact stock hardware can omit RSTP per-port `enable` in either mode.
Global writes compare that admin setting where the baseline reports it;
the per-port configuration writer still requires a complete row. The
operational read uses `/api/stp/rstp` when RSTP is selected.

## TEG-3284WS

The exact `1.00.003` / boot `2.00.001` unit (authenticated system object ID
`1.3.6.1.4.1.28866.3.8`) reports RSTP as the selected protocol
while global spanning tree is disabled. The **Network → Spanning Tree →
Protocol** form's Apply handler in the stock
`chunk-abc5378a.55ca2395.js` sends a `BatchPost` to `/iss/specific/rpc.js` with
function `STPProtocol_Set`. In RSTP mode it sends the global status (`"1"` for
enabled, `"2"` for disabled), version `"2"`, bridge priority, maximum age,
hello time, forward delay and transmit hold count. It reads the existing
values from `stpProtocolSetting`; it leaves out MSTP max-hop and the separately
managed root and topology-change protection fields.

The [official 1.00.003 archive](https://downloads.trendnet.com/TEG-3182WS_v1/firmware/FW_TEG-3182WS_3284WS_v1%281.00.003%29.zip)
identifies the exact firmware; the stock device's browser assets establish
the request shape and RPC transport. The public emulator has the same form
but a different firmware revision and RPC endpoint, so it is not the
qualification target. The vendor guide's Physical Interface note requires
BPDU passthrough to be disabled on every port when enabling spanning tree.
On this profile the **Network → Physical Interface** form exposes
**BPDU PassThrough** separately from enabling spanning tree. The typed
`bpdu_passthrough` mutation configures one physical port or all physical ports
while spanning tree is disabled. The stock Physical Interface form uses
`Port_Set`, with `phyInfBPDUPassThrough` set to `"1"` (enable) or `"2"`
(disable), and identifies each row by index and media. The driver sends only
changed passthrough settings and verifies the full table and protected state.
The shell exposes the same read with `show spanning-tree bpdu-passthrough`
and stages `[no] spanning-tree bpdu-passthrough` in a configuration session.
A staged change checks the original per-port
passthrough state under the driver write lock.
The scoped driver changes global enablement in existing RSTP mode and
leaves priority, timers, protocol selection and individual ports unchanged.

## Apply boundary

Global RSTP is admitted by `--verified-only` on the matched TEG-3284WS
`1.00.003` / boot `2.00.001`. The separate BPDU passthrough writer and the
TEG-3102WS protocol writer remain draft. Preview sends no native write.
The driver revalidates the authenticated identity, baseline,
link and aggregation state, and protected configuration before Apply, then
verifies native readback. The default requires a quiescent topology with
no active physical links or configured LAG members. During a maintenance
window with local recovery access, the typed API accepts
`expected_live_ports` for these operations. It must match every live
physical port at preflight, again before changing configuration, and at
verification. The shell takes the same explicit list with `expected-live-ports`
when staging a passthrough or spanning-tree change. The stock UI can lose
management access during reconvergence. A failed
acknowledgement or unverifiable state after the request is an uncertain
outcome; a later retry requires a fresh baseline.

## Hardware result

On TEG-3284WS, the bulk BPDU passthrough change was read back as disabled
on all 28 ports before the global RSTP write. A later qualification used
`--verified-only` for the RSTP write, confirmed all five expected active
ports forwarding, and found port 24 was the root port. Native readback
preserved the bridge and port settings; repeat apply was a no-op. On the TEG-3102WS,
fresh reads confirmed enabled RSTP and all seven active ports forwarding
after the single protocol change. The initial Apply on the latter returned
uncertain because the stock RSTP table omitted the admin field; confirmation
used read-only requests and did not resend the write. Neither switch's
startup configuration was saved.

The reverse MSTP transition, BPDU passthrough enablement, and single-port
passthrough changes are covered by stock-UI evidence and local fixtures.

## TEG-3284WS global LLDP

On the same exact profile, the stock Global Settings page's
`chunk-6870a5fc.b22c0576.js` uses `CommonSet` with template `lldpSystem`
and only `lldpSysStatus`. The driver requires the matched page, sends
only that field, and verifies the full global configuration and the
administrative mode, subtype, and TLV mask on all 28 physical ports.
The global enable was applied and freshly read back on hardware;
timers and port settings were unchanged and reapplying was a no-op.
The exact profile admits this writer under `--verified-only`.
