# Wireless implementation plan (historical)

The original December 16, 2026 plan introduced a standalone AP model and
a separate wireless API. Its packaging and invocation proposal was
superseded by the single [operator command](../../lanctl.md). For current
syntax and build instructions, use the [wireless guide](../../wireless/README.md)
and [wireless API contract](../../wireless/api-v1.md).

The implementation qualified OpenWrt and Omada separately: OpenWrt uses
host-key-verified SSH and profile-specific native guards; the Omada
emulator-shaped capture is offline replay, not a live device driver.
Cached observations do not trigger a scan. Keep previews, native apply,
reload, readback, and evidence for client forwarding or persistence
separate. The [wireless support matrix](../../wireless/supported-devices.md)
records what each profile actually qualifies. The decisions and evidence
are in ADRs [0004](../../adr/0004-wireless-command-and-api-boundaries.md),
[0005](../../adr/0005-openwrt-wireless-qualification.md), and
[0006](../../adr/0006-standalone-omada-emulator-replay.md).
