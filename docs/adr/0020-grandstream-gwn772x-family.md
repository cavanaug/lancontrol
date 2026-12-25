# 0020: Grandstream GWN772x Layer 2 Lite web family

Status: Implemented for `GWN7721P` (`V1.1A`, qualified on firmware `1.0.7.129` and `1.0.7.128`; upgraded live `1.0.7.105` → `1.0.7.128` → `1.0.7.129` via `switchctl`).

## Context

The Grandstream GWN7721P is a 10-port Layer 2 Lite managed switch (8 × 2.5G
PoE/PoE+ copper ports, 2 × 10G SFP+ ports) with no documented SSH or Telnet CLI
(TCP 22 and 23 are closed on stock firmware). Its standalone management UI is a
Vue/Vite SPA backed by a JSON CGI protocol at `/get.cgi?cmd=<op>` (GET) and
`/set.cgi?cmd=<op>` (POST) with `{code, msg, data}` envelopes.

## Family boundary decision

Create a dedicated `Grandstream GWN772x` web family in
`internal/drivers/switching/grandstream/` rather than reusing any existing
switch family:

- **Public fingerprint:** `GET /get.cgi?cmd=get_product_name` returns
  `{"code":200,"msg":"success","data":{"productName":"GWN7721P"}}` and
  `GET /get.cgi?cmd=get_nonce` returns a challenge nonce without credentials.
- **Authentication and session:** `POST /set.cgi?cmd=login` accepts
  `{"username": user, "password": sha256_hex(user + ":" + nonce + ":" + password)}`
  and returns a bearer token sent in the `Authorization` header. The switch
  enforces a single concurrent admin session (`errorCode: 3`, without kicking
  the active session) with a fixed 60-second (1-minute) idle timeout. The
  driver calls `POST /set.cgi?cmd=logout` on `Close()` and error paths,
  implements `switches.SessionRenewal` for transparent shell re-authentication
  after idle expiry, and takes a per-device `apply` flock only during writes.
- **Identity and layout:** `get_sysinfo` reports `hwVer`, `sysVer`, `bootVer`,
  `devPN`, `devSN`, `macAddr`, and `sysObjID`; `get_port_basic` reports exact
  1-based port IDs and port media types (`1` = 2.5GE, `3` = 10G SFP+). Port
  bitmasks use 1-based bit positions (`1 << pid`).
- **Discovery interaction:** Grandstream's HTTP server returns HTTP 400 (not
  404) for unfamiliar paths such as TRENDnet RPC's `/iss/specific/web_pub_key_data.js`
  probe, where `trendnetrpc` intentionally treats HTTP 400 as a terminal
  `unavailable` error. Registering `grandstreamWeb` ahead of `trendnetRPCWeb`
  in `internal/drivers/switching/registry.go` lets Grandstream match its own
  `/get.cgi?cmd=get_product_name` probe cleanly while preserving `trendnetrpc`'s
  strict HTTP 400 handling.

## Stock behavior and safety boundaries observed on `GWN7721P` `V1.1A` / `1.0.7.105`

- **Port-Based vs 802.1Q VLAN mode:** Out of the box, `get_vlan_state` reports
  `{"enable": 1}` (port-based VLAN mode active, 802.1Q disabled) and
  `get_8021q_vlan` returns no VLAN list. In this mode `VLANs()` returns an
  empty list while `PortVLANs()` still reads `get_8021q_pvid`. Enabling 802.1Q
  uses `POST /set.cgi?cmd=enable_vlan` (`{"enable": 1, "type": 2}`).
- **PoE safety boundary (`FORCED_ON`):** Native PoE modes are `0` (`CLOSE`),
  `1` (`AUTO`, 30 W IEEE 802.3af/at), `2` (`CLASS_MODE`), and `3` (`FORCED_ON`).
  Live hardware testing confirmed two safety facts on `1.0.7.105`:
  1. Disabling PoE (`mode = 0`) clears `userData` to `0`; re-enabling in auto
     mode restores `30000` (30 W).
  2. Native `mode = 3` (`FORCED_ON`) energizes the jack to ~52.9 V without PD
     negotiation (reporting `state = 1` on an empty jack) and on `1.0.7.105`
     retains voltage when switched directly back to `mode = 1` until `mode = 0`
     is applied (fixed by Grandstream in `1.0.7.128`). Therefore `SetPoE`
     decodes `mode = 3` as `"forced"`, refuses `power_limit_watts` as
     `ErrUnsupported`, and supports safe `enabled` and `priority` (`low`,
     `medium`, `high`) transitions only.
- **Confirmed firmware limitations (`FW_Unsupported`):** Stock `1.0.7.105` web
  UI and bundle contain no NTP/SNTP, remote syslog, Dynamic ARP Inspection,
  IPv6/MLD, or dual-image boot selection surfaces.
- **Firmware catalog and upgrade:** Qualified firmware is recorded as
  `1.0.7.128` (`V1.1A`), separately from the vendor's latest release `1.0.7.129`
  checked on `2026-12-24`. Local firmware upgrades (`POST /firmware/prepare`,
  `POST /firmware/deploy --apply`, and `install source client:PATH now reload`)
  validate the `GWNX` image header, family ID (`6`), length, and payload CRC32
  locally during prepare, then capture an off-device `get_cfgfile` backup,
  acquire the firmware lock (`GET /get.cgi?cmd=fwupgrade_request`, which is a
  stateful lock GET), upload to `/set.cgi?cmd=fwupgrade_upload`, run native
  `fwupgrade_verify` (cancelling via `reqFlag: 0` on any non-zero status), and
  commit `fwupgrade_install` (`reqFlag: 1, saveCfg: 1`). On `1.0.7.128`,
  Grandstream changed `get_cfgfile` to format magic `0x24ce8af4` and to export
  running configuration rather than only saved flash configuration, so
  `StartupConfigRead` and `StartupSave` are not bound on `1.0.7.128`.

## Qualification status

- **Hardware-verified on `GWN7721P` (`V1.1A`, `1.0.7.105`, boot `1.0.23`):**
  - Full read-only CLI and Automation API v1 surface (system info, inventory,
    VLANs/PVID, port status/counters/SFP presence, DHCP and static management
    IPv4, LAGs, PoE, LLDP config/neighbors, STP/RSTP/BPDU passthrough, loop
    detection, mirroring, IGMP snooping, DHCP snooping, storm control, port
    QoS, jumbo frames, SNMP metadata, visual front panel, `show running-config`).
  - Reversible live writes with independent readback and baseline restoration:
    `PATCH /system` (`location`), `PATCH /interfaces/1` (`description`,
    `enabled`) plus sole-active-link guard rejection on the uplink port,
    `PATCH /interfaces/1/poe` (`priority`, `enabled` disable/re-enable, plus
    `power_limit_watts` rejection), `POST /interfaces/1/cable-test` (open fault
    on idle copper port 1; active uplink and SFP+ rejections),
    `PATCH /vlans/mode` (`none` ↔ `802.1q`), `POST`/`PATCH`/`DELETE /vlans`
    plus staged `configure session` VLAN edits and PVID/VLAN-1 protection
    guards, `PATCH /mirror-sessions/1` (set and clear), `PATCH /loop-detection`
    (enable and disable), `PATCH /lag-config/LAG1` (static LAG create/reset, LACP/mixed-media/uplink
    rejections, and LAG-member protection on port 1), `PATCH /management/ipv4`
    preview and live same-subnet static round-trip (`.7` → `.8` → `.7` with
    automatic session teardown on the new address and `verification: "verified"`
    MAC/serial readback), `show startup-config` + `POST /startup-config/save --apply`
    (independently decoding the `get_cfgfile` binary key/value flash image and
    verifying `vlans`, `interfaces`, `management_ipv4`, and `system` across
    running vs saved transitions), and `POST /system/reboot --apply` (verified
    same-device MAC/serial and fresh uptime reset from 6329 s to 15 s).
- **Open:** PoE powered-device delivery, populated SFP+ transceiver telemetry,
  and `1.0.7.129` firmware qualification.
