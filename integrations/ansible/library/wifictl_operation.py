#!/usr/bin/python
"""Prototype local Ansible module for the wifictl CLI API."""

import json
import subprocess

from ansible.module_utils.basic import AnsibleModule


def main():
    module = AnsibleModule(
        argument_spec={
            "host": {"type": "str", "required": True},
            "username": {"type": "str"},
            "executable": {"type": "path", "default": "wifictl"},
            "read": {"type": "str", "choices": ["device", "capabilities", "wlans", "radios", "clients", "neighbors", "survey"]},
            "mutation": {"type": "dict", "no_log": True},
        },
        mutually_exclusive=[("read", "mutation")],
        required_one_of=[("read", "mutation")],
        supports_check_mode=True,
    )
    params = module.params
    command = [params["executable"], "api"]
    if params["read"] is not None:
        command.append(params["read"])
        payload = ""
    else:
        command.append("--dry-run" if module.check_mode else "--apply")
        payload = json.dumps(params["mutation"])
    command += ["--host", params["host"]]
    if params["username"]:
        command += ["--username", params["username"]]
    try:
        result = subprocess.run(command, input=payload, text=True, capture_output=True, timeout=50)
        reply = json.loads(result.stdout)
    except (OSError, ValueError, subprocess.TimeoutExpired):
        module.fail_json(msg="Unable to read a valid wifictl API response")
    if not isinstance(reply, dict) or reply.get("api_version") != 1:
        module.fail_json(msg="Unexpected wifictl response version")
    if result.returncode:
        error = reply.get("error")
        known_codes = {"invalid_request", "unsupported", "not_found", "conflict", "authentication_failed", "unavailable", "apply_uncertain"}
        code = error.get("code") if isinstance(error, dict) else None
        module.fail_json(msg="wifictl operation failed", code=code if isinstance(code, str) and code in known_codes else "unavailable")
    if set(reply) != {"api_version", "data"}:
        module.fail_json(msg="Invalid wifictl success envelope")
    data = reply["data"]
    changed = False
    if params["mutation"] is not None:
        if not isinstance(data, dict) or type(data.get("changed")) is not bool or type(data.get("applied")) is not bool:
            module.fail_json(msg="Invalid wifictl mutation result")
        if module.check_mode and data["applied"]:
            module.fail_json(msg="wifictl unexpectedly applied a preview", changed=data["changed"])
        changed = data["changed"]
    module.exit_json(changed=changed, data=data)


if __name__ == "__main__":
    main()
