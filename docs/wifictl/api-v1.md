# Wireless API v1

The [OpenAPI definition](../../schemas/wifictl/v1/openapi.json) references
the mutation, response, and resource JSON Schemas. It describes the
subprocess contract: `components.schemas` defines the payloads, and
`x-cli` maps CLI arguments to stdin and stdout schemas.

Run `wifictl api RESOURCE --host HOST` for a read; the method defaults to
`GET`. Hosts are standalone
management endpoints, not inventory IDs. A subprocess invocation operates
on one host. For OpenWrt, use `ssh://[USER@]HOST[:PORT]` with a known SSH host key.
Do not put management passwords or WLAN passphrases in flags.
For EAP773 v2 offline replay, use `--replay DIRECTORY` instead of `--host`.
The replay returns device, capabilities, WLAN, and optional radio observations
from local emulator-shaped fixtures.

| Operation | `data` |
| --- | --- |
| `device` | Vendor, model, board and firmware where reported |
| `capabilities` | Available bands and qualified operation flags |
| `wlans` | WLANs by SSID with per-radio BSS instances and observable security/VLAN settings |
| `radios` | Radio IDs, bands, configured settings and measured runtime fields |
| `clients` | Association observations with radio/interface and signal when available |
| `neighbors` | Cached observations, with observer and completion metadata |
| `survey` | Per-radio/per-frequency counters in milliseconds with power/noise in dBm where present |
| `scan -X POST --radio RADIO` | Explicit scan, only if advertised by the profile |

Missing fields are unknown. Fields named `_mhz`, `_dbm` and `_ms` are MHz,
dBm and milliseconds, respectively. `utilization_percent`, when available,
is a percentage from 0 to 100. Cached reads do not trigger an active scan.
An observation timestamp does not mean the underlying cache was refreshed
at that time. An empty list means the operation was available but returned
no rows. The first OpenWrt profile restricts triggered scans to an idle,
AP-only `radio1` already operating at 5180 MHz. An aborted scan returns
`complete: false`; `observed_mhz` reports frequencies with fresh BSS
records and may be omitted even when the requested scan completed.

## Configuration and errors

Pass a [mutation document](../../schemas/wifictl/v1/mutation.json) using
`--input -` and choose exactly one of `--dry-run` or `--apply`. `-X` is short
for `--method`. The resource and method must agree with the JSON operation.
The body-only form also accepts the same document and explicit mode.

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
