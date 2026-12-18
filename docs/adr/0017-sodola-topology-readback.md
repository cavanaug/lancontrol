# 0017: SODOLA SL-SWTGW218AS topology diagnostics

Status: Implemented in the existing HRUI profile.

## Evidence

The profile matches `SL-SWTGW218AS`, hardware `V1.1`, firmware `V1.9`,
with eight copper ports and one SFP+ port. The
[SODOLA web manual for this model](https://cdn.shoplazza.com/ddc9abb500454904851d627e4939e687.pdf)
shows the per-port `Loop State` and `Loop Status` columns on page 17
and the STP `Root Priority`, `Root MAC Address`, `Root Path Cost`, and
`Root Port` fields on page 18.

The `/loop.cgi` reader exposes the operational `Loop Status` for each
physical port when that table is available. The `/loop.cgi?page=stp_global`
reader combines the two reported root ID components and preserves the root
path cost and port when spanning tree is enabled. A hyphen means there is
no reported root port. The loopback fixture exercises both reads using the
existing form and table conventions. These additions were tested offline.
The driver also uses the existing diagnostic pages to report configured IGMP
state and group membership separately, plus global and per-port loop
detection. Optional fields that the forms do not report stay unset.

## Mutation qualification

The [vendor firmware page](https://www.sodola-network.com/pages/firmware-updated-for-sodola-managed-switch)
does not currently offer a download for this exact build. The separately
listed `SL902-SWTGW218AS` firmware is a different product and release
series. The local firmware samples accompanying **terraform-provider-hrui**
— https://github.com/brennoo/terraform-provider-hrui — cover adjacent
models or releases. A search index lists an old `SWTGW218AS-v1.9` artifact
in **kronflux/SWTG118AS-SWTGW218AS** —
https://github.com/kronflux/SWTG118AS-SWTGW218AS — but that repository
path is no longer accessible. Neither a form screenshot nor a setter
implemented for an adjacent device establishes the request contract for
this profile. No new setter or LLDP capability is qualified.
