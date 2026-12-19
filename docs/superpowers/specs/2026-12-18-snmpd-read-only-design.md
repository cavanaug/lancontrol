# Standalone switchctl-snmpd: read-only design

## Deployment contract

`switchctl-snmpd` is a single standalone executable. It serves multiple
switches in one process, with a distinct UDP listen address and port per
target. Operators provision any virtual IP addresses separately. A container
may package the binary, but deployment does not require a second daemon or a
native SNMP runtime library. Net-SNMP command-line tools are interoperability
test clients only. Configuration and durable state are separate from the binary.

The first target is the SODOLA SL-SWTGW218AS. The adapter calls the
`internal/switchclient` facade directly, so the same code can serve any
supported profile that provides the relevant typed reads. Default CI uses
fixtures and does not connect to managed hardware.

## Read path

1. One worker per target owns the current `switchclient.Client`. It serializes
   calls to that switch, uses bounded timeouts, and reconnects with backoff.
   A target that cannot connect or refresh does not delay SNMP requests or
   polling for another target.
2. Refresh only in response to authorized SNMP reads that need backend data.
   Merge concurrent demand and rate-limit each target: physical ports and link
   status share `InterfaceStatus` (at most once per minute, expire after three
   minutes); system metadata uses `SystemInfo` (at most once per five minutes,
   expire after 15 minutes). Idle targets receive no background traffic. A
   walk can request another group when its successor search reaches that
   group. Use individual typed reads so a failed write capability probe cannot
   hide available data through `Client.Snapshot`.
   Cache useful observations already returned by a read, including all status
   columns from the port response and identity from login for `sysDescr`
   (expires after 15 minutes). A `sysDescr`-only request needs no settings read.
   Incidental data gets its own freshness timestamp and does not make
   unfetched settings fresh. Keep observations that can answer supported
   MIB queries. Do not fetch extra pages just to fill the cache.
3. Translate data into a read-only MIB view and publish the view atomically.
   Each request uses one generation. A request never waits on switch I/O.
   Preserve last-known-good data only until the relevant freshness deadline.
   Cold or expired groups are unavailable until refreshed; fail requests
   requiring them instead of returning an empty inventory or silently walking
   past them. Unrelated fresh groups remain usable. Report refresh failures
   and sample age separately from SNMP observations.
4. Persist ifIndex assignments in a pre-provisioned state directory by
   configured target ID and canonical port ID.
   Preserve reservations across reordering, removal, and restart, and reject
   invalid index state instead of silently reallocating indices. Publish new
   indices only after saving the assignment.

## Initial MIB view

- Start with the system group and physical IF-MIB rows. Use agent TimeTicks
  for `sysUpTime`, switch identity for a description, and device settings
  for `sysName`, `sysContact`, and `sysLocation` when reported. Omit
  `sysObjectID` until the adapter has an appropriate assigned identifier.
- Keep administrative and operational state independent. Use only a
  supported speed observation; saturate `ifSpeed` above the Gauge32 range
  and use `ifHighSpeed` for the full 10 Gb/s value. Expose a real port
  description as `ifAlias` where supplied.
- The HRUI packet counters do not establish IF-MIB octets, unicast packet
  counts, or exact error semantics. Omit those objects until the driver
  provides comparable values. There is no bandwidth utilization metric for
  these profiles from existing data.
- Order OIDs by numeric sub-identifiers. Keep the distinction between an
  unknown object and an absent instance. Walk only available, authorized
  instances and terminate at the end of the view. Support later bridge,
  VLAN, and LLDP groups through the same view, conditional on native data.

## Transport decision and release gates

**GoSNMPServer** — https://github.com/slayercat/GoSNMPServer — is the selected
agent library. It will be linked into `switchctl-snmpd`, with one UDP listener
and independent engine state per target. The transport consumes a read-only
view captured once per request. The device worker and canonical switch state
stay outside the library integration.

The library integration needs a read-view hook at authorized PDU dispatch.
Open the view once, use its exact and successor lookups for the whole PDU,
then submit the accumulated group demand. Keep GETBULK repetition and
response-size limits in the agent. Discovery, unsupported operations, and
denied requests must not enqueue backend work.

Keep the fork close to upstream and submit protocol fixes as focused PRs
with regression tests. Pin a reviewed revision while fixes are pending;
prefer upstream once it contains the required fixes. The library choice
does not qualify any revision for production on its own.

The loopback spike found:

- The selected library (BSD-2-Clause) was tested at `2b62a5c`. Two endpoints
  passed v2c and v3 SHA-256/AES GETs, walks, and Counter64. The local
  `bd3bcb2` patch fixes the whole-request error on a missing GET instance;
  the upstream race suite and independent v2c/v3 loopback checks passed.
  The patch is submitted in [upstream PR #52](https://github.com/slayercat/GoSNMPServer/pull/52).
  Authoritative-engine timeliness and whole-PDU write hooks remain unqualified.
- **go-snmpsim** — https://github.com/Debashish-Mukherjee/go-snmpsim — MIT,
  tested at `e252c1a`. A CGO-disabled loopback probe served a v3
  SHA-256/AES two-varbind GET and a numerically ordered GETNEXT walk.
  The independent client's GETBULK walk did not terminate within the
  test deadline. Its server is internal to the simulator; it does not
  provide an embeddable agent API.

The production transport must support independently durable SNMPv3 engine
state per endpoint, SHA-256/AES-128 authPriv, target-specific authorization,
bounded PDU processing, standards-compliant GET/GETNEXT/GETBULK, and
graceful shutdown. Verify those behaviors with independent Net-SNMP tools.
Use established protocol and cryptographic components. v2c is opt-in and
read-only; production deployments use v3 authPriv. Keep SET out of the
read-only release.

## Implementation order

1. Implement the transport-independent polling, index persistence, and
   system/interface MIB view with two fake targets. Test stale data,
   reconnect, independent target progress, and index stability across restart.
2. Integrate GoSNMPServer against the request and security gates. Confirm the
   adapter can pin one MIB view for a complete request and verify
   authoritative SNMPv3 behavior across restart. Build the standalone
   executable and verify the two endpoints with independent tools.
   Add bridge/VLAN/LLDP providers as data permits.
3. Add the opt-in three-path differential harness (native SNMP, switchclient,
   and adapter SNMP) for the TRENDnet TEG-3102WS, TEG-3284WS, and NETGEAR
   GS324T. Report hardware coverage separately from fixture results.
4. Ship the read-only release with config and deployment examples. Design
   capability-gated SET separately, once the read-only release is qualified.
