# ADR 0001: Develop switch profiles from emulator evidence

- Status: Accepted for draft development
- Date: 2026-12-14

## Context

Vendor demos expose switch configuration screens, sample responses, and, in
some cases, the shape of native requests. They can also replace the firmware
backend with static assets or browser-side handlers. For example, the
[TL-SG3424 demo](https://emulator.tp-link.com/TL-SG3424/Index.htm) labels the
dashboard TL-SG3424 but shows a TL-SL5428E hardware identity in its system
summary. A successful-looking demo Apply is not evidence that a physical
switch will persist the change or leave the management path reachable.

## Decision

1. Group profiles by the native login, session, read, and write contracts.
   Put model, exact supported revisions, physical/logical ports, and optional
   capabilities in family profile data. Share parsers or validation when the
   response shapes match; keep distinct transports separate even within one
   brand.
2. Use the same typed inventory and mutation entry points as other switches.
   Aim for parity with the closest supported family: device identity,
   VLAN inventory and editing, interface inventory and editing, and the
   diagnostics the profile exposes. Record missing capabilities individually;
   don't count a menu item as a working resource.
3. For each candidate, record the direct emulator URL, its displayed revision,
   and the observations used to construct sanitized local fixtures. Test
   authenticated identity and port layout, malformed replies, plan/no-op
   write counts, stale state, protected paths, and failed readback. Use stateful
   loopback fixtures to exercise writes without depending on the public demo.
4. Make implemented draft profiles available by default, with their
   qualification visible in device output. `--verified-only` excludes draft
   profiles and offline replay. Existing profiles retain their own checks.
   The default still requires a matching family fingerprint and exact
   identity. Writes require separately qualified protocol evidence and
   retain the driver's protection and verification checks. Keep fixture-only
   work outside network target dispatch when native authentication is still
   unknown; use an explicit local fixture target for offline replay.
5. Move a profile into the supported-device matrix after verifying its native
   behavior on the corresponding hardware. Qualify read and write services
   separately. Management address changes also need identity-verified
   reconnect and a proven local recovery path.

## Alternatives considered

- **One driver per model:** fast for the first device, but duplicates
  authentication, write protection, and parser behavior across close siblings.
- **One web driver per brand:** conflates incompatible login and configuration
  contracts, particularly across product generations.
- **Treat the hosted emulator as a live integration test:** exposes CI to
  changes on a public site and can mistake demonstration data for real
  firmware behavior. A local fixture is reproducible and lets us test failures
  that a public demo cannot reproduce reliably.

## Consequences

Draft capabilities are available for controlled testing before hardware
qualification. Public demos are useful inputs and links to revisit; the
regression suite stays offline and the production support matrix remains
evidence-based. Promotion still needs a physical representative of the exact
profile.
