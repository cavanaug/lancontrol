#!/usr/bin/python
"""Local Ansible module for the lanctl wireless-v1 API."""

import json
import re
import subprocess

from ansible.module_utils.basic import AnsibleModule


# These writes all support both preview and apply. Scans do not.
WRITES = {
    "post": (r"/wlans", r"/clients/[^/]+/disconnect"),
    "patch": (r"/wlans/[^/]+(?:/credentials)?", r"/radios/[^/]+", r"/regulatory"),
    "delete": (r"/wlans/[^/]+",),
}
ERROR_CODES = {
    "invalid_request", "method_not_allowed", "unsupported", "fw_unsupported", "not_found",
    "conflict", "authentication_failed", "operation_failed", "unavailable", "apply_uncertain",
}


def main():
    module = AnsibleModule(
        argument_spec={
            "host": {"type": "str", "required": True},
            "username": {"type": "str"},
            "executable": {"type": "path", "default": "lanctl"},
            "read": {"type": "str", "choices": ["device", "capabilities", "wlans", "radios", "clients", "neighbors", "survey"]},
            "mutation": {
                "type": "dict", "no_log": True,
                "options": {
                    "method": {"type": "str", "required": True},
                    "path": {"type": "str", "required": True},
                    "body": {"type": "dict", "no_log": True},
                },
            },
        },
        mutually_exclusive=[("read", "mutation")],
        required_one_of=[("read", "mutation")],
        supports_check_mode=True,
    )
    params = module.params
    mutation = params["mutation"]
    if mutation is None:
        method, path, body = "get", f"/{params['read']}", None
    else:
        method, path, body = mutation["method"].lower(), mutation["path"], mutation["body"]
        if not any(re.fullmatch(route, path) for route in WRITES.get(method, ())):
            module.fail_json(msg="Expected a wireless-v1 mutation method and resource path")
        if (body is None) != (method == "delete"):
            module.fail_json(msg="A body is required for POST and PATCH and must be omitted for DELETE")
    command = [params["executable"], "api", method, path, "--schema", "wireless-v1", "--host", params["host"]]
    if params["username"]:
        command += ["--username", params["username"]]
    if mutation is not None:
        command += ["--dry-run" if module.check_mode else "--apply"]
    if body is not None:
        command += ["--data-file", "-"]
    try:
        result = subprocess.run(command, input=json.dumps(body) if body is not None else "", text=True,
                                capture_output=True, timeout=50)
        reply = json.loads(result.stdout)
    except (OSError, ValueError, subprocess.TimeoutExpired):
        module.fail_json(msg="Unable to read a valid lanctl API response")
    if not isinstance(reply, dict) or reply.get("api_version") != 1:
        module.fail_json(msg="Unexpected lanctl response version")
    if result.returncode or "error" in reply:
        error = reply.get("error")
        code = error.get("code") if isinstance(error, dict) else None
        module.fail_json(msg="lanctl operation failed", code=code if isinstance(code, str) and code in ERROR_CODES else "unavailable")
    if set(reply) != {"api_version", "data"}:
        module.fail_json(msg="Invalid lanctl success envelope")
    data = reply["data"]
    changed = False
    if mutation is not None:
        if not isinstance(data, dict) or type(data.get("changed")) is not bool or type(data.get("applied")) is not bool:
            module.fail_json(msg="Invalid lanctl mutation result")
        if module.check_mode and data["applied"]:
            module.fail_json(msg="lanctl unexpectedly applied a preview", changed=data["changed"])
        changed = data["changed"]
    module.exit_json(changed=changed, data=data)


if __name__ == "__main__":
    main()
