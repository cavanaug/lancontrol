"""Offline smoke tests: python3 -m unittest discover -s integrations -v."""

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import textwrap
import unittest


ROOT = Path(__file__).resolve().parents[1]
FAKE_CLI = r'''
import json
import os
import sys

args = sys.argv[1:]
body = sys.stdin.read()
with open(os.environ["CALLS"], "a") as log:
    log.write(json.dumps({"args": args, "body": body}) + "\n")
assert args[0] == "api" and args[3] == "--schema", args
method, path, schema = args[1], args[2], args[4]
assert args[5:7] == ["--host", "fixture.example"], args
flags = args[7:]
if schema == "switch-v1":
    assert flags == ["--verified-only", "--allow-http"], flags
    assert method == "get" and not body
    assert os.environ["LANCONTROL_USERNAME"] == "fixture-user"
    assert os.environ["LANCONTROL_PASSWORD"] == "synthetic-password"
    if path == "/device":
        data = {"model": "GS324T"}
    else:
        assert path == "/interfaces/Gi1%2F0%2F9/status", path
        data = {"port": "Gi1/0/9", "enabled": True, "link_up": False}
else:
    assert schema == "wireless-v1", schema
    if method == "get":
        assert not body
        assert path in {"/device", "/capabilities", "/wlans", "/radios", "/clients", "/neighbors", "/survey"}, path
        data = {"fixture": path}
    else:
        assert flags[0] in ("--dry-run", "--apply"), flags
        if method == "delete":
            assert not body and len(flags) == 1, (body, flags)
        else:
            assert flags[1:] == ["--data-file", "-"], flags
            assert isinstance(json.loads(body), dict), body
        data = {"changed": True, "applied": flags[0] == "--apply"}

failure = os.environ.get("FAKE_FAILURE")
if failure == "envelope" or failure == path:
    print(json.dumps({"api_version": 1, "error": {"code": "operation_failed", "message": "fixture failure"}}))
    sys.exit(0 if failure == "envelope" else 1)
print(json.dumps({"api_version": 1, "data": data}))
'''


class OfflineIntegrations(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name)
        self.calls_file = self.tmp / "calls.jsonl"
        self.env = os.environ | {
            "PATH": str(self.tmp) + os.pathsep + os.environ["PATH"],
            "CALLS": str(self.calls_file),
            "LANCTL_BIN": str(self.tmp / "lanctl"),
            "LANCONTROL_USERNAME": "fixture-user",
            "LANCONTROL_PASSWORD": "synthetic-password",
        }
        self.env.pop("FAKE_FAILURE", None)
        self.write_tool("lanctl", FAKE_CLI)
        # Block calls to an installed executable if any example regresses.
        for retired in ("wifi" + "ctl", "switch" + "ctl"):
            self.write_tool(retired, "raise SystemExit('unexpected executable')\n")

    def write_tool(self, name, source):
        path = self.tmp / name
        path.write_text(f"#!{sys.executable}\n" + source)
        path.chmod(0o700)

    def run_client(self, *argv, env=None, input=None):
        return subprocess.run(
            argv, cwd=ROOT, env=env or self.env, input=input, capture_output=True, text=True, timeout=75
        )

    def calls(self):
        return [json.loads(line) for line in self.calls_file.read_text().splitlines()]

    def test_rf_collector_keeps_every_sample_and_reports_failed_read(self):
        result = self.run_client(
            "bash", "examples/wireless/collect-rf.sh", str(self.tmp / "output"), "fixture.example",
            env=self.env | {"FAKE_FAILURE": "/clients"},
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("read failed", result.stderr)
        sample, = (self.tmp / "output").glob("sample.*")
        self.assertEqual(sample.stat().st_mode & 0o777, 0o700)
        self.assertEqual((sample / "observer").read_text(), "fixture.example\n")
        operations = ["device", "radios", "clients", "neighbors", "survey"]
        self.assertEqual([c["args"][2] for c in self.calls()], [f"/{op}" for op in operations])
        for operation in operations:
            reply = json.loads((sample / f"{operation}.json").read_text())
            self.assertIn("error" if operation == "clients" else "data", reply)

    def test_terraform_external_read_rejects_api_error_even_on_zero_exit(self):
        query = json.dumps({"host": "fixture.example", "operation": "capabilities", "username": "fixture-user"})
        program = (sys.executable, "integrations/terraform/read_wifi.py")
        result = self.run_client(*program, input=query)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(json.loads(result.stdout)["data"]), {"fixture": "/capabilities"})
        self.assertEqual(self.calls()[0]["args"][7:], ["--username", "fixture-user"])
        result = self.run_client(*program, input=query, env=self.env | {"FAKE_FAILURE": "envelope"})
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.stdout, "")

    @unittest.skipUnless(shutil.which("ansible-playbook"), "requires ansible-core")
    def test_ansible_reads_and_mutations_use_schema_and_stdin(self):
        env = self.env | {
            "ANSIBLE_LIBRARY": str(ROOT / "integrations/ansible/library"),
            "ANSIBLE_LOCAL_TEMP": str(self.tmp / "ansible-local"),
            "ANSIBLE_REMOTE_TEMP": str(self.tmp / "ansible-remote"),
        }
        inventory = self.tmp / "inventory.ini"
        inventory.write_text("[access_points]\nfixture.example\n")
        result = self.run_client("ansible-playbook", "-i", str(inventory), "integrations/ansible/read-wlans.yml", env=env)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(self.calls()[0]["args"][1:5], ["get", "/wlans", "--schema", "wireless-v1"])

        playbook = self.tmp / "mutation.yml"
        mutations = [
            {"method": "post", "path": "/wlans", "body": {"ssid": "Guest/Lab", "security": "wpa2-personal", "bands": ["5ghz"], "vlan": 9, "credentials": [{"passphrase": "synthetic-wlan-passphrase"}]}},
            {"method": "PATCH", "path": "/radios/radio1", "body": {"channel": 36}},
            {"method": "patch", "path": "/regulatory", "body": {"country": "US"}},
            {"method": "patch", "path": "/wlans/Guest%2FLab", "body": {"security": "wpa2-personal", "bands": ["5ghz"]}},
            {"method": "patch", "path": "/wlans/Guest%2FLab/credentials", "body": {"security": "wpa2-personal", "bands": ["5ghz"], "vlan": 9, "credentials": [{"passphrase": "synthetic-wlan-passphrase"}]}},
            {"method": "delete", "path": "/wlans/Guest%2FLab"},
            {"method": "post", "path": "/clients/02%3A00%3A00%3A00%3A00%3A01/disconnect", "body": {"interface": "wlan0"}},
        ]
        playbook.write_text(json.dumps([{
            "hosts": "access_points", "connection": "local", "gather_facts": False,
            "tasks": [{"lanctl_operation": {"host": "fixture.example", "mutation": "{{ item }}"}, "loop": mutations, "no_log": True}],
        }]))
        for check_flag, mode in ((["--check"], "--dry-run"), ([], "--apply")):
            self.calls_file.unlink()
            result = self.run_client("ansible-playbook", "-i", str(inventory), str(playbook), *check_flag, env=env)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertNotIn("synthetic-wlan-passphrase", result.stdout + result.stderr)
            self.assertEqual(len(self.calls()), len(mutations))
            for mutation, call in zip(mutations, self.calls()):
                self.assertEqual(call["args"][1:3], [mutation["method"].lower(), mutation["path"]])
                self.assertEqual(call["args"][7], mode)
                self.assertEqual(json.loads(call["body"]) if call["body"] else None, mutation.get("body"))
        result = self.run_client(
            "ansible-playbook", "-i", str(inventory), "integrations/ansible/read-wlans.yml",
            env=env | {"FAKE_FAILURE": "envelope"},
        )
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("operation_failed", result.stdout)

    @unittest.skipUnless(shutil.which("jq"), "requires jq")
    def test_snmp_status_compares_typed_api_with_two_mock_agents(self):
        self.write_tool("snmpget", textwrap.dedent('''
            import sys
            oid = sys.argv[-1]
            if oid.startswith(".1.3.6.1.2.1.31.1.1.1.1."):
                assert oid.endswith(".97"), oid
                print("Hex-STRING: 47 69 31 2F 30 2F 39")
            elif oid.startswith(".1.3.6.1.2.1.2.2.1."):
                assert oid.endswith((".17", ".97")), oid
                print("1" if ".1.7." in oid else "2")
            else:
                raise AssertionError(oid)
        '''))
        env = self.env | {
            "SNMP_HARDWARE_TEST": "1",
            "SNMP_HARDWARE_SWITCH_HOST": "fixture.example",
            "SNMP_HARDWARE_NATIVE_AGENT": "fixture-native.example",
            "SNMP_HARDWARE_ADAPTER_AGENT": "fixture-adapter.example",
            "SNMP_HARDWARE_ALLOW_HTTP": "1",
        }
        for role in ("NATIVE", "ADAPTER"):
            config = self.tmp / role
            config.mkdir()
            (config / "snmp.conf").touch(mode=0o600)
            env[f"SNMP_HARDWARE_{role}_CONFIG"] = str(config)
        result = self.run_client("bash", "scripts/test-snmpd-hardware.sh", "GS324T", "Gi1/0/9", "17", "97", env=env)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("agree across all three read paths", result.stdout)
        self.assertEqual([c["args"][1:5] for c in self.calls()], [
            ["get", "/device", "--schema", "switch-v1"],
            ["get", "/interfaces/Gi1%2F0%2F9/status", "--schema", "switch-v1"],
        ])


if __name__ == "__main__":
    unittest.main()
