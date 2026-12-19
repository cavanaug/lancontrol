# Native SNMP provisioning: TEG-3102WS

**Goal:** Provision a dedicated native SNMPv3 read-only account through the
existing EOS-style configuration session, so the switch can later serve as a
native comparison endpoint.

**Scope:** TRENDnet TEG-3102WS v1.0R, firmware v1.00.16, through its
authenticated, stock-qualified REST UI. `show snmp` reports agent state and
access metadata; configured community names and secrets are never displayed.
The stock UI uses SHA (SHA-1) and AES-CFB-128. The adapter's SNMPv3
configuration is separate. Fixture qualification only; live changes require
separate approval.

1. Add typed `SNMPConfig` and `SNMPProvisionIntent` in `internal/switches`.
   A candidate consists of one new group, one new user, an existing read view,
   and two environment references for the passphrases.
2. Bind reads and the fixture-qualified writer in `trendnetrest` using the
   existing exact model, firmware, and UI qualification. Provisioning needs
   verified HTTPS; `--verified-only` excludes the writer. Read the six stock
   tables and the target-address list, retain a baseline, and reject
   ambiguous or unsafe enablement.
3. Under the per-device lock, create the user, v3 group membership, and
   authPriv access row with empty write/notify views. Verify each change and
   affected state before the next step. Enable the agent last without changing
   its engine ID. After an attempted write, a failure is `apply_uncertain`.
4. Use `show snmp`, `snmp-server group NAME v3 priv read VIEW`, and
   `snmp-server user USER GROUP v3 auth sha env:AUTH_ENV priv aes env:PRIV_ENV`
   in the existing `configure session`, `show session-config diffs`, and
   `commit --dry-run` workflow. Test redaction, packet-independent native
   readback, stale candidates, and the disabled-agent policy using fixtures.
5. Verify the full repository with `task check`. Qualify the TEG-3284WS and
   GS324T as separate profiles using their own evidence.
