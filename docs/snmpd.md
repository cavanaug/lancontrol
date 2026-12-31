# lanctl-snmpd

`lanctl-snmpd` lets an SNMP manager monitor supported Ethernet switches
through the Lancontrol switch drivers. It runs as one executable with one
UDP listener per switch. Multiple listeners can use different ports on one
host or the same port on different local addresses. Provision addresses
separately. Net-SNMP tools are useful for verification and are not required to
run the daemon.

## Deploy with Docker Compose or systemd

The same all-driver build runs in a container or directly on a host. Use one
daemon instance for the switches on a management network. In the monitoring
system, poll the daemon's address and each target's UDP port; label the results
with the target's `id`. Keep that ID stable when a switch moves to a new address.

### Docker Compose

Copy `deploy/snmpd/snmpd.example.json` to `deploy/snmpd/snmpd.json`. Set the
physical switch addresses and usernames, and replace the example
`engine_enterprise` with your assigned IANA Private Enterprise Number.
Create `deploy/snmpd/snmpd.env` as a private environment file with the six
secret variables referenced in the example: `EAST_SWITCH_PASSWORD`,
`EAST_SNMP_AUTH`, `EAST_SNMP_PRIVACY`, `WEST_SWITCH_PASSWORD`,
`WEST_SNMP_AUTH`, and `WEST_SNMP_PRIVACY`.

From the repository root:

```sh
docker compose -f deploy/snmpd/compose.yaml build
docker compose -f deploy/snmpd/compose.yaml run --rm snmpd \
  --config /etc/lanctl-snmpd/snmpd.json --check-config
docker compose -f deploy/snmpd/compose.yaml up -d
```

`listen` refers to the address **inside the container**. The example binds
UDP ports 1161 and 1162 and publishes them on host loopback. Set
`SNMP_BIND_ADDRESS` in the Compose command's environment to the host's
management IP for remote monitoring. Add or remove a published UDP port
alongside its target, then run `up -d` again. If only the mounted JSON or
credentials changed, use `up -d --force-recreate` to load them. Keep the
`state` volume when upgrading or recreating the container. For OpenWrt SSH,
mount the daemon's SSH configuration and keys read-only at
`/home/lanctl-snmpd/.ssh`, accessible to container UID 10001.

### systemd

Install the binary at `/usr/local/bin/lanctl-snmpd` and create a dedicated
system user and group named `lanctl-snmpd`, using
`/var/lib/lanctl-snmpd` as its home. Copy the example config to
`/etc/lanctl-snmpd/snmpd.json` and change `listen` to the host management
address with a distinct high UDP port for each switch. Make the config
readable by the daemon account and put the referenced variables in a
root-owned `/etc/lanctl-snmpd/snmpd.env` with mode `0600`. The unit
provisions the persistent state directory and runs `--check-config` before
starting.

```sh
sudo install -m 0644 deploy/snmpd/lanctl-snmpd.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now lanctl-snmpd
```

Use `systemctl restart lanctl-snmpd` after editing the configuration or
rotating credentials. For OpenWrt SSH, provision the service user's SSH key
and `known_hosts` in `/var/lib/lanctl-snmpd/.ssh`.

### Upgrading an existing deployment

Do not run multiple versions against the same targets, listeners, or
state. Stop the previous instance before replacing it. Keep a private
copy of its configuration and state, and preserve the target IDs, engine
enterprise number, and ifIndex mapping. The daemon accepts the previous
engine state marker and rewrites it when it reserves the next boot count,
preserving the engine ID and advancing the existing counter. The previous
daemon cannot read the new marker; do not roll back by restoring an older
boot counter for the same engine ID.

- **systemd:** Use the current unit, account, and directories described
  above. Update `state_dir` and migrate any custom config, environment,
  or SSH files to the new account with the required permissions.
- **Docker Compose:** Keep the Compose project and `state` volume; do not
  use `down -v`. Update custom config or SSH mount paths before rebuilding
  and checking the new service. The Compose service is still `snmpd` and
  the container UID remains 10001.

## Start the daemon

Build with `task build` or `go install ./cmd/lanctl-snmpd`. Save this as
`snmpd.json`, update the management address and bind address, and make the
three referenced secrets available in the process environment. Create the
state directory before running `--check-config`. Replace the
example `engine_enterprise` with an IANA Private Enterprise Number assigned
to your organization; this is required when any target uses SNMPv3.

```json
{
  "state_dir": "/var/lib/lanctl-snmpd",
  "engine_enterprise": 32473,
  "targets": [
    {
      "id": "core-sodola",
      "listen": "127.0.0.1:1161",
      "switch": {
        "host": "192.0.2.10",
        "username": "monitor",
        "password_env": "CORE_SWITCH_PASSWORD",
        "allow_http": true
      },
      "snmp": {
        "v3": {
          "users": [
            {
              "username": "monitor",
              "auth_passphrase_env": "CORE_SNMP_AUTH",
              "privacy_passphrase_env": "CORE_SNMP_PRIV"
            }
          ]
        }
      }
    }
  ]
}
```

```sh
lanctl-snmpd --config snmpd.json --check-config
lanctl-snmpd --config snmpd.json
```

`--check-config` validates configuration without opening listeners,
writing state, or connecting to switches. Add targets to the same `targets`
array, each with a separate ID, listener, and backend. The default
`verified_only: true` restricts connections to hardware-verified profiles.
The separate top-level `allow_native_snmp_targets` setting defaults to `false`.
It rejects targets with a qualified native interface walk and native traffic,
error, and discard counters: GS308T `1.0.5.12` / boot `1.0.0.1`, GS324T
`1.0.0.43` / boot `B1.0.0.5`, and TEG-3284WS `1.00.003` / boot `2.00.001`.
Other revisions and the TEG-3102WS, whose native walk is unqualified, are
eligible under this rule. Set `allow_native_snmp_targets: true` to proxy
these switches too, for example when comparing native and adapter output.
The worker checks the rule after authenticated discovery on demand, reports
a rejection in the daemon log, and serves no switch data for that target.
`--check-config` does not decide eligibility because it is offline.

SNMPv3 passphrases must be at least eight bytes.
For an OpenWrt SSH target, use a host such as `ssh://root@192.0.2.20/br-lan`,
set `verified_only: false`, and omit `password_env`. This is an explicit
opt-in because the SSH driver admits generic OpenWrt profiles. The daemon
account needs the SSH key and a trusted host key.

If legacy software needs v2c, add
`"v2c": {"enabled": true, "community_env": "CORE_SNMP_COMMUNITY"}` under that
target's `snmp` object.

## Security and state

- **Monitoring client to daemon:** Configure per-target SNMPv3 `authPriv`
  users with SHA-256 authentication and AES-128 privacy. A user can read the
  exposed MIB view on its configured endpoint. SNMPv2c is read-only and
  disabled unless explicitly configured for that endpoint. SNMPv1 is
  unsupported.
- **Daemon to switch:** `switch.username` and `switch.password_env`, or the
  service user's SSH key, are independent of the SNMP credentials. Use a
  read-only switch account where the switch supports one. Supply the secrets
  at startup rather than placing them in the JSON or baking them into the image.
- **Write authorization:** SET is currently disabled, regardless of switch
  login privileges. The [SET shortlist](#standard-set-candidates-and-qualification) describes the proposed
  authorization and verified readback requirements.
- Create the state directory before starting the daemon. Make it writable
  only by the daemon account and keep it on durable local storage. Each
  target ID scopes the engine identity, boots counter, and ifIndex
  reservations. Keep the same ID for the same switch. Restoring an old backup
  of the engine state would roll back its boots counter; provision a new
  engine identity if its latest state is lost.
- Run as an unprivileged user on a high UDP port. Bind to a management
  interface or restrict access at the host firewall. SNMPv3 protects the
  SNMP side; the driver still uses the native switch management protocol.
  A legacy HTTP switch belongs on a trusted management network.

## Refresh and MIB coverage

The daemon connects on demand after an authorized request. Each port-status
read populates the physical interface rows, including supported fields it
wasn't asked for in that PDU. A login supplies `sysDescr`. Reads with usable
cached data return immediately. A request that needs a cold or expired
group can wait up to `poll.timeout` for the refresh, then retry the whole
PDU against the latest immutable snapshot. If usable data doesn't arrive
within that budget, the daemon returns `genErr`.
Keep GETBULK `non-repeaters` in `0..255`; the Go SNMP decoder narrows larger
values to one byte. The listener also caps requests at 255 input bindings.

| Data | Minimum interval between refreshes | Maximum usable age |
| --- | --- | --- |
| Physical ports and link status | 1 minute | 3 minutes |
| Interface traffic counters | 1 minute, independently of status | 3 minutes, with fresh ifIndex mapping |
| System settings | 5 minutes | 15 minutes |
| Authenticated identity | Refreshed at login | 15 minutes |
| Bridge FDB, spanning tree, static VLANs, and port PVIDs | 5 minutes per group | 15 minutes, with fresh bridge-port numbering |
| Local LLDP | 5 minutes | 15 minutes |

`--verbose` logs the age of observations and refresh failures are reported
separately. Idle targets do not generate traffic to the switch.

### Polling and notification limits

The top-level `poll` object applies to all targets. `port_interval` and
`system_interval` set the minimum time between backend refreshes for each
group. `port_max_age` and `system_max_age` set how old a cached sample can be
while the daemon still serves it. `timeout` bounds each backend operation
and defaults to `"5s"`. Omitted fields keep their defaults. Values are
positive duration strings. The daemon requires both refresh intervals
to be at least `"6s"`, and each maximum age must be at least its
corresponding interval.

The deployment example sets `port_max_age` to `"6m"` for a five-minute
scrape cadence, while keeping the one-minute port refresh limit. For
faster updates, a user can set a shorter interval without changing the
timeout or the system refresh policy. For example, to allow a port refresh
every six seconds under demand while accepting samples up to 30 seconds old:

```json
{
  "poll": {
    "port_interval": "6s",
    "port_max_age": "30s"
  }
}
```

The monitoring system still controls when it sends requests. The daemon
coalesces requests for the same group, runs one backend operation at a time
per switch, and leaves idle switches alone even with a short interval.
A full walk can request several separate backend reads. For routine status,
start with a five-minute scrape cadence and keep the maximum age longer than
that cadence. A cold scrape can take longer because the daemon has to
authenticate to the switch and collect the requested data first.

SNMP responses are snapshots, so a link flap that starts and
ends between samples can go unseen. The daemon does not send traps or informs
and does not implement RMON history or alarms. For prompt change
notifications, use the switch's own event feed where one is available.

### Exposed objects

The system group exposes the authenticated description, configured name,
location and contact when reported, and `sysUpTime` measured from the
adapter target's start. The IF-MIB covers physical `ifIndex`, names,
administrative and operational status, negotiated link rates, and aliases
where the driver reports them. EtherLike-MIB reports duplex for an up link
when its negotiated status explicitly includes half or full duplex.

### Interface traffic measurements

The daemon reads the same typed counter data exposed by `api get
/interface-counters` and `show interfaces counters`. The shell also has `show interfaces
counters errors` and `show interfaces counters discards`. An SNMP GET for
interface status alone does not trigger a counter read.

| Source | What is exposed |
| --- | --- |
| TRENDnet REST with the matched stock protocol | TEG-3102WS/TPE-3102WS `v1.00.16`, the 3524 series `v1.00.08`, and TEG-7124WS `v2.00.12` have separate octets, unicast/non-unicast/multicast/broadcast frames, errors, and discards. `rx_64_octets` and `tx_64_octets` supply the high-capacity octets when reported. Profiles already marked draft retain that status. |
| TRENDnet TEG-3284WS and draft TEG-3182WS `1.00.003` | The firmware MIBs define 32-bit octets, unicast, non-unicast, discards, and errors for the web statistics table. That table does not establish high-capacity octets or separate multicast and broadcast counts. |
| NETGEAR GS308T `1.0.5.12` and GS324T `1.0.0.43` | The per-port summary supplies separate inbound/outbound packet errors. Both also have detailed statistics pages; those pages need a qualified read path before the daemon can use them for additional measurements. |
| OpenWrt DSA | Linux netdevice `rx_errors`, `tx_errors`, `rx_dropped`, and `tx_dropped`. These describe the Linux interface; hardware-offloaded forwarding is not necessarily represented. The driver does not treat Linux netdevice byte counts as hardware wire totals. |
| SODOLA SL-SWTGW218AS V1.1/V1.9 and other classic HRUI profiles | The qualified statistics layout has TX/RX good and bad packets. The SODOLA manual documents those four counters and does not document byte, discard, or separate IF-MIB error counters on that page. The shell and API retain the reported packet totals. |
| TP-Link Easy Smart, TRENDnet EdgeSmart, and other profiles with a legacy packet table | The shell and API retain their native packet totals. The available layouts do not establish all IF-MIB counter semantics. |
| Profiles without a typed counter reader | Status remains available where supported. A counter endpoint and its per-field semantics still need evidence. |

Errors and discards are separate measurements. The daemon omits unreported
values and preserves explicit zeroes.

### Monitoring system compatibility

Use these acceptance checks with the actual client and the target's SNMPv3
credentials. Numeric walks verify SNMP wire behavior; they do not qualify
the monitoring application.

| Client | What to verify |
| --- | --- |
| **LibreNMS** — https://github.com/librenms/librenms | Add each endpoint as a distinct device. Verify device and port discovery, interface status and counters, and that rediscovery retains port history. Check VLAN, LLDP, and chassis discovery on profiles that provide the required data. |
| **Netdisco** — https://github.com/netdisco/netdisco | Discover separate switches and match the interface and bridge-port numbering. Verify neighbor links and learned MACs against known physical ports and VLANs. Remote LLDP and VLAN-aware FDB reads are still gaps. |
| **Prometheus SNMP Exporter** — https://github.com/prometheus/snmp_exporter | Use the stock `if_mib` module to check status, speed, octets, errors and discards. Add `system` for identity and agent uptime. Verify cold and steady-state scrapes at the intended cadence, initially five minutes. |

Netdisco keys devices by IP. Its `snmp_remoteport` override can change the
port for an IP, but using multiple ports on one IP does not create separate
devices. Assign one address per proxied switch from a private range reachable
by the poller. All can be aliases on one host; no additional interfaces or
device-LAN addresses are required. With bridge networking, publish UDP 161
on each alias and map it to a distinct container port. Verify that LLDP
management addresses reported by switches can be correlated with the
addresses under which Netdisco knows the devices.

Counter series vary by profile. If a refresh fails or exceeds the request
budget, an HTTP 200 from the exporter does not prove that it collected interface
metrics. Check for populated `ifOperStatus` series and the expected
`ifNumber` as well as the HTTP status. Verify initial polls and configure
cache age or retries as described above.

**SODOLA hardware result (SL-SWTGW218AS V1.1/V1.9):** With SNMPv3
`authPriv`, the stock `if_mib` module at exporter revision `c2ae9f7`
reported all nine ports on the first cold scrape and again on the first
scrape after expiry in a lab run with a three-second port cache. It
reported the active SFP+ link at 10 Gb/s. Before the request-wait fix,
the cold scrape and the scrape at the five-minute mark with the default
cache age returned HTTP 200 with no interface metrics. The profile's
native good/bad packet totals do not supply standard octet, error, or
discard series.

LibreNMS 26.12.0 added the same proxied switch as a generic SNMP device,
discovered nine ports, and retained their port IDs through two discovery
and polling cycles. It recorded port 9 up at 10 Gb/s and ports 1–8 down
in both polls. This qualifies device and port polling on the tested
profile; it does not qualify VLAN or topology discovery.

`if_mib` walks `interfaces` and `ifXTable`; it does not read VLANs, forwarding
tables, LLDP, or chassis inventory. The stock `system` module is separate and
adds SNMP identity and agent uptime. For topology or hardware inventory, add
only the relevant standard OIDs to an exporter module. The exporter ships
many device-specific modules; their presence is not a requirement for switch
port monitoring.

For bandwidth graphs, use the rate of change of the 64-bit octet counters.
Multiply bytes per second by eight for bits per second and divide by the
negotiated link speed for utilization in each direction. A 32-bit octet
counter can wrap many times between five-minute samples on a busy link.
High-capacity packet counts, `ifLastChange`, and
`ifCounterDiscontinuityTime` require additional driver evidence and are not
published.

### Topology and inventory

BRIDGE-MIB exposes virtual bridge-port numbers and their ifIndex mapping,
plus explicitly learned unicast MAC entries on known physical ports.
Where the driver reports active spanning-tree data, it exposes the
designated root, root path cost, mapped root port, and recognized port
states. Q-BRIDGE-MIB exposes PVIDs through that same bridge-port mapping.
It also exposes static VLAN names and egress/untagged bitmaps where the
driver provides an explicitly static VLAN table and complete physical
membership, currently on qualified TRENDnet RPC profiles. The current VLAN
table and VLAN-aware FDB need effective membership and filtering-database
evidence. LLDP-MIB exposes the local system name, description, and
capability bits when reported. Remote LLDP rows are omitted. ENTITY-MIB can
report a single chassis at index `1`, with its serial number, model, and
firmware revision, using the existing system refresh. The chassis row is
present only when the driver reports a valid serial number.

### MIB coverage roadmap

Core MIBs are coverage targets. Actual objects are qualified per device and
firmware using typed driver data. Conditional MIBs are exposed only where the
hardware and driver provide the required observations. SET support is
qualified separately from read coverage.

| MIB | Priority | Current coverage and next evidence needed |
| --- | --- | --- |
| SNMPv2-MIB | Core | System description, agent uptime, and reported system settings are readable. Qualify the three standard system-settings SET objects independently. |
| IF-MIB | Core | Basic physical interface rows and qualified traffic counters are readable. Qualify further profiles and discontinuity timestamps, and give supported logical interfaces stable `ifIndex` values before exposing them. |
| EtherLike-MIB | Core | Negotiated duplex is readable when reported. Qualify Ethernet-specific counters. |
| BRIDGE-MIB | Core | Bridge-port mapping, learned unicast FDB, and available spanning-tree root and port state are readable. |
| Q-BRIDGE-MIB | Core | Reported PVIDs and qualified static VLAN names and membership bitmaps are readable. Add effective VLAN/FDB data where the driver can distinguish them from static configuration. Qualify VLAN SETs separately. |
| LLDP-MIB | Core | Local system data is readable where reported. Qualify local port numbering and remote-neighbor indexing and aging before exposing the remote tables. |
| IEEE8023-LAG-MIB | Core | Map logical aggregators and their members through the same IF-MIB numbering. Preserve configured membership on down LAGs; verify active membership and LACP state separately. |
| POWER-ETHERNET-MIB | Deferred | PoE coverage is outside this milestone. |
| ENTITY-MIB | Conditional | Chassis identity is available when reported; module, slot, and sensor rows require separate inventory evidence. |
| RMON-MIB | Conditional | Ethernet statistics require verified counters. History and alarms are outside this milestone. |

## Development checks

Run the offline checks with `task check`. To additionally use independent
Net-SNMP clients against loopback fixtures:

```sh
LANCONTROL_SNMPD_NETSNMP=1 go test -race ./internal/snmpdaemon -run TestNetSNMPInteroperability -count=1
```

## Three-path hardware qualification

`scripts/test-snmpd-hardware.sh` compares native SNMP, the authenticated
`switchclient` driver, and SNMP from a running adapter pointed at the **same
physical switch**. The adapter must use the ordinary device driver as its
backend. Run once per model and start with a fresh qualification adapter to
avoid comparing an earlier cached state with current measurements.
Set `allow_native_snmp_targets: true` in that adapter's configuration to
include profiles with qualified native monitoring.

Native SNMP is an independent observation from the switch firmware. Use the
applicable MIB and protocol specification to judge wire behavior, and compare
semantically equivalent values against the typed driver and independently
verified switch state. Three-way agreement is evidence for a specific object
and firmware. A disagreement can come from the native agent, the driver, the
adapter, or the sampling conditions; leave it inconclusive until the evidence
isolates the cause.

Install Go and the Net-SNMP clients `snmpget`, `snmpwalk`, `snmpbulkwalk`,
and `snmpbulkget`. Set these environment variables for one authorized unit:

- `SNMP_HARDWARE_TEST=1`.
- `SNMP_HARDWARE_SWITCH_HOST`, `SNMP_HARDWARE_SWITCH_USERNAME` when required,
  and `LANCONTROL_PASSWORD` for the verified switch management profile.
  Use `SNMP_HARDWARE_ALLOW_HTTP=1` if that profile requires HTTP.
- `SNMP_HARDWARE_NATIVE_AGENT` and `SNMP_HARDWARE_ADAPTER_AGENT`: the two
  distinct Net-SNMP agent addresses.
- `SNMP_HARDWARE_NATIVE_CONFIG` and `SNMP_HARDWARE_ADAPTER_CONFIG`: directories
  containing separate private `snmp.conf` files (`0600`) with each
  agent's preconfigured read credentials. Supply the version and, for SNMPv3,
  security name, level, and algorithms through these files.

When the native `ifName` differs from the physical driver label, supply a map
based on the switch's port labels and an independent native inventory. The
harness verifies the native label at its specified ifIndex and matches the
adapter independently by `ifName`. An optional `native_lldp_port` is the
native LLDP local-port number, which need not equal the native ifIndex or
bridge-port number. Example map for a lab fixture:

```json
{
  "g1": {"native_if_index": 17, "native_name": "FixtureCopper", "native_lldp_port": 4}
}
```

```sh
bash scripts/test-snmpd-hardware.sh --model GS324T --port-map ports.json \
  > gs324t-report.json
```

The JSON report records model, firmware, revision, per-object and per-port
outcomes, OIDs, types, capture times, and the maximum time skew. The collector
checks numeric walk order, GETNEXT/GETBULK agreement in the interface subtree,
missing instances, and GETBULK termination. If the termination probe finds
more objects beyond the Internet subtree, the collector probes beyond the
registered ISO organization subtrees and checks the exception's OID against
that request. It maps SNMP and driver data for
system fields, interface state, rates and duplex, bridge ports, spanning-tree
root and port state, learned FDB, static VLANs, PVID, local and remote LLDP,
and chassis identity where the paths have comparable evidence. A failed walk
can still yield usable individual observations. Where an explicit native
port map is supplied, the collector also tries direct GETs
for missing interface values and records their individual sample times.
Those GETs do not establish walk completeness. Dynamic comparisons require
timestamps within the allowed skew for the specific values being compared.
Counters use two observations in each path and an enclosing driver
interval; idle counters and ambiguous wraps/resets are inconclusive. Current
VLAN membership, byte counters without matching driver semantics, and any
other unavailable objects remain explicitly unsupported or inconclusive.
Port samples retain the reported fiber, DAC, or copper-module evidence.
Treat an `inconclusive` result as a follow-up item. A live run fails if a
physical port cannot be mapped through all three paths or a core protocol
probe is inconclusive. `core_observed` means those gates passed; it does not
qualify unsupported objects. A failed native probe leaves the three-path run
partial without establishing an adapter defect. An `expected_difference`
covers agent-local numbering or uptime.

Use `--capture FILE` to preserve independently collected numeric varbinds and
typed driver data in a new private file. Raw captures can contain names, MAC
addresses, interface descriptions, and LLDP identifiers. Reports can also
contain MACs in numeric FDB indices. Keep them out of the repo until sanitized
consistently across all paths. In `internal/snmpcompare/testdata/`, the
`*-hardware.json` files are sanitized excerpts from the hardware runs. The
other three model fixtures are synthetic. Run `--replay FILE` offline to
apply the same comparisons. Both sources report `evidence: "replay"`:

```sh
bash scripts/test-snmpd-hardware.sh --replay internal/snmpcompare/testdata/gs324t.json
bash scripts/test-snmpd-hardware.sh --replay internal/snmpcompare/testdata/gs324t-hardware.json
```

With an independent local `snmpd` and Net-SNMP clients installed, verify the
collector's wire output parsing and empty/missing responses:

```sh
LANCONTROL_SNMPD_NETSNMP=1 go test -race ./internal/snmpcompare -run TestNetSNMPReferenceCollector -count=1
```

### Reference results

| Model and firmware | Live result | Replay excerpt |
| --- | --- | --- |
| NETGEAR GS324T `1.0.0.43` / boot `B1.0.0.5` | `core_observed`. All 26 physical ports mapped; 181 matching observations, 76 expected differences, and both agents passed the IF-MIB walk and end-of-MIB checks. The temporary source-restricted read-only v2c community was verified before polling and verified absent afterward. | `gs324t-hardware.json`: native `g3` at ifIndex 3 and adapter `g3` at ifIndex 20, with the bridge mapping preserved and descriptive text sanitized. |
| NETGEAR GS308T `1.0.5.12` / boot `1.0.0.1` | `core_observed`. All eight physical ports mapped on all three paths. Both agents passed the IF-MIB walk and end-of-MIB checks; interface admin state, operational state, and aliases matched on all eight ports. The temporary source-restricted read-only v2c community was verified absent afterward. | `gs308t-hardware.json`: native `GigabitEthernet4` and adapter `g4`, both at ifIndex 4 and reporting the same 100 Mbps link rate. |
| TRENDnet TEG-3102WS v1.0R `v1.00.16` | Partial. Native SHA-1/AES-128 `authPriv` direct GETs mapped all ten physical ports across the three paths. Type, admin state, and link state matched on every port; link rate matched on the seven active ports. The native agent returned port labels as `ifAlias` even where the driver and adapter reported an empty description; alias semantics remain inconclusive. The earlier native walk timed out; the direct GET run does not certify native walk behavior. Final readback verified the agent disabled and the temporary user, group, and grant absent. Lab provisioning used host-key-verified SSH. | `teg-3102ws-hardware.json`: port 2 with native name `Slot0/2`, a matching 2.5 Gbps link rate, and the differing native alias. |
| TRENDnet TEG-3284WS `1.00.003` / boot `2.00.001` | `core_observed`. All 28 physical ports mapped; type, admin state, link state, and aliases matched on all 28. The firmware required the read-only SHA/DES `authPriv` group to be created before the user. Native GETBULK continued into an IEEE MIB above the Internet subtree, then correctly returned `endOfMibView` at a higher probe. On port 11, native `ifSpeed` reported 1 Gbps while native `ifHighSpeed`, the driver, and the adapter reported 2.5 Gbps. Final readback verified the agent disabled and the temporary account and grant removed. | `teg-3284ws-hardware.json`: port 11 with the `ifSpeed` discrepancy and matching `ifHighSpeed`, preserving both numeric OIDs and ASN.1 types. |

A live **two-path** check matched 281 typed driver and adapter observations
across all 64 reported physical interfaces. This covered interface type,
administrative and operational status, negotiated speed, and aliases where
available. The adapter was polled using SNMPv3 SHA-256/AES-128.
These runs predate the adapter's PVID, static VLAN name, STP, duplex and
chassis additions. They also do not qualify counter deltas, current VLAN membership,
VLAN-aware FDB, or remote LLDP. The harness does not configure devices or
generate traffic.

## Standard SET candidates and qualification

This is a qualification shortlist; the daemon does not currently accept SET.
The daemon's write surface will use standard OIDs only. A device's private MIB
can explain a native implementation difference, but does not add a writable
OID to the daemon.

The [GS308T 1.0.5.12 MIB bundle](https://www.downloads.netgear.com/files/GDC/GS308T/GS308T_310TP_V1.0.5.12_MIBs.zip)
and [GS324T MIB bundle](https://www.downloads.netgear.com/files/GDC/GS324T/GS324Tx_Mibs.zip)
include standard definitions for the candidates below; the latter includes
the `1.0.0.43` files. The
[TEG-3284WS 1.00.003 MIB](https://www.trendnet.com/support/support-detail.asp?prod=105_TEG-3284WS)
declares the standard Q-BRIDGE VLAN candidates. Its bundle does not declare
the standard system strings or IF-MIB columns itself. The
[TEG-3102WS guide](https://downloads.trendnet.com/TEG-3102WS/UG/Multi-Gig_Web_Smart_Switch_Series_Users_Guide_072425.pdf)
lists supported MIBs and documents configuring a write view, without listing
write support per standard OID. These are declarations, not verified native
SET results. In particular, the standard IF-MIB definitions in both NETGEAR
bundles allow read-only implementations under some conformance profiles.

| Order | Standard object and OID | What to qualify |
| --- | --- | --- |
| 1 | IF-MIB `ifAlias` (`.1.3.6.1.2.1.31.1.1.1.18.<ifIndex>`) | On a spare physical port, set a short description, verify it, then restore it, including an empty original when applicable. Start with GS308T or GS324T: both reported native `ifAlias` on every mapped port. On TEG-3102WS, record separately whether clearing the description yields an empty alias or the native port-name fallback already observed on reads. |
| 1 | SNMPv2-MIB `sysContact.0`, `sysName.0`, `sysLocation.0` (`.1.3.6.1.2.1.1.{4,5,6}.0`) | Qualify only targets with a typed `system_settings` writer under the selected profile policy. On a lab target, start by changing and restoring location or contact; check that omitted settings are preserved. GS308T and both TRENDnets have fixture-tested metadata writers that are excluded by `verified_only`. GS324T exposed the three native scalars but currently has no typed metadata writer. |
| 2 | IF-MIB `ifAdminStatus` (`.1.3.6.1.2.1.2.2.1.7.<ifIndex>`) | All four targets reported this object natively and through the adapter. On an isolated spare port, qualify `up(1)` and `down(2)` and rejection of `testing(3)` where unsupported. Verify configured admin state and separately observe `ifOperStatus`, which can stay down when an enabled port has no link. |
| 3 | Q-BRIDGE-MIB `dot1qPvid` (`.1.3.6.1.2.1.17.7.1.4.5.1.1.<bridgePort>`) | Native reads were observed on GS308T, GS324T, and TEG-3284WS. The adapter maps driver PVIDs through its own bridge-port table; qualify that mapping live before SET. Use a test VLAN with verified untagged membership and check that the driver rejects an incompatible PVID without changing the port. |
| 4 | Q-BRIDGE-MIB `dot1qVlanStaticName`, `dot1qVlanStaticEgressPorts`, `dot1qVlanStaticUntaggedPorts`, `dot1qVlanStaticRowStatus` (`.1.3.6.1.2.1.17.7.1.4.3.1.{1,2,4,5}.<vlanID>`) | Native reads were observed on both NETGEARs and the TEG-3284WS. The TEG-3284WS currently has comparable adapter static-membership output. Start with a rename on an isolated test VLAN. Qualify membership bitmaps and consistency across both columns before SET; defer row creation and deletion until their transaction semantics are verified. Preserve the forbidden-port bitmap during membership edits. |

Perform the native SET and adapter SET as separate trials from the same
verified baseline, restoring and checking the baseline between trials. Use
the native agent's `ifIndex` or bridge-port mapping for the native trial and
the adapter's own mapping for the adapter trial. Read both SNMP paths and the
typed driver after each change, and record acceptance or rejection separately
from the final state. An OID that is readable but rejects native SET is a
valid interoperability result. It does not disqualify a standards-based
adapter SET backed by a verified typed mutation. Record documented support,
observed reads, verified writes, and persistence as separate findings.
