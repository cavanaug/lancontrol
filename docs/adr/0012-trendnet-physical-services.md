# 0012: TRENDnet 3102 physical service qualification

Status: Stock protocol and local fixtures; hardware apply has not been
qualified.

The [stock firmware evidence in ADR 0008](0008-trendnet-layer2-qualification.md)
applies only to the TEG-3102WS and TPE-3102WS v1.0R with firmware v1.00.16 and
protocol v3.01.347. The authenticated board data confirms the front-panel
layout and mirroring session count. PoE also requires the TPE board to report
eight 802.3at ports, no 802.3bt ports, and a 240 W maximum.

- **Mirroring:** `GET/PATCH /api/mirroring`. The stock editor sends all
  session slots, including just the ID and disabled bit for each disabled
  slot. Destination ingress is independent of the RX and TX source lists.
  The driver preserves the other sessions, protects the old and new ports,
  and verifies the whole table plus port dependencies after apply. Logical
  LAG sources can be read and preserved on unchanged sessions; changes
  involving a LAG source or member are blocked.
- **PoE:** `GET/PATCH /api/ports/poe/advanced`. The port's administrative
  bit is separate from the effective enable bit shown by the stock UI.
  The driver writes only the selected port, preserving its schedule
  assignment and any unedited settings. The supported edits are
  administrative enable, priority (`0`–`3`), and a manual 1–30 W power
  limit. Before and after apply it checks the configured budget
  (`systemInfo.budgetUtil`), the complete port setting table, and the
  schedule definitions. It blocks changes on ports delivering power,
  changes that can energize a scheduled port, and changes that could
  overcommit the budget. Operational power readback is device telemetry;
  it does not establish delivered power on hardware.
- **Jumbo frames:** The existing size read remains available. The stock
  update returns a `fileURL` for an asynchronous completion check, and the
  browser saves configuration after completion. No qualified status URL
  format or way to keep the management connection safe during a switch-wide
  link flap was established. No jumbo write service is declared.

The new writes require the existing draft-write gate and per-device lock.
These operations verify running state only; fixture results do not establish
persistence or forwarding behavior on hardware.

## Console spelling

- In global configuration: `monitor session ID source [interface] LIST
  [rx|tx|both]`, `monitor session ID destination [interface] PORT`, and
  `no monitor session ID`. Source defaults to both directions; `none` clears
  the selected direction. Stage both the source and destination before
  committing changes to a disabled slot.
- In interface configuration: `poe disabled` and `no poe disabled` change
  administrative enablement. `poe priority {low|medium|high|critical}` is
  a switchctl extension and maps to the native priorities `0`–`3`.
  `poe limit W watts` selects manual limiting and accepts whole watts.
  There is no command to reset the limit to automatic.
