# Management IPv4 writes across switch drivers

## Scope

Add standalone static IPv4 and DHCP changes to the existing management IPv4
resource and EOS-style console commands. Qualify the native write on each
registered switch profile. Profiles may differ in whether they support clearing
the gateway, setting DNS, or reporting an effective lease. Preserve settings
outside the requested scope. Keep the existing read and preview behavior.

## Public behavior

Use `PATCH /management/ipv4` with explicit `--apply`. A dry run remains optional
and validates the proposed configuration without testing future reachability.
Keep an address-changing operation out of JSON Lines change sets: later changes
cannot depend on the old connection surviving. In the console, use the existing
management IPv4 intent and commit flow, with a verified writer capability
required for a real commit.

The device address used for follow-up verification is connection information,
separate from the request body. With a static address change, use the proposed
address automatically. With DHCP, try the previous address or an operator-supplied
verification address when one is known. Do not scan the network or require
access to a specific DHCP server. An authorized lease-table query or a DHCP
capture filtered to the switch's MAC can supply a verification address. Prefer
the lease table in the lab: a capture on a different switched port may not see
the reply. An address from either source is a candidate; count it as verified
only after authenticating to the same switch and reading its state.

Return one of these outcomes for a changed request:

| Evidence | Result |
| --- | --- |
| Native readback confirms the requested state on the same switch. | Success, `verification: "verified"`. |
| The firmware gives an explicit, qualified success response, but the resulting address or setting cannot be observed. | Success, `verification: "acknowledged"`; the response must not present the requested configuration as observed state. Return `after: null` if it cannot be read. |
| No reliable acknowledgment or matching readback, wrong identity, or contradictory readback. | `apply_uncertain`. Do not retry the write or roll back automatically. |

An acknowledgment is enough when firmware or DHCP makes a readback unavailable.
It does not establish the effective IP address, persistence, or availability of
the management path. A disconnect alone does not count as acknowledgment.
Validation errors, observed stale state, or lack of a qualified write capability
fail before attempting a write.

## Driver qualification

Keep native requests in the driver. Under the existing per-device lock, pin
the exact profile and stable device identity, reread relevant settings, validate
the native constraints and management VLAN dependencies, and skip a no-op.
Preserve settings the intent omits. Verify the same device before trusting any
post-write readback, and check unaffected settings where the write could touch
them. Use the established transport and its trust checks on reconnect.

Track each registered family and exact profile: HRUI/SODOLA, TP-Link Easy
Smart, TP-Link Easy Managed/Omada Agile, NETGEAR JSON and HTML, TRENDnet RPC,
REST and EdgeSmart, OpenWrt DSA, and TP-Link JetStream local replay. Replay can
exercise typed behavior with its own fixtures and does not qualify a network
write. Incomplete evidence stays open. Use `FW_Unsupported` only for a
verified firmware limitation.

## Verification

For each native write, fixture-test static and DHCP transitions, omitted fields,
no-op and pre-write rejection, the exact native request and success reply,
reconnect to the same device, and the ambiguous and contradictory cases. Cover
the typed CLI and offline OpenAPI contract. Qualify the authorized lab switches
individually after fixture tests: a temporary static address with identity and
configuration readback, followed by restoration of the original mode and
settings. For the DHCP baseline, use the lease table to locate the switch after
restoration without requiring it to receive its original address.
