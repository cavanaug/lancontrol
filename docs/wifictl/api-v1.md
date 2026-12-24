# Wireless API v1

Run `wifictl api openapi` for the self-contained OpenAPI document. It
works offline without credentials or a target. The checked-in
[OpenAPI definition](../../schemas/wifictl/v1/openapi.json) references
the mutation, response, and resource JSON Schemas. The offline export
describes canonical one-shot routes and bodies under `paths`, argv under
`x-switchctl-transport`, and the session protocol under
`x-switchctl-transport.session`. `x-cli` describes the legacy one-shot forms.

Run `wifictl api GET /resource --host HOST` for a read. The legacy
`wifictl api RESOURCE --host HOST` form defaults to `GET` and accepts
explicit `-X GET`. Both forms report profile readiness with
`GET /capabilities` or `api capabilities`, respectively. A subprocess
invocation operates on one standalone management endpoint. For OpenWrt,
use `ssh://[USER@]HOST[:PORT]` with a known SSH host key. Use stdin or a
protected body file for WLAN passphrases.
Append `--verified-only` to an API request or session to limit
profile-specific OpenWrt operations to verified firmware builds.
For EAP773 v2 offline replay, use `--replay DIRECTORY` instead of `--host`.
The replay returns device, capabilities, WLAN, and optional radio observations
from local emulator-shaped fixtures.

| Operation | `data` |
| --- | --- |
| `GET /device` | Vendor, model, board and firmware where reported |
| `GET /capabilities` | Available bands, qualified operation flags, and per-radio write and scan support |
| `GET /wlans` | WLANs by SSID with per-radio BSS instances and observable security/VLAN settings |
| `GET /radios` | Radio IDs, bands, configured settings and measured runtime fields |
| `GET /clients` | Associated stations across the AP, including SSID, radio/interface, host hints, signal/noise, and RX/TX details when available |
| `GET /neighbors` | Cached observations, with observer and completion metadata |
| `GET /survey` | Per-radio/per-frequency airtime counters in milliseconds and noise in dBm where present |
| `GET /rf` | Combined device, radios, survey, cached neighbors, and client observations |
| `GET /regulatory` | Saved countries by radio and the effective kernel domain, with PHY-specific overrides when reported |
| `POST /scan --radio RADIO [--frequency MHZ ...]` | Explicit passive scan, only if advertised by the profile |

`GET /rf` reads the same telemetry as the individual operations and never
starts a scan. Device and radio inventory are required. An unsupported
telemetry section is omitted; a supported read that fails is also omitted
and listed in `unavailable`. A successful read with no observations returns
an empty collection. With `--replay`, the report contains the radio sample
when one is present and omits telemetry that the replay cannot supply.

On OpenWrt, `GET /clients` lists stations from the kernel, including
stations on AP/VLAN interfaces, and adds the available `iwinfo` link
observations. `interface` remains the parent AP interface. `vlan` is
present when the station was observed on a reported VLAN interface and
the VLAN assignment was unambiguous. `rx` is traffic from the station to
the AP; `tx` is traffic from the AP to the station. `bitrate_kbps` is the
last reported Wi-Fi link rate, not measured throughput. Width, MCS,
spatial streams, guard interval, byte and packet counts, TX retries and
failures, and station timing are optional. Noise is the radio's noise
measurement. `hostname` and `ip_addresses` are the AP's host hints for
that MAC; a bridged AP may have no hints or may have retained older
addresses. Missing enrichment does not remove the station from the list.

Missing fields are unknown. Fields named `_mhz`, `_dbm` and `_ms` are MHz,
dBm and milliseconds, respectively. `utilization_percent`, when available,
is a percentage from 0 to 100, calculated from `busy_ms / active_ms` over
the driver's counter window. A missing sample does not establish that a
channel is clear. Neither `GET /neighbors` nor `GET /survey` starts a scan.
The legacy `api scan --host HOST --radio RADIO` defaults to `POST` and
also accepts explicit `-X POST`.
An observation timestamp does not mean the underlying cache was refreshed
at that time. An empty list means the operation was available but returned
no rows. On the matched OpenWrt profile, `radio0` and `radio1` can scan
an AP-only PHY. With no `--frequency`, the command scans the operating
channel. Repeat `--frequency` to request specific enabled frequencies on
the same PHY. A selected off-channel scan may briefly interrupt service.
The scan does not change the configured channel.

```sh
wifictl api post /scan --host ap.example --radio radio0 \
  --frequency 2412 --frequency 2437 --frequency 2462
```

`operating_frequency_mhz` is the AP channel at trigger time. `requested_mhz`
lists the scan frequencies and `observed_mhz` lists frequencies with
fresh BSS records. A completed scan can have no fresh records. An aborted
scan returns `complete: false`.

The aggregate `radio_write` and `active_scan` booleans describe whether the
profile offers each operation. Use `radio_capabilities` to find the exact
radio IDs that support it. Each reported radio has `radio_write` and
`active_scan` flags. `scan_frequencies_mhz`, when available, lists the
enabled frequencies reported by the radio's kernel at the time of the
read. For example, here is an abbreviated GL-MT6000 response:

```json
{
  "radio_capabilities": {
    "radio0": {"radio_write": true, "active_scan": true, "scan_frequencies_mhz": [2412, 2437, 2462]},
    "radio1": {"radio_write": true, "active_scan": true, "scan_frequencies_mhz": [5180, 5200, 5220, 5240]}
  }
}
```

These flags describe profile support. Each operation still checks live
conditions. Omada replay reports both flags as false for
the radio status sample; without a sample, the map is omitted.

## Configuration and errors

### Configuration sessions

`wifictl api session --host HOST` uses the same JSON Lines lifecycle as
the [switch automation session](../automation.md#configuration-sessions).
Send one request and read its response before sending another. Use
`stage`, optional `preview`, and `commit`. A successful commit keeps the
session open. A commit can partially apply if it stops after writing;
check the reported step results and reread the AP before retrying. `exit`
discards only pending edits and closes the session. Prior writes remain
applied. Changes depend on the AP driver's qualified batch capabilities.
Omada replay remains read-only.

Stage uses `POST /wlans`, `PATCH` or `DELETE /wlans/{ssid}`,
`PATCH /wlans/{ssid}/credentials`, or `PATCH /radios/{id}`. Put the exact
SSID or radio ID in the path as one percent-encoded segment. Do not put
that same identifier in the body. WLAN credentials go in the stage
body over stdin, never in argv. Applying qualified mutations may reload
the AP. Attempted steps report `persistence.save_mode`, which describes
whether the firmware saves automatically, needs a separate save, or has
unknown save behavior. The OpenWrt session implementation
supports qualified WLAN changes; radio updates use the one-shot API.

Run `wifictl api session --help` for a copyable example that reads the
returned `data.preview_id` and asks for confirmation before committing.

### One-shot configuration

Use the same routes and bodies as session staging. Choose exactly one of
`--dry-run` or `--apply`. Use `--data-file -` for stdin, `--data-file FILE`
for a file, or `-d JSON` (`--data JSON`) for non-secret inline data. Omit all
body flags for `DELETE`. For an item path, encode the identifier as one
UTF-8 segment (`Guest/Lab` is `Guest%2FLab`) and omit its field from the body.

| Method and path | Body |
| --- | --- |
| `POST /wlans` | Desired WLAN, including `ssid`, `security`, `bands`, and `credentials` |
| `PATCH /wlans/{ssid}` | Desired WLAN without `ssid`; `security` and `bands` are required |
| `DELETE /wlans/{ssid}` | None |
| `PATCH /wlans/{ssid}/credentials` | Desired WLAN without `ssid`, including `security`, `bands`, and replacement `credentials` |
| `PATCH /radios/{id}` | One or more radio settings without `id` |
| `PATCH /regulatory` | `{"country":"US"}` for APs installed in the United States; the country is applied to both radios |
| `POST /clients/{mac}/disconnect` | `{"interface":"phy0-ap0"}` using the exact running AP interface from `GET /clients` |

```sh
wifictl api PATCH /radios/radio1 --host ssh://root@ap.example --dry-run --data-file - <<'JSON'
{"channel":36,"width_mhz":80}
JSON
```

#### Disconnect an associated station

On profiles advertising `client_disconnect`, this standalone action matches
LuCI's Disconnect button. It disconnects one MAC and blocks it from rejoining
the selected AP interface for 60 seconds. It does not modify saved settings
or stop the station from joining another interface or AP.

```sh
wifictl api POST /clients/02:00:5e:00:53:01/disconnect --host ap.example \
  --dry-run -d '{"interface":"phy0-ap0"}'
```

Use `--apply` instead of `--dry-run` to act. Apply rechecks the live
association and confirms the station is no longer associated and is listed
in the temporary block list. If either check after the attempt fails, the
result is `apply_uncertain`. The block list confirms presence, not the
remaining time. Client disconnects cannot be staged in a configuration session.

#### Legacy one-shot forms

The resource-first form still accepts a
[mutation document](../../schemas/wifictl/v1/mutation.json) via `--input -`
and one of `--dry-run` or `--apply`. `-X` is short for `--method`.
The resource and method must agree with the JSON operation. The
body-only form (`wifictl api --host HOST --dry-run < request.json`) accepts
the same document. Both forms use the same typed validation and
profile checks as the canonical form.

| Operation in JSON | Resource argument | Method |
| --- | --- | --- |
| `wlan.create` | `wlans` | `POST` |
| `wlan.update` | `wlans` | `PATCH` |
| `wlan.delete` | `wlans` | `DELETE` |
| `wlan.rotate-credentials` | `wlans/credentials` | `PATCH` |
| `radio.update` | `radios` | `PATCH` |
| `client.disconnect` | `clients/disconnect` | `POST` |

The schema describes shape; the CLI also validates effective VLANs, byte
length of SSIDs, credential uniqueness, and profile capabilities.

```sh
wifictl api wlans --host ssh://root@ap.example -X POST --input - --dry-run < request.json
```

```json
{
  "api_version": 1,
  "operation": "wlan.create",
  "wlan": {
    "ssid": "Example",
    "security": "wpa2-personal",
    "bands": ["5ghz"],
    "vlan": 50,
    "credentials": [{"passphrase": "synthetic-example-only"}]
  }
}
```

`wlan.update` and `wlan.rotate-credentials` add an exact `ssid` selector
matching the desired WLAN. `wlan.delete` takes only the selector.
`radio.update` uses `radio: {"id": "...", ...settings}`. Supported operations
depend on the selected profile. An omitted update credential array preserves
the existing configuration; a supplied array replaces it. Rotation is
explicit where write-only credentials are supported. Multiple credentials
require WPA2-Personal and a qualified PPSK capability. Each credential
needs an effective VLAN, inherited from the WLAN or explicitly overridden.
Six GHz requests require WPA3-Personal. Ordinary responses never carry
credential material.

On the qualified GL-MT6000 build, `PATCH /wlans/{ssid}` and
`DELETE /wlans/{ssid}` can also edit named, active AP WLANs created in
LuCI or UCI. This covers single-credential WPA2-Personal, WPA3-Personal,
and WPA2/WPA3 transition on either band. Updates keep the existing
section names and bands. Change `security` to switch modes and omit
`credentials` to preserve the passphrase. A changed VLAN must refer to
an existing qualified attachment. A security change with an explicit
management frame protection override or enabled OCV is outside the
qualified scope. An ambiguous target or a dependent `wifi-station` or
`wifi-vlan` section is rejected.

These edits use the same guarded wireless transaction as managed WLANs.
A one-step configuration session can bind the change to a `preview_id`
and reject later UCI changes. If an in-place credential replacement
saves successfully but the AP cannot confirm hostapd loaded it, the
result is `apply_uncertain`. WLAN creation and the special default-BSS
PPSK update retain their separate write scopes.

On the OpenWrt profile that advertises `ppsk` and `credential_vlan`, use
multiple entries in `credentials` to assign clients to different VLANs
on one qualified 5 GHz WPA2 WLAN. Tagged AP-side networks must have an
existing tagged path; intentional access ports may also belong to the VLAN
when their configured membership matches the kernel. A bare LAN member
must be untagged in the kernel; the driver preserves its live PVID.
The driver does not create wired VLANs, DHCP scopes, or firewall rules.
For a split-VLAN WLAN,
omit both `vlan` and `credentials` to preserve all assignments; supply the
full credential array to change them. The `wlans` read can report the
configured `credential_count` without the passphrases. A split-VLAN WLAN
has no single effective VLAN in inventory.

On the qualified GL-MT6000 build, `PATCH /wlans/{ssid}` can convert the
existing 5 GHz WPA2 `default_radio1` BSS in place when its Primary
attachment is `lan` on `br-lan.1`. Supply the current Primary key with
VLAN 1 and the other keys with their VLANs. Split PPSK does not leave a
shared key or fallback network. To remove a key, send the replacement
array without it. Sending only the remaining Primary key with VLAN 1
restores conventional WPA2 and the BSS's original `lan` attachment.

In this example the first credential inherits VLAN 70, while the second
credential sends clients to VLAN 1005:

```json
{
  "api_version": 1,
  "operation": "wlan.create",
  "wlan": {
    "ssid": "Example PPSK",
    "security": "wpa2-personal",
    "bands": ["5ghz"],
    "vlan": 70,
    "credentials": [
      {"passphrase": "synthetic-first-passphrase"},
      {"passphrase": "synthetic-second-passphrase", "vlan": 1005}
    ]
  }
}
```

For the qualified OpenWrt profile, `radio.update` can set fixed `channel`,
`width_mhz`, and `tx_power_dbm` independently on `radio0` (2.4 GHz)
and `radio1` (5 GHz). Unspecified settings are preserved. For example:

```sh
wifictl api patch /radios/radio0 --host ssh://root@ap.example --dry-run \
  -d '{"channel":6,"width_mhz":20,"tx_power_dbm":17}'
```

Consult the [qualification matrix](supported-devices.md) for radio and WLAN limits.

Set the country separately from the channel:

```sh
wifictl api patch /regulatory --host ssh://root@ap.example --dry-run -d '{"country":"US"}'
wifictl api patch /regulatory --host ssh://root@ap.example --apply -d '{"country":"US"}'
wifictl api get /regulatory --host ssh://root@ap.example
```

This standalone operation reloads wireless and verifies the saved country
and effective kernel domain. Radio applies check every 20 MHz constituent of
the requested width for live restrictions and transmit-power limits.
Channels marked `no_initiating_radiation`, disabled, or unavailable due to
radar cannot be used for AP operation. A 20 MHz channel being available does
not establish that an 80 or 160 MHz block containing it is available.

`dfs_cac_required: true` in a preview indicates that the driver has not
reported all DFS constituents as available. If apply confirms the new
settings were saved and hostapd is performing a radar check on the requested
channel, the response returns `verification: "dfs_cac_pending"` and
`applied: false`. Check `/radios` later for the operating channel.

The radio preview returns `proposed` with the radio ID, resolved channel
and width, and transmit power if a fixed value is configured. Matching
settings return `changed: false` and applying them sends no write.
`operating_before` reports the live primary channel and width used for
the apply guard. If the saved and live primary channels differ, specify
the intended channel explicitly to plan a recovery. A primary that is
already saved but differs from the live primary is not a verified no-op.
After an attempted apply, `operating_after`, when available, reports
the observed primary and width. A different primary in the same wide
channel block does not count as verified. For a
proposed change, `associated_stations` reports the count observed before
the change, if available. Associated stations can briefly disconnect and
reassociate when wireless reloads. Their presence does not block a radio
update. Apply rechecks the qualified AP topology, configuration and channel
restrictions under the device lock. A missing or ambiguous required state
read prevents an apply.

Stdout contains one [v1 JSON response](../../schemas/wifictl/v1/response.json).
Success has `data` and exit status zero. Failure has `error` and nonzero
status; branch on `error.code`, not `error.message`. Treat a missing or
malformed envelope as a failed invocation. A mutation's `changed` means
a delta exists (including a preview); `applied` tells whether it was
applied. If a write's result is uncertain, read current state before
attempting another write. `error.change`, when present, describes the
affected resource and the sanitized change details with verification status
`uncertain`; it does not assert that the operation applied. When
`saved_configuration_verified` is true, the driver read back the intended
saved state. Runtime verification can still be incomplete.

A one-shot `conflict` error includes a machine-readable `reason`, such as
`ssid_already_exists` for WLAN creation (`state_conflict` when no finer
classification is available), and can
include `affected_resources` and
`suggested_readback`.
Both lists contain resource paths; issue `GET` for the suggested readback
paths on the same target before retrying.

For OpenWrt WLANs, `saved_configuration_and_runtime_wlan_metadata` verifies
the saved configuration and the running BSS's observable settings. It
does not prove that a station can authenticate with a new passphrase.
For PPSK, the driver also checks the generated hostapd credential list,
and for distinct VLANs, the generated VLAN file and netifd BSS bindings.
OpenWrt can regenerate these files without confirming that hostapd loaded
the new credentials. An in-place PPSK credential change
therefore returns `apply_uncertain` even if the saved settings and
generated list match. A no-op compares observable configuration; it
does not confirm on-air use of the credentials.

The [resource schema](../../schemas/wifictl/v1/resources.json) defines the
observation and result shapes. The schema paths and the API are provisional
while the wireless implementation is under review.
