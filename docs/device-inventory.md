# Shared device inventory

`switchctl` and `wifictl` read device aliases from
`${XDG_CONFIG_HOME:-$HOME/.config}/lancontrol/config.yaml`.
Use lowercase letters, digits, hyphens, or underscores for aliases, starting
with a letter or digit. `host` is required; `username` is optional.

```yaml
devices:
  core:
    host: https://switch.example
    username: admin
  office:
    host: ssh://ap.example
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
used to resolve the alias before sending web credentials.
