# Lancontrol integration examples

Run these examples on a control host with `lanctl` on `PATH` and the target's normal inventory and authentication configured. Start with `lanctl api openapi --schema wireless-v1` and check each target's `GET /capabilities` with that schema. Keep device credentials out of playbooks and Terraform state; when using environment-based authentication, use `LANCONTROL_USERNAME` and `LANCONTROL_PASSWORD` where the profile supports them.

## Ansible

`ansible/read-wlans.yml` reads the WLANs for hosts in the `access_points` inventory group. `lanctl_operation` accepts either `read` or `mutation`. Mutations use a method, an API path with identifiers percent-encoded as single path segments, and a body for POST or PATCH. Omit the body for DELETE. For example:

```yaml
- name: Set the channel on radio1
  lanctl_operation:
    host: ap.example
    mutation:
      method: patch
      path: /radios/radio1
      body:
        channel: 36
```

Run the playbook with `--check` to preview; a normal run applies the mutation. Use `no_log: true` on tasks handling WLAN credentials, and source values from a private secret store. The module passes bodies over stdin, not on the command line.

## Terraform

`terraform/main.tf` reads the WLAN inventory for the `access_points` map through the `external` data source. The adapter is read-only. Do not pass credentials in the map or in the external query. Terraform retains the returned observations in state.

## Offline verification

Run `python3 -m unittest discover -s integrations -v` from the repo root. Tests use a synthetic CLI and synthetic SNMP endpoints, not devices. The Ansible and single-port SNMP checks require `ansible-playbook` and `jq`, respectively.
