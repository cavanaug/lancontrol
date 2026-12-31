# Shared configuration and device inventory

`lanctl` separates machine-local client settings (`config.yaml`) from the
network device inventory (`inventory`). `lanctl-snmpd` keeps its own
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
    Auth none

Host aruba-lab
    Uri ssh://admin@ap-lab.example
    Vendor Aruba
    Model AP-515
    Auth aruba-lab

# Wildcard defaults (first-match-wins)
Host 192.0.2.* *.example
    Uri http://%h
    Auth switches
```

Supported directives (case-insensitive, whitespace or `=` separated, `#` comments):

- `Host PAT1 PAT2 ...` — concrete aliases, hostnames, IPs, wildcards (`*`, `?`),
  and `!negation`. The first positive non-wildcard alias of each concrete stanza
  appears in `lanctl devices` and `connect <TAB>` completion; wildcard-only
  blocks stay out of device listings.
- `Uri TARGET` — endpoint URL (`http://`, `https://`, or `ssh://`); supports
  `%h` for the target passed on the command line (for example `http://%h:8080`).
  An explicit URL on the CLI overrides the inventory URI. For the login
  name, an explicit CLI username takes precedence over an embedded SSH URI
  username, then the selected `Auth` profile's `username` is the fallback.
- `Auth PROFILE` — logical name of an auth profile defined in local
  `config.yaml`, or `Auth none` to opt a device out of a later wildcard `Auth`
  rule. Inline `Password` directives are rejected in `inventory`.
- `Vendor NAME` / `Model NAME` — optional discovery hints; a recognized vendor
  and exact model pair tries that driver family first while still verifying the
  device's public login fingerprint and post-login identity.
- `Include PATH` — includes another file or glob (relative to the current file
  or absolute).

Replace the former `Scheme` directive with a `Uri` (for example `Uri http://%h`
in a wildcard block). Replace `User` with an embedded SSH URI username or
move it to the selected auth profile's `username` in `config.yaml`.

When connecting by alias (`lanctl connect core`), `lanctl` dials `Uri`
and also evaluates wildcard `Host` stanzas against the resolved hostname (while
honoring `!negation` on the alias). When connecting by a bare IP listed on the
`Host` line (`lanctl connect 192.0.2.2`), `lanctl` dials that IP directly
with the entry's scheme, user, and auth profile so connections still work when
DNS is unavailable.

Use an explicit SSH URI and the `Aruba` / `AP-515` hints to select the Aruba
Instant driver. Configure the named password provider below and verify the AP's
SSH key in OpenSSH `known_hosts` before connecting. For isolated testing,
`LANCONTROL_ARUBA_KNOWN_HOSTS` can select an absolute path to a pre-provisioned
trust file instead. The driver never adds a key and does not use SSH aliases
or proxy rules from the user's SSH configuration.

On Windows, the Aruba client reads `.ssh\known_hosts` and `.ssh\known_hosts2`
under `%USERPROFILE%`, and `ssh\ssh_known_hosts` and `ssh\ssh_known_hosts2`
under `%ProgramData%` if present. An explicit trust file replaces these
defaults. For a nondefault SSH port, use `[host]:port` in `known_hosts`.

```sh
lanctl devices
lanctl command --host core show version
lanctl api get /device --schema switch-v1 --host 192.0.2.2
lanctl connect office
lanctl api get /wlans --host office
```

## Client configuration and pluggable auth (`config.yaml`)

`config.yaml` is plain YAML local to the client machine. Keep secret providers
here rather than in `inventory` so shared or repository-tracked inventories
never specify executable commands or credentials.

```yaml
inventory: /path/to/inventory              # optional; defaults to sibling `inventory`
firmware_backup_directory: /path/to/backups # optional; absolute path for the connected `install` command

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
    # env: LANCONTROL_PASSWORD
```

Provider types:

- `command`: argv list executed directly without a shell (`gopass`, `pass`,
  `op`, `bws`, `secret-tool`, etc.). One trailing newline is stripped.
- `sops`: decrypts a whole-file MAC-authenticated SOPS YAML file (`file`
  relative to `config.yaml` or absolute) and reads the dot-separated `key`.
- `env`: reads the named environment variable.

`allowed_hosts` is checked against the actual target host or IP before any
provider runs, preventing credentials from being sent to an unexpected endpoint
if an inventory file is edited. When no `Auth` profile applies, `LANCONTROL_PASSWORD`
and interactive prompting work as before. SSH connections continue to use
public-key authentication and known host keys.

### Local secret aliases

Define providers for client-side secrets under `secrets`, separate from device
login `auth`. A secret alias takes exactly one `command`, `sops`, or `env` provider,
without `username` or `allowed_hosts`. Set `backup_key: ALIAS` explicitly to
use a key for [wireless configuration backups](wireless/README.md#copy-a-wireless-configuration-for-backup-or-merge).
Declaring an alias alone does not select it for backup.

### Firmware upgrade backups

Set `firmware_backup_directory` to an absolute path in `config.yaml` to
select the client-local root used by the connected `install` command.
See [firmware upgrades](cli.md#upgrading-firmware) for when a backup is
created and what the shell prints.

## Legacy single-file `config.yaml`

If no split `inventory` file exists and `config.yaml` contains a top-level
`devices:` map (optionally with inline SOPS-encrypted `password` fields and
whole-file SOPS MAC authentication without `mac_only_encrypted`), `lanctl`
can still load it.
