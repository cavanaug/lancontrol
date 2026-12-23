# Shared device inventory

`switchctl` and `wifictl` read device aliases from
`${XDG_CONFIG_HOME:-$HOME/.config}/lancontrol/config.yaml`.
Use lowercase letters, digits, hyphens, or underscores for aliases, starting
with a letter or digit. `host` is required; `username` and `types` are
optional, as are the `vendor` and `model` discovery hints. List every role
the device has, for example `switch`, `wifi`, or
`router`. Types follow the same naming rules as aliases and do not restrict
which command can connect. For a single role, `type: switch` is shorthand for
`types: [switch]`. Use either `type` or `types` for each device.

```yaml
devices:
  core:
    host: https://switch.example
    types: [switch]
    username: admin
    vendor: NETGEAR
    model: GS324T
  office:
    host: ssh://ap.example
    types: [switch, wifi]
    username: root
```

```sh
switchctl devices
switchctl command --host core show version
switchctl api get /device --host core
wifictl connect office
wifictl api get /wlans --host office
```

Tab completes aliases after `connect` in both consoles. The positional
username or `--username` overrides an alias username, including an SSH
username embedded in the alias URL. Without an explicit override, an
embedded SSH username takes precedence over the separate `username` field.
Unlisted hosts still work as before. Use an explicit URL to bypass alias
lookup. SSH continues to use public-key authentication and known host
keys; SSH connections and alias listing do not decrypt the file.
`switchctl-snmpd` has its own configuration.

For `switchctl` web connections, a recognized `vendor` and exact `model`
pair tries that driver family first. The driver still checks the device's
public login fingerprint and verifies its identity after login. Missing or
unknown hints use ordinary discovery. If the hinted family's public
fingerprint does not match, ordinary discovery continues; authentication
failure stops it. Use an explicit `https://`, `http://`, or `ssh://` scheme in
`host` to select the connection method.

## Firmware upgrade backups

Set `firmware_backup_directory` alongside `devices` to override the
[default backup location](cli.md#upgrading-firmware) for `switchctl install`,
including when connecting directly to a host.

```yaml
firmware_backup_directory: /home/operator/device-backups
```

Use an absolute path on the machine running `switchctl`.

## Saved switch passwords

To save a web password, use SOPS — https://github.com/getsops/sops.
Start with the inventory above, configure a SOPS recipient, and encrypt only
fields named `password`. Make sure SOPS authenticates the whole file; do not
enable `mac_only_encrypted`.

For example, with an age recipient and `config.yaml` as the inventory path:

```sh
sops encrypt --in-place --age "$AGE_RECIPIENT" --encrypted-regex '^password$' config.yaml
sops set --value-stdin config.yaml '["devices"]["core"]["password"]'
```

Supply the password as a JSON string on stdin to `sops set`. The resulting
`password` field is an inline SOPS value. Keep `sops` on `PATH` and make its
decryption key available for web login. A saved password takes precedence
over `SWITCHCTL_PASSWORD`. If no password is saved, the existing environment
and interactive prompt options still apply. The CLI verifies the snapshot
used to resolve the alias, including its discovery hints, before sending web
credentials.
