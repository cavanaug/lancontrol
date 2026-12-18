# 0007: Scoped Layer 2 services in switchctl

Status: Accepted for implementation; field qualification is profile-specific.

## Decision

Expose Layer 2 operational inventory through independent typed v1 resources.
Keep `snapshot` focused on the existing VLAN, interface, and LAG resources;
an unavailable diagnostics page must not break that workflow. Add optional
fields only when a driver reports their meaning. In particular, unknown
active LAG membership is omitted, a known empty list is `[]`, and a missing
IGMP group table is distinguishable from an empty one.

Use a separate capability for each read and write. Physical port isolation is
an optional property of an existing interface; storm control and port QoS
have their own resources and can be queried without polling all interfaces.
LLDP global configuration is separate from neighbor discovery. Retain drivers'
existing spanning-tree and loop-protection reporting as diagnostic text; do
not use it as a typed configuration baseline.

Use EOS spelling for equivalent operator commands. Keep `show etherchannel
summary` as an alias for `show port-channel dense`; use `lldp run`, `lldp timer`,
`switchport isolated`, and `qos cos` in their EOS configuration modes.
Add `lldp hold-multiplier` for a multiplier because EOS `lldp hold-time`
takes an absolute time. Use `level kbps` for native storm rates, and keep
unknown multicast distinct from all multicast. See the
[EOS LLDP](https://www.arista.com/en/um-eos/eos-link-layer-discovery-protocol),
[Ethernet](https://www.arista.com/en/um-eos/eos-ethernet-ports),
[data transfer](https://www.arista.com/en/um-eos/eos-data-transfer), and
[QoS](https://www.arista.com/en/um-eos/eos-quality-of-service) manuals.

Keep explicit commit and a single resource candidate. An omitted PATCH field
preserves its current value; explicit `false` and `0` are meaningful. A shell
candidate retains its baseline through previews. Check it against live state
under the driver apply lock. No-op and preview never send a native write.
Verify both the changed configuration and affected state after a write;
report an uncertain outcome if verification fails. `commit` and API `--apply`
target running configuration and do not save flash.

## Roadmap decisions

1. **Topology and reliability:** LLDP transmit and receive must be independent
   to advertise per-port controls. Separate configured STP options from
   operational role, root, and forwarding state. A designated port alone
   does not identify a downlink. Standalone loop-probe protection is a
   different service from STP Loop Guard. Static and negotiated aggregation
   need separately qualified behavior.
2. **Traffic and security:** Share group inventory shapes where supported;
   IGMP and MLD remain separate read and write capabilities. Keep DHCPv6
   snooping independent. Define rates in the actual hardware units instead of
   silently converting them. DHCP filtering, binding validation, and ARP/IP
   enforcement are separate capabilities.
3. **Physical infrastructure:** Preserve the switch's actual scope: a global
   jumbo frame limit is not an interface L2 MTU. Mirror source direction and
   destination ingress are independent. For PoE, administrative intent is
   separate from whether power is being delivered. Native port isolation does
   not imply arbitrary isolation groups.
4. **Advanced controls:** Treat CoS, trust sources, queue mappings, scheduling,
   DAI, IP Source Guard, and MSTP region mappings independently. An MSTP VLAN
   move that spans two instances requires its own plan and verification; do
   not imply atomic update if the native protocol performs multiple writes.
