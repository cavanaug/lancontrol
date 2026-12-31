# Aruba Instant AOS-8 support specification: AP-515

Status: Exact-profile SSH driver. The [wireless support matrix](supported-devices.md#aruba-instant) lists operations verified through Lancontrol, separately from the intake observations below.

## Initial Cluster-mode evidence

On December 29, 2026 PST (December 30 UTC), the bench endpoint was correlated with the AP seen by the upstream switch via LLDP. A read-only SSH session using an operator-confirmed, inspection-only host-key pin identified `AOS-8 (MODEL: 515), Version 8.13.2.0 LSR`, build `95415`. `show swarm mode` reported `Cluster`, and `show aps` listed one AP. This is a one-member Instant cluster, not verified `Single AP` mode.[2][3][9] Hardware revision, orderable SKU, bootloader and exact regional hardware variant were not obtained. The allowed-channel table reported US; that is an effective regulatory observation, not a hardware SKU. The installed build is the qualification candidate, not a vendor-latest claim.

| Scope | Native result | Evidence boundary |
| --- | --- | --- |
| Session | SSH login, interactive `#` prompt, bounded `show` reads and clean `exit`; three sessions completed. An advisory about the default password appeared before the first command's data. | No configuration mode, writes, changes to normal SSH trust, or firmware operations. Account roles/prompt variants not yet qualified. |
| Ethernet | `show port status` listed `eth0` 2.5GE up, `eth1` GE down, and `eth2` USB down. `show port status details` reported index 0 at 2500 Mbps, full duplex. `show aps` identified `eth0` as the uplink. | Two Ethernet jacks plus USB, not a three-port switch. The installation guide identifies E0 as PoE-in and E1 as the second Ethernet port.[1] No AP-side VLAN or switch-service claims. |
| WLAN and BSS | `show network` listed one enabled 2.4 GHz WLAN with no authentication and NAT IP assignment. `show ap bss-table` reported a 2.4 GHz HE20 BSS on channel 1 with 9 dBm EIRP and zero associations. | NAT is not VLAN 1. Profile names, advertised SSIDs, BSSIDs and native port/radio IDs are distinct. Bridged VLANs, security modes and multi-band joins were not exercised.[4][5] |
| Radio and regulatory | `show aps` reported live channel, utilization and noise for `radio1`; `radio0` had no operating sample. `show radio config` contained default 2.4, 5, secondary 5 and 6 GHz profiles. `show ap allowed-channels` reported 2.4/5 GHz rows only for AP type 515. | Use hardware/model and AP-scoped evidence to establish physical radios. Generic profile headings must not create secondary or 6 GHz radios. Empty operating fields do not mean disabled. Do not map configured power bounds or BSS EIRP into a different power quantity.[1][3][4] |
| Clients | `show clients` returned a table with zero associations. | Empty-list behavior observed. Nonempty rows, AP/BSS attribution, signal encoding and direction of reported rates still need evidence before advertising `/clients`.[6] |
| Power | `show ap power-mgmt-statistics` reported `POE-AT`, `No Restrictions`, both radio chains enabled, and 11.2 W consumption. `show aps power-monitor` separately reported 11,301 mW current and min/average/max columns. | AP-reported telemetry, not a meter or the switch's PoE limit. LLDP granted power was reported as zero even while the AP was powered; do not infer deny/no power from that field. |
| Web | Anonymous HTTPS returned a 443-to-4343 redirect on the same host and an Instant UI asset set. The local TLS certificate was not trusted by ordinary verification. | Public fingerprint only. No authenticated browser or REST flow, no API enablement, and no password transmitted over unverified HTTPS. |

The unit reported factory-default status and exposed an open WLAN during the initial inspection. A later read found only a WPA2-PSK WLAN and no open BSS. Lancontrol did not make that change.

During the authorized qualification, `swarm-mode standalone` staged the conversion. It did not change the running mode until the AP was reloaded. After the reload, the same pinned SSH key and endpoint worked, `show swarm mode` reported `Standalone` (manual provision), and the WPA2-PSK WLAN was preserved. The verified Lancontrol build matched `show aps`, `show network` and `show ap bss-table`: two physical radios (`radio0` 5 GHz and `radio1` 2.4 GHz) and their secured BSSs. No management IP, uplink or credential settings were changed.

## Driver boundary and first milestone

Create a separate wireless family, proposed path `internal/drivers/wireless/arubainstant`, and implement SSH first. The native CLI is documented and the commands above were exercised on the exact build. Favor a distinct Scrapligo CLI profile over the OpenWrt shell profile: Instant is not a POSIX shell and should not receive `ubus`, prompt sentinels, or an OpenWrt bridge selector. The Omada backend is an explicit offline replay, not a compatible session implementation. Aruba Instant On, controller-managed ArubaOS, Aruba Central/AOS 10, and native web/REST management are outside the initial driver boundary.

Mode policy:

| Reported mode | Lancontrol scope |
| --- | --- |
| Standalone (`standalone`) | Exact-profile AP-local identity, radios, and WLANs verified over SSH. Additional operations require separate qualification. |
| Single AP (`single-ap`) | Same AP-local model is a candidate, not a separate CLI vocabulary. Admit only after verifying trusted SSH reachability on the intended management interface and parity of the required reads on the exact build. Some Single AP deployments restrict local management on the uplink; reachability is not assumed.[9] |
| Cluster (`cluster`), including one member | Target one physical AP, as in Standalone. Current implementation exposes authenticated identity and mode diagnostics only. Qualify AP-local reads and AP-local writes individually. No virtual-controller target, cluster-wide configuration, assignment, adoption, or mode changes.[2][3] |

The connected shell, one-shot and `wireless-v1` paths use the same opener. Select it with `Vendor Aruba`, `Model AP-515` and a password-free SSH URI in inventory. The hint selects the opener, not the authenticated profile. An SSH banner or `#` alone is not a family match. Verify the host key before resolving/sending a password; use the local provider's origin restrictions. Auth failure and unsupported authenticated identity are terminal: no cross-family or cross-origin credential retry. Model, exact version/build, authenticated mode, and unambiguous local AP identity gate inventory. A member count of one is not a substitute for the mode check. The driver never changes the AP mode. Record board or hardware revision only if established independently; do not infer it from the model string.

Read the reported mode from `show swarm mode`, not from the AP count. Show
`Operating mode: Standalone`, `Operating mode: Single AP`, or
`Operating mode: Cluster` with firmware in `show version` / `show device`,
in both the shell and one-shot commands. On a recognized model/build in a
known but unqualified mode, allow those identity commands and `show
capabilities` without fetching radio or WLAN data. `show capabilities`
names the mode and why the other operations are unavailable; help and
completion must not advertise them. Explicit requests for excluded operations
return an unsupported-mode error naming the detected mode. A missing or
unrecognized mode fails closed rather than defaulting to Standalone. Do not
add a configuration command to change mode or a mode field to the existing
v1 JSON schema as part of the display work.

The managed object is always the physical AP, not its Aruba cluster. Connect
to that AP's own management address. Require an independent AP-local identity
and a unique match to any member record used (for example, hardware MAC plus
management IP or serial). Do not select by table order, the `*` marker in
`show aps`, or the virtual-controller address. For per-AP stanzas or BSS rows,
select only the matched member and fail closed on missing or ambiguous
attribution. Show inherited WLAN policy only where it is independently
established to apply to that AP; distinguish it from AP-local configuration.

Qualify local operations separately on the exact profile. HPE documents
[per-AP hostname](https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Consolidated%20User%20Guide/instant-aos-8-x-help-center/modifying-the-instant-ap-host-name.html)
and [per-AP ESSID/VLAN overrides](https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Consolidated%20User%20Guide/instant-aos-8-x-help-center/essid-and-vlan-configuration.html)
as distinct from [configuration propagated by the virtual controller](https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/preface/access-iap-cli.htm).
Do not reuse a Standalone writer unless its effect is proven AP-local in
Cluster mode. Test a directly connected non-conductor and a separate peer;
compare both APs and shared configuration before and after a changing write,
then test no-op and reversal. Verify local reads on a real multi-member
cluster before `--verified-only` admission. Whole-cluster copy/restore and
any change that would affect other APs remain out of scope. Any member-only
copy/restore would require a separately qualified format and scope check.

Use fixed, allowlisted commands and a scoped prompt; never expose native CLI passthrough. Handle first-read notices, echo, wrap, pager behavior, clean teardown, command errors, timeouts and bounded output. Keep raw CLI/REST responses out of normal logging. Parse whole tables and cross-check identity joins; if RF/channel/width is absent, leave the typed field absent. Do not include credentials, serials, client data or live addresses in fixtures. Source and profile qualification are distinct: use the project's draft/`--verified-only` policy until native parity is checked through the new Lancontrol build itself.

| Operation and public surface | First deliverable | Gate |
| --- | --- | --- |
| Identity and capabilities: `show version`, `show capabilities`, `/device`, `/capabilities` | Exact `515`, `8.13.2.0 LSR`, build `95415`; qualified bands and reads only. | Check malformed version, unknown build, no-match, auth failure, wrong mode/scope, and unsupported or ambiguous inventory. |
| Radio/status: `show radios`, `/radios` | AP-scoped hardware radio IDs; active channel/width and measured fields when supported. | Establish stable BSS-to-radio join and inspect a populated 5 GHz sample before claiming that operating path; do not equate `-` or generic profiles with physical state. |
| WLANs: `show wlans`, `/wlans`, `show visual wireless` | Read WLANs and active BSS via `show network` and `show ap bss-table`; use the existing typed WLAN/BSS model. | Distinguish configured vs active/hidden rows, native security strings, bridged vs NAT assignment, duplicate profile/SSID names, multiple BSSs and missing columns. No credential reads. |
| Clients / RF / regulatory | `--verified-only` native and `wireless-v1` comparisons passed for an empty client table, cached neighbors on both radios, and effective country US. Populated client rows are fixture-tested. | Client signal and directional rates remain unset. Survey exposes cached per-channel utilization, not cumulative airtime or an active scan. |
| AP Ethernet and power | `--verified-only` Ethernet status verified through the console and `switch-v1` `/interface-status`; native `eth0` and `eth1` only. | Wired port profiles, uplink VLAN and datapath PVID are different native scopes. No per-jack VLAN or wired writes are inferred. AP PoE mode/restrictions and watts are separate telemetry; do not bind switch PSE controls. |

## Later qualifications

- JSONL stage/preview/commit reuses the one-shot WLAN guards and
  per-device lock. Stateful fixtures verified a single managed band change,
  no-op reapply, stale or foreign preview refusal, and an uncertain native
  commit without retry. The built `lanctl` passed live `--verified-only`
  testing on a temporary secured WLAN: missing and wrong preview IDs
  rejected, preview made no edits, apply changed 5 GHz to dual band, reapply
  was a no-op, and reversal restored 5 GHz. Independent native reads verified
  WLAN, BSS, VLAN and rule state and unchanged unrelated WLAN inventory.
  Sanitized display returned byte-for-byte after reversal and again after
  cleanup, with no pending edits. The session did not request a startup
  save. The band-only request omits credentials; file restore is separate.
- Staged deletion of one managed WPA2 WLAN passed live under
  `--verified-only`. Test1 rejected preview as unmanaged; missing and wrong
  preview IDs were refused without staging. The correct preview described
  removal without changing the AP. Commit removed the temporary profile,
  BSS and ACL; the saved WLAN profile list and unrelated running state
  were unchanged. Reapplying was a no-op. Fixtures additionally reject
  when the target appears or disappears after preview, the other secured
  WLAN disappears, or the commit operation differs from the preview.
- A separate live test under `--verified-only` changed the temporary WLAN
  from 5 GHz-only to 2.4 GHz-only and back through both JSONL and one-shot
  `PATCH /wlans/{ssid}`. The stock profile and BSS table agreed on the
  target band, VLAN and access rule were preserved, and reapply and preview
  made no changes. The selected sanitized stanza showed only the configured
  band. Cleanup restored the original sanitized output byte-for-byte and
  left no test profile, ACL, BSS or pending changes. This qualifies WLAN
  band selection, not configuring the radio or restoring a backup file.
- A profile-name-only native comparison proved the source distinction:
  after `commit apply no-save`, the temporary WLAN appeared in native
  `show running-config` but not in `show backup-config`. The saved WLAN
  profile list did not change during the test, and both profile lists
  matched their initial baselines after cleanup. No credential contents
  were needed for this comparison. Do not treat saved flash as a source
  for loaded WLAN credentials.
- A separate running-key probe created a temporary WPA2 profile with a
  freshly generated test passphrase and compared two successive scoped
  `show network <profile>` reads in memory. Neither value matched the
  configured test passphrase, and the two values differed even though the
  WLAN configuration did not change. No values were logged. The scoped
  detail therefore proves neither a recoverable key nor stable equality;
  it is not a source for export or a credential-restore no-op check.
- On the same firmware, the privileged `show running-config no-encrypt`
  view returned the exact key of a temporary unsaved WPA2 WLAN on two
  successive reads. The probe matched only the generated test key; it did
  not retrieve unrelated keys or unrestricted plaintext configuration.
  A separate filtered read preserved the profile, ESSID, security mode
  and test key together. Ordinary `show running-config` did not match the
  plaintext canary, and `show backup-config` did not contain the unsaved
  profile. The ordinary filtered view also preserved blank WLAN stanza
  boundaries and returned 128 and 48 hex digits for different profiles.
  The copy-only reader checks the opaque view before reading the privileged
  view, cross-checks both against independent loaded inventory, rejects
  equal opaque/plaintext values, and rechecks configuration and pending
  state. A native `Default VLAN` row has an empty scoped VLAN field and no
  `vlan` statement in the running stanza. The file records `vlan default`
  for comparison; it does not assign that policy a VLAN ID. The export
  scope is enabled WPA2 employee profiles with CLI-safe shared passphrases
  and a confirmed numeric or default VLAN policy. No keys were logged.
- On the AP-515, the built `lanctl command --verified-only` exported the
  temporary dual-band WPA2 WLAN alongside an unchanged default-VLAN WLAN,
  using one protected key per profile. After a separate native change to
  5 GHz only, a wrong-key `--apply` was rejected and `--dry-run` left the
  baseline unchanged. With the correct key, `--apply` restored both bands.
  Independent SSH confirmed the profile, BSS, ACL,
  synthetic credential and unrelated WLAN; reapply was a no-op and a new
  export was byte-for-byte identical. The temporary WLAN/BSS/ACL were
  removed; no pending edits remained and no startup save was requested.
  Ordinary `show running-config` remained sanitized.
- File restore changes band policy on one existing idle managed WPA2 WLAN
  if its key and numeric VLAN already match, replaces a passphrase on an
  idle managed 5 GHz-only WLAN with unchanged numeric VLAN, or recreates
  one missing managed 5 GHz WPA2 WLAN. Default-VLAN profiles
  and displayed RF policy in the file are comparison-only. The apply lock
  covers fresh baseline checks, exact pending commands, pre-commit running
  comparison and readback.
  Fixtures reject VLAN, credential, RF and pending drift, including drift
  in an unrelated default-VLAN credential. Staging drift prevents commit;
  post-commit readback drift reports uncertainty without retry.
- A second hardware cycle exported a managed 5 GHz WLAN, deleted it,
  and independently confirmed its profile, BSS and ACL were gone. `copy`
  refused an unsupported dual-band create and the wrong backup key;
  dry-run planned one create without writing. Apply recreated the profile,
  BSS and ACL with the original key and VLAN, reapply was a no-op, and
  re-export matched byte-for-byte. The unrelated default-VLAN WLAN and
  saved profile list stayed unchanged. Fixture tests also reject changes
  to the comparison baseline between reads or before commit, grouped
  creation, and attempts to interchange API and file previews.
- The passphrase-only file cycle used a different loaded key on the same
  5 GHz WLAN as its destination baseline. Wrong local backup key and a
  combined key/band change were refused. Apply restored the original key,
  independent SSH verified prior and replacement values in memory, reapply
  was a no-op, and re-export reproduced the original protected bytes.
- `show system` and switch-v1 `/system` combine uptime from `show version`,
  serial from the qualified local `show aps` row, and configured `name` from
  a filtered running view. The system name and local AP label may differ.
  `show ntp status` supplies the selected peer and stratum; the configured
  list comes separately from `ntp-server` and may be empty in factory mode.
  The shared NTP writer applies a comma-separated explicit peer list (or
  removes the override to return to defaults), checks pending and running
  state under the AP write lock, and does not save. Public `PATCH /ntp`
  on hardware refused unsupported version options, previewed without a
  write, applied one peer, verified the native list and EOS stanza,
  returned no change on repeat, and removed the peer. Saved state and the
  unrelated WLAN were unchanged. This verifies configuration, not sync to
  the new peer. Wired settings remain outside the wireless file backup.
- One-shot switch-v1 `PATCH /system` is qualified for the system name only.
  The native delta is one `name` command. Live preview left the original
  name in place; apply changed the configured name and corresponding EOS
  `hostname` line, repeated apply was a no-op, and reversal restored the
  original. Location was refused. Saved state and the WLAN were unchanged.

- Native `show interface counters` supplies separate rows for `eth0` and
  `eth1`, even when both have the same reported hardware MAC.[11] Use
  the native port ID and media, not that MAC or row order, for attribution.
  Both typed routes and connected/one-shot counter displays passed under
  `--verified-only`; independent native before/after reads bracketed the
  typed packet, octet, discard, and error values and showed traffic advancing
  on `eth0`. Error/discard parsing with nonzero values is fixture-tested;
  the live error and discard totals were zero. Do not report native high-
  capacity or packet-class counters from this table, and keep the Ethernet
  reader out of the configuration document.
- `show survey` and `GET /survey` read the channel-utilization column from
  native `show ap arm rf-summary`.[10] Reads bracket the sample with local
  mode, identity and operating-channel checks and fail on drift. Noise units
  and cumulative airtime are not established by that table. Independent
  stock and `wireless-v1` reads on the exact AP-515 profile matched all
  sampled channel identities, both active channels, and stable utilization
  values on both radios; fixture tests cover malformed data and scope drift.
- A filtered `show amp-audit` read of the single local `per-ap-settings`
  stanza identified access mode and no channel override (`0 0`) on both
  radios.[14][15] The built CLI displayed `channel auto` on each band under
  `--verified-only`, even though the radios reported nonzero operating
  channels. `wireless-v1` `GET /radios` exposes the same policy as
  `configured.channel`, separately from operating `channel` and `width_mhz`.
  Fixtures distinguish a manual or unknown override from Auto
  and omit RF policy if the audit is ambiguous or belongs to another AP.
  The live fixed-channel experiment stopped in preflight because clients
  were associated. No RF changes or restart were attempted. Fixed channel,
  channel width, power and returning a manual override to ARM still need
  hardware qualification before binding a writer.
- Native lab WLAN cycle: a temporary WPA2-Personal profile was staged with the
  profile disabled until a key was set, enabled, changed from 5 GHz to dual
  band and back, and deleted. `commit apply no-save` was followed by separate
  network/profile, BSS and access-rule reads. Trusted SSH readback confirmed
  no test WLAN, BSS, ACL or pending edits and the original secured WLAN intact.
  The Scrapligo prompt and typed preflight (stock `Disabled` flags and ACL
  metadata before the rules table) were corrected and regression-tested.
  Public `PATCH /wlans/{ssid}` with `--verified-only` passed read-only preview,
  apply, independent readback, no-op reapply and reversal in both directions.
  A mismatched VLAN request was rejected without a running change. The
  sanitized running-config changed with the band and returned byte-for-byte
  to the original display after reversal. This was a display cycle, not a
  configuration-file restore; protected export refused without replacing an
  existing local file.
  Public `DELETE /wlans/{ssid}` with `--verified-only` subsequently passed
  read-only preview, apply, independent profile/BSS/ACL readback, and no-op
  reapply on the temporary WPA2 WLAN. An unmanaged WLAN was rejected before
  staging. Deletion requires an idle managed target and another active WPA2
  WLAN; a fixture verifies refusal for the last secured WLAN and uncertainty
  rather than a retry if the native access rule survives the commit.
  The opaque passphrase representation is not stable across reads and is
  not evidence of equality, client authentication, or reboot persistence.
- Public one-shot `POST /wlans` passed `--verified-only` on the same exact
  Standalone build. It verifies the reserved profile, SSID, and ACL names
  are unused, checks clean staging, and stages an employee WPA2 5 GHz
  profile disabled until its shared key and numeric VLAN are configured.
  The driver compares the exact pending delta and both running snapshots
  under the write lock, then applies without a startup save.[16][17]
  Independent native readback verified the profile, BSS, ACL, and the
  synthetic shared key. Unsupported band, unmanaged SSID and duplicate
  create were refused. The protected file cycle also passed with a WLAN
  created by this public route, and cleanup removed only the test WLAN.
  This does not establish association, VLAN forwarding, or key replacement.
- The verified-only JSONL session also passed one secured 5 GHz
  `POST /wlans`. Missing and wrong preview IDs and unmanaged SSID overlap
  were rejected; exiting a previewed draft did not create a WLAN. A valid
  preview became stale after another connection created the target and
  was rejected before staging. A fresh session created the temporary WLAN
  from a verified empty baseline, and independent SSH verified its profile,
  BSS, ACL and synthetic key with the saved profile list unchanged. A
  duplicate create was rejected. Fixtures also reject changed request
  credentials and VLAN, unrelated credential drift, and foreign previews.
  Cleanup left no temporary profile, BSS, ACL or pending configuration.
- Managed WPA2 passphrase-only `PATCH /wlans/{ssid}` passed through both
  one-shot and JSONL with `--verified-only` on an idle 5 GHz-only WLAN with
  an unchanged numeric VLAN. Preview did not write or disclose credentials.
  Apply and reversal verified the intended loaded passphrase and absence
  of the prior one; reapplying the same key was a no-op. The native BSS,
  ACL, and VLAN policy, sanitized display, saved WLAN list, and unrelated
  secured WLAN stayed unchanged. JSONL refused missing/wrong preview IDs
  and rejected a previously valid preview after a competing key update.
  Fixtures cover associated-client refusal, unrelated key drift, failed
  readback, and a lost commit acknowledgement without retry. This does not
  qualify client association, PPSK, or 2.4 GHz or dual-band key replacement.
- Web/REST: HPE documents the Instant 8.12 REST API as disabled by default, with cluster access through the conductor; monitoring can wrap CLI text.[7] The AP's actual REST settings and authentication were not tested. Do not enable REST to bootstrap support or infer its wire protocol from HTML. Qualify browser or official HTTPS independently with trusted TLS and normal session teardown if it offers concrete value beyond SSH.
- Configuration: first prove a narrow sanitized running-config source that does not retrieve credentials. Then qualify individual AP-local WLAN/security, management uplink/bridge VLAN, and RF operations separately. Leave cluster configuration to Aruba's native tools. Before any future Lancontrol write, recheck mode under the write guard so an AP switched into Cluster mode cannot receive a standalone edit. Do not map Aruba automatic channel/power bounds to a fixed radio setting or infer hardware privilege from the prompt. Require a separately approved lab change, guarded preview/apply, independent readback, no-op reapply, and preservation of affected state before binding a writer.
- Local MPSK: HPE documents support for up to 24 local string passphrases per qualifying SSID.[8] The exact Standalone profile now has draft-only managed creation: 5 GHz WPA2 with two to four CLI-safe passphrases and an explicit VLAN for each key. A public one-shot apply verified four distinct synthetic keys, VLAN roles 1, 40, 50 and 70, and an active BSS; the test objects were removed and the saved WLANs were unchanged. This does not verify station VLAN assignment or forwarding, and does not qualify rotation, update, deletion, secret copy/restore or RADIUS-backed MPSK. Entering the native `MPSK-local` mode can leave an empty running object even when pending configuration is discarded. Preview is read-only; after a failed apply inspect before retrying and never silently adopt an existing namespace.
- Lifecycle: native export, restore, activation/save, reboot and firmware handling each need their own evidence. HPE documents the native `instant.cfg` export and `show backup-config`, which refers to saved flash configuration.[12][13] Qualify the native artifact separately. Do not substitute it for loaded WLAN credentials or use whole-device restore as a guarded Lancontrol merge. Do not use a build from a different model, region or release as an admission substitute.

Acceptance: verify fixed-command and host-key/auth behavior in loopback fixtures (including real PTY framing); drive help, one-shot reads and `wireless-v1` from the actual executable; compare each successful typed read against the same stock SSH command on the same profile. Verify that a one-member Cluster reports `Cluster` in identity output and that an excluded WLAN or radio request sends no inventory commands. Exercise empty, populated and malformed rows and scope changes without any native writes. Run `task check` and `task build`; update the wireless support matrix only for operations that pass. No driver code or activation was part of this intake.

## Wired parity references

Compare the verified-only contract with the NETGEAR GS324T `1.0.0.43`
and TRENDnet TEG-3284WS `1.00.003`, not the union of their stock UI features.
The reference switches were read-only during comparison. The AP-515 has
Ethernet status/counters, system inventory, hostname edits, and NTP peers.
LLDP neighbor read returns native per-port details; both ends of the AP's
uplink advertised each other. The native AP reports per-port LLDP state, not
the complete switch-wide configuration or local identity resource.

Remaining targets include management IPv4 (DHCP/address/mask/gateway have
native evidence; DNS and safe address-change recovery do not), remote
syslog, effective wired VLAN and port policy, and safe lifecycle operations.
Review native forwarding and MAC-learning, loop protection, multicast,
DHCP bindings, mirroring, and web-management controls separately rather
than inferring either support or absence. The native spanning-tree probe
found no STP device on this two-port AP; do not emulate the reference
switches' global RSTP control. Wired VLAN profiles describe configured
policy; the default uplink does not enforce that profile unless explicitly
enabled. `show uplink-vlan` instead describes management VLAN tagging. Do
not treat either one alone as the jack's effective VLAN membership.

HPE's [Instant `show running-config` reference](https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/showrunconfig.htm)
describes the running configuration, including applied changes that have not
been saved. Keep the [pending list](https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/sh-uncom-conf.htm),
[commit modes](https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/c/commit.html),
and [backup view](https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/s/show-backup-config.html) separate.

The read-only `show vlan` view uses the shared EOS column order. HPE
documents [`show vlan`](https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/show-vlan.htm)
as an SSID VLAN name-to-ID table and [`vlan`](https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/vlan.htm)
as a case-insensitive name mapping, not a switch membership command. On
the exact AP-515 build, the running `vlan-name NAME` / `vlan NAME ID` pair
supplies one typed ID/name mapping to the EOS renderer and definitions API.
Use the Instant reference rather than assuming the Mobility Conductor's
VLAN-pool syntax or semantics apply. Lancontrol joins
the native VLAN name mappings to wired datapath devices identified by
`show datapath bridge` and `show datapath vlan`. `show uplink status`
resolves the redundancy bond to its single active jack when known (for
example, `eth0` is E0). Otherwise it is shown as `uplink bond`, not as
membership on both jacks. On the default unoverridden trunk, `Tagging`
distinguishes native VLAN 1 from tagged VLANs. The WLAN profile and Local
MPSK role configuration can identify additional VLANs even when there
are no datapath entries; those are explicitly marked `(configured)`.
Unnamed internal Internet-SNAT VLANs are not Ethernet inventory. The view brackets the VLAN
table with wired device inventory and checks every wired member's VLAN
count, so a missing row or changing topology fails instead of printing a
partial table.

`show interfaces switchport` joins the two jacks in `show uplink status`
to the configured [`show wired-port-settings` assignments](https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/s/show-wired-port-settings.html).
The [uplink
enforcement command](https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/uplink-enf-wired-port.htm)
documents the implicit trunk, its override exceptions, and reboot semantics.
The [Ethernet VLAN setting](https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/enet-vlan.htm)
defaults to 1 and is not the [management tagging setting](https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/uplink-vlan.htm).
The shared VLAN table and the switchport policy are verified on hardware
in the active bond case; the E1 downlink case and explicit overrides are
tested with native-response fixtures. Neither the standard membership API
nor the visual VLAN overlay infers tagged and untagged members from these
views.

On the reference GS324T the visual ports and both VLAN panes worked; the
TEG-3284WS also supported the LAG pane. The AP supports the physical E0/E1
ports pane and the wireless pane. It labels the management uplink only
when the active Ethernet path is attributable to exactly one physical
member. The stock AP reported no LACP configuration on the bench, even
though the two jacks belong to its WAN redundancy bond. Qualify a real
LACP link and exact wired VLAN membership before advertising their panes.

## Sources

[1] https://www.arubanetworks.com/techdocs/hardware/aps/ap510/ig/AP-510_Install_Guide_EN.pdf
[2] https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/sh-swarm-state.htm
[3] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/s/show-aps.html
[4] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/s/show-ap-bss-table.html
[5] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/s/show-network.html
[6] https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/show-clients.htm
[7] https://arubanetworking.hpe.com/techdocs/Aruba-Instant-8.x-Books/812/Aruba-Instant-8.12.0.0-REST-API-Guide.pdf
[8] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Consolidated%20User%20Guide/instant-aos-8-x-help-center/local-multiple-psk-operating-mode.html
[9] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Consolidated%20User%20Guide/instant-aos-8-x-help-center/converting-an-instant-ap-to-single-ap-mode.html
[10] https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/sh-ap-arm.htm
[11] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/s/show-interface-counters.html
[12] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Consolidated%20User%20Guide/instant-aos-8-x-help-center/backing-up-configuration-data.html
[13] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/s/show-backup-config.html
[14] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/s/show-amp-audit.html
[15] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Consolidated%20User%20Guide/instant-aos-8-x-help-center/configuring-radio-settings.html
[16] https://arubanetworking.hpe.com/techdocs/CLI-Bank/Content/instant/wlan-ssid-prof.htm
[17] https://arubanetworking.hpe.com/techdocs/instant-mode/oxygen/Instant%20Command%20Line%20Interface%20Guide/c/commit.html
