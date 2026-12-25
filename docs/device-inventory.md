# Shared configuration and device inventory

`switchctl` and `wifictl` separate machine-local client settings (`config.yaml`)
from the network device inventory (`inventory`). `switchctl-snmpd` keeps its own
service configuration.

Default locations under `${XDG_CONFIG_HOME:-$HOME/.config}/lancontrol/`:

- `config.yaml` — client preferences, optional `inventory` path, and pluggable
  `auth` providers (overridable via `LANCONTROL_CONFIG`).
- `inventory` — SSH-config-style device list and wildcard defaults (overridable
  via `inventory:` in `config.yaml` or `LANCONTROL_INVENTORY`).

## Device inventory (`inventory`)

`inventory` uses `ssh_config(5)`-style stanzas with `Host` and `Uri`, supporting
multiple identifiers per entry, `*` / `?` wildcards, `!` negation, `Include`
globs, and first-match-wins precedence:

```text
Host core core.example 192.0.2.2
    Uri https://core.example
    Vendor NETGEAR
    Model GS324T

Host bench 192.0.2.7
    Uri http://192.0.2.7

Host office ap-office.example 192.0.2.10
    Uri ssh://root@ap-office.example
    WiFi yes
    Auth none

# Wildcard defaults (first-match-wins)
Host 192.0.2.* *.example
    Scheme http
    User admin
    Auth switches
```

Supported directives (case-insensitive, whitespace or `=` separated, `#` comments):

- `Host PAT1 PAT2 ...` — concrete aliases, hostnames, IPs, wildcards (`*`, `?`),
  and `!negation`. The first positive non-wildcard alias of each concrete stanza
  appears in `switchctl devices` and `connect <TAB>` completion; wildcard-only
  blocks stay out of device listings.
- `Uri TARGET` — endpoint URL (`http://`, `https://`, or `ssh://`); supports
  `%h` for the target passed on the command line (for example `http://%h:8080`).
- `Scheme http|https|ssh` — default scheme when connecting to a bare host or IP
  without an explicit `Uri`. Passing an explicit URL on the CLI preserves the
  caller's scheme.
- `User NAME` — default username. Explicit CLI `--username` / positional
  username overrides it, including an embedded SSH user in `Uri`.
- `Auth PROFILE` — logical name of an auth profile defined in local
  `config.yaml`, or `Auth none` to opt a device out of a later wildcard `Auth`
  rule. Inline `Password` directives are rejected in `inventory`.
- `Vendor NAME` / `Model NAME` — optional discovery hints; a recognized vendor
  and exact model pair tries that driver family first while still verifying the
  device's public login fingerprint and post-login identity.
- `WiFi yes|no` — marks switches that also expose Wi-Fi management.
- `Include PATH` — includes another file or glob (relative to the current file
  or absolute).

When connecting by alias (`switchctl connect core`), `switchctl` dials `Uri`
and also evaluates wildcard `Host` stanzas against the resolved hostname (while
honoring `!negation` on the alias). When connecting by a bare IP listed on the
`Host` line (`switchctl connect 192.0.2.2`), `switchctl` dials that IP directly
with the entry's scheme, user, and auth profile so connections still work when
DNS is unavailable.

```sh
switchctl devices
switchctl command --host core show version
switchctl api get /device --host 192.0.2.2
wifictl connect office
wifictl api get /wlans --host office
```

## Client configuration and pluggable auth (`config.yaml`)

`config.yaml` is plain YAML local to the client machine. Keep secret providers
here rather than in `inventory` so shared or repository-tracked inventories
never specify executable commands or credentials.

```yaml
inventory: /path/to/inventory              # optional; defaults to sibling `inventory`
firmware_backup_directory: /path/to/backups # optional; absolute path for `switchctl install`

auth:
  switches:
    username: admin                        # optional default username
    allowed_hosts:                         # optional CIDR, IP, exact host, or *.domain allowlist
      - 192.0.2.0/24
      - "*.example"
    # Choose exactly one provider per profile:
    command: [gopass, show, -o, network/switches]
    # sops:
    #   file: credentials.sops.yaml
    #   key: switches.password
    # env: SWITCHCTL_PASSWORD
```

Provider types:

- `command`: argv list executed directly without a shell (`gopass`, `pass`,
  `op`, `bws`, `secret-tool`, etc.). One trailing newline is stripped.
- `sops`: decrypts a whole-file MAC-authenticated SOPS YAML file (`file`
  relative to `config.yaml` or absolute) and reads the dot-separated `key`.
- `env`: reads the named environment variable.

`allowed_hosts` is checked against the actual target host or IP before any
provider runs, preventing credentials from being sent to an unexpected endpoint
if an inventory file is edited. When no `Auth` profile applies, `SWITCHCTL_PASSWORD`
and interactive prompting work as before. SSH connections continue to use
public-key authentication and known host keys.

## Legacy single-file `config.yaml`

If no split `inventory` file exists and `config.yaml` contains a top-level
`devices:` map (optionally with inline SOPS-encrypted `password` fields and
whole-file SOPS MAC authentication without `mac_only_encrypted`), `switchctl`
and `wifictl` continue to load it as before.
