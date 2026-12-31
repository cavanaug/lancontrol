#!/usr/bin/env python3
"""Adapt a read-only lanctl wireless-v1 response to the external data source protocol."""

import json
import subprocess
import sys


def run():
    query = json.load(sys.stdin)
    if not isinstance(query, dict) or query.keys() - {"host", "operation", "username"}:
        raise ValueError("expected one host and a read operation")
    if not all(isinstance(value, str) for value in query.values()) or not query.get("host"):
        raise ValueError("expected string arguments and a nonempty host")
    operation = query.get("operation", "wlans")
    if operation not in {"device", "capabilities", "wlans", "radios"}:
        raise ValueError("unsupported Terraform observation")
    command = ["lanctl", "api", "get", f"/{operation}", "--schema", "wireless-v1", "--host", query["host"]]
    if query.get("username"):
        command += ["--username", query["username"]]
    result = subprocess.run(command, stdin=subprocess.DEVNULL, capture_output=True, timeout=50)
    reply = json.loads(result.stdout)
    if result.returncode or not isinstance(reply, dict) or set(reply) != {"api_version", "data"} or reply["api_version"] != 1:
        raise ValueError("lanctl did not return a successful API v1 observation")
    json.dump({"data": json.dumps(reply["data"], separators=(",", ":"))}, sys.stdout)
    sys.stdout.write("\n")


if __name__ == "__main__":
    try:
        run()
    except (OSError, ValueError, subprocess.TimeoutExpired):
        print("unable to read wireless inventory via lanctl", file=sys.stderr)
        sys.exit(1)
