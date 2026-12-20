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
For EAP773 v2 offline replay, use `--replay DIRECTORY` instead of `--host`.
The replay returns device, capabilities, WLAN, and optional radio observations
from local emulator-shaped fixtures.

| Operation | `data` |
| --- | --- |
| `GET /device` | Vendor, model, board and firmware where reported |
| `GET /capabilities` | Available bands and qualified operation flags |
| `GET /wlans` | WLANs by SSID with per-radio BSS instances and observable security/VLAN settings |
| `GET /radios` | Radio IDs, bands, configured settings and measured runtime fields |
| `GET /clients` | Association observations with radio/interface and signal when available |
| `GET /neighbors` | Cached observations, with observer and completion metadata |
| `GET /survey` | Per-radio/per-frequency counters in milliseconds with power/noise in dBm where present |
| `POST /scan --radio RADIO` | Explicit scan, only if advertised by the profile |

Missing fields are unknown. Fields named `_mhz`, `_dbm` and `_ms` are MHz,
dBm and milliseconds, respectively. `utilization_percent`, when available,
is a percentage from 0 to 100. Cached reads do not trigger an active scan.
The legacy `api scan --host HOST --radio RADIO` defaults to `POST` and
also accepts explicit `-X POST`.
An observation timestamp does not mean the underlying cache was refreshed
at that time. An empty list means the operation was available but returned
no rows. The first OpenWrt profile restricts triggered scans to an idle,
AP-only `radio1` already operating at 5180 MHz. An aborted scan returns
`complete: false`; `observed_mhz` reports frequencies with fresh BSS
records and may be omitted even when the requested scan completed.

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

```sh
wifictl api PATCH /radios/radio1 --host ssh://root@ap.example --dry-run --data-file - <<'JSON'
{"channel":36}
JSON
```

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

On the OpenWrt profile that advertises `ppsk` and `credential_vlan`, use
multiple entries in `credentials` to assign clients to different VLANs
on one managed 5 GHz WPA2 WLAN. Each effective VLAN must resolve to an
existing, unambiguous tagged AP-side network. The driver does not create
wired VLANs, DHCP scopes, or firewall rules. For an existing split-VLAN WLAN,
omit both `vlan` and `credentials` to preserve all assignments; supply the
full credential array to change them. The `wlans` read can report the
configured `credential_count` without the passphrases. A split-VLAN WLAN
has no single effective VLAN in inventory.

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
`width_mhz`, and `tx_power_dbm` independently. Unspecified settings are
preserved. Consult the [qualification matrix](supported-devices.md) for
radio and WLAN limits.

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
`ssid_already_exists` or `radio_not_idle` (`state_conflict` when no finer
classification is available), and can include `affected_resources` and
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
