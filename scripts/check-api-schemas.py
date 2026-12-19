"""Validate the published contracts and offline CLI responses for both tools."""

import json
import os
from pathlib import Path
import subprocess
import sys
from urllib.parse import urljoin

from jsonschema import Draft202012Validator
from openapi_spec_validator import validate
from referencing import Registry, Resource


ROOT = Path(__file__).resolve().parent.parent


class Contract:
    def __init__(self, name, binary):
        self.binary = Path(binary).resolve()
        directory = ROOT / "schemas" / name / "v1"
        entry = directory / "openapi.json"
        document = json.loads(entry.read_text())
        validate(document, base_uri=entry.as_uri())

        resources = []
        for filename in ("mutation.json", "response.json", "resources.json"):
            path = directory / filename
            schema = json.loads(path.read_text())
            Draft202012Validator.check_schema(schema)
            resources.append((path.as_uri(), Resource.from_contents(schema)))
        registry = Registry().with_resources(resources)
        self.schemas = {
            key: Draft202012Validator(
                {"$ref": urljoin(entry.as_uri(), component["$ref"])},
                registry=registry,
                format_checker=Draft202012Validator.FORMAT_CHECKER,
            )
            for key, component in document["components"]["schemas"].items()
        }
        self.cli = document["x-cli"]
        assert self.cli["executable"] == name
        assert self.cli["stdout"] in self.schemas
        for name, operation in self.cli["operations"].items():
            assert operation["data"] in self.schemas, name
            assert "stdin" not in operation or operation["stdin"] in self.schemas, name

    def run(self, operation, target, request=None, error=None, **parameters):
        spec = self.cli["operations"][operation]
        if request is not None:
            request_schema = self.schemas[spec["stdin"]]
            if error == "invalid_request":
                assert not request_schema.is_valid(request), (self.binary, operation)
            else:
                request_schema.validate(request)

        args = [argument.format(**parameters) for argument in spec["args"]]
        result = subprocess.run(
            [self.binary, *args, *target],
            input=json.dumps(request) if request is not None else "",
            capture_output=True,
            text=True,
            env={**os.environ, "SWITCHCTL_PASSWORD": ""},
            timeout=20,
        )
        assert result.returncode == (1 if error else 0), (
            self.binary, operation, result.returncode, result.stdout, result.stderr
        )
        assert not result.stderr, (self.binary, operation, result.stderr)
        response = json.loads(result.stdout)
        self.schemas[self.cli["stdout"]].validate(response)
        if error:
            assert response["error"]["code"] == error, (self.binary, operation, response)
        else:
            self.schemas[spec["data"]].validate(response["data"])
        return response


def check_switchctl(binary):
    contract = Contract("switchctl", binary)
    fixture = ROOT / "internal/drivers/switching/tplinkjetstream/testdata/sg2008"
    target = ["--host", fixture.as_uri().replace("file:", "jetstream-fixture:", 1)]
    for operation in ("device", "snapshot", "vlans", "interfaces", "interface_status", "system_info"):
        contract.run(operation, target)
    for operation in (
        "lags", "management_ipv4", "management_ipv6", "syslog", "lldp", "lldp_local", "lldp_neighbors", "spanning_tree",
        "igmp_snooping", "loop_protection", "mac_table", "interface_counters", "storm_control", "qos_ports", "jumbo_frames",
        "rstp", "rstp_ports", "bpdu_passthrough", "lag_config", "loop_detection", "loop_ports",
        "igmp_config", "igmp_groups", "mld_config", "mld_groups", "dhcp_snooping", "dhcp_bindings",
        "igmp_fast_leave", "mld_fast_leave",
        "mirror_sessions", "poe_ports", "qos", "mstp", "arp_inspection",
    ):
        contract.run(operation, target, error="unsupported")

    for operation, data in {
        "system_info": {"device": {"brand": "Fixture", "model": "Switch", "firmware": "1"},
                        "base_mac": "02:00:00:00:00:10", "uptime_seconds": 0,
                        "settings": {"name": "rack", "contact": ""}},
        "syslog": {"enabled": False, "destinations": [
            {"host": "192.0.2.60", "port": 514, "transport": "udp", "severity": 0},
        ]},
        "management_ipv6": {"addresses": [{"interface": "Vlan1", "address": "2001:db8::10/64", "origin": "static"}],
                            "configured_gateway": "2001:db8::1"},
        "lldp": {"enabled": False, "advertisement_interval_seconds": 30,
                 "hold_multiplier": 4, "reinit_delay_seconds": 2, "transmit_delay_seconds": 2},
        "lldp_local": {"chassis_id": "02:00:00:00:00:10", "enabled_capabilities": ["bridge"]},
        "lldp_neighbors": [{"local_port": "4", "neighbor_port_id": "4", "management_addresses": ["192.0.2.20"]}],
        "spanning_tree": {"enabled": True, "ports": [{"port": "4", "role": "Designated"}]},
        "igmp_snooping": {"enabled": False, "groups": [], "groups_unavailable": True},
        "loop_protection": {"mode": "Enabled"},
        "rstp": {"enabled": True, "protocol": "rstp", "priority": 32768, "forward_delay_seconds": 15,
                 "max_age_seconds": 20, "transmit_hold_count": 6, "hello_time_seconds": 2},
        "rstp_ports": [{"port": "4", "enabled": True, "path_cost": 20000, "priority": 128, "edge": True,
                        "point_to_point": "auto"},
                       {"port": "5", "path_cost": 20000, "priority": 128, "edge": False, "point_to_point": "auto"}],
        "bpdu_passthrough": [{"port": "4", "enabled": False}],
        "lag_config": {"slots": [{"id": "t1", "mode": "disabled", "members": []}],
                       "lacp": {"system_priority": 32768, "load_balance_algorithm": "src-dest-mac"}, "port_lacp": []},
        "loop_detection": {"enabled": False},
        "loop_ports": [{"port": "4", "status": "normal"}],
        "igmp_config": {"global": {"enabled": False, "validate_ipv4_headers": True}, "vlans": [], "vlans_unavailable": True},
        "mld_config": {"global": {"enabled": True, "report_suppression": 0}, "vlans": [{"id": 42, "enabled": True, "version": 2}]},
        "mld_groups": [{"address": "ff02::1234", "port": "4", "vlan_id": 42}],
        "igmp_fast_leave": [{"port": "4", "enabled": True}],
        "mld_fast_leave": [{"port": "4", "enabled": False}],
        "dhcp_snooping": {"global": {"enabled": False, "mac_verify": True}, "vlans": [], "ports": []},
        "dhcp_bindings": [{"vlan": 42, "port": "4", "ip": "192.0.2.20", "mac": "02:00:00:00:00:20"}],
        "mirror_sessions": [{"session_id": 1, "enabled": True, "destination_port": "5",
                             "destination_ingress": False, "rx_source_ports": ["4"], "tx_source_ports": []}],
        "poe_ports": [{"port": "4", "enabled": True, "power_limit_mode": "auto", "power_limit_watts": 0,
                       "priority": 0, "operational_enabled": True, "status": "Delivering", "power_draw_watts": 2.5}],
        "qos": {"enabled": True, "trust_mode": "cos-dscp", "scheduler": "strict-priority", "wrr_weights": []},
        "mstp": {"enabled": True, "protocol": "mstp", "region": {"name": "lab", "revision": 1},
                 "instances": [{"id": 1, "vlans": [42], "priority": 32768}]},
        "arp_inspection": {"vlans": [42], "ports": [{"port": "4", "trusted": True}],
                           "validation": {"source_mac": True, "destination_mac": False, "ip": False}},
        "jumbo_frames": {"frame_size_bytes": 1522},
        "mac_table": [{"address": "02:00:00:00:00:20", "port": "4", "vlan_id": 42}],
        "interface_status": [{"port": "4", "enabled": True, "link_up": False, "sfp_module": "empty"}],
        "interface_counters": [{
            "port": "4", "tx_good": 1, "tx_bad": 0, "rx_good": 0, "rx_bad": 0,
            "traffic": {"in": {"octets": 7, "hc_octets": 4294967303, "discards": 0}, "out": {}},
        }],
        "storm_control": [{"port": "4", "broadcast_kbps": 16, "unknown_multicast_kbps": 0, "unknown_unicast_kbps": 0}],
        "qos_ports": [{"port": "4", "cos": 0, "trust_enabled": False}],
    }.items():
        contract.schemas[contract.cli["operations"][operation]["data"]].validate(data)
        contract.schemas[contract.cli["stdout"]].validate({"api_version": 1, "data": data})

    request = {
        "api_version": 1, "resource": "vlan", "action": "create",
        "vlan": {"vlan_id": 42, "name": "Fixture"},
    }
    route = {"resource": "vlans", "method": "POST"}
    for operation in ("preview", "apply", "body_only_preview", "body_only_apply", "legacy_preview", "legacy_apply"):
        # Each fixture invocation opens a fresh in-memory simulation.
        result = contract.run(operation, target, request, **route)
        assert result["data"]["after"]["vlan_id"] == 42
        assert result["data"]["before"] is None
        assert "warnings" not in result
    live_port_request = {
        **request, "vlan": {**request["vlan"], "tagged_ports": ["1/0/2", "1/0/5"]},
    }
    for operation in ("preview", "apply"):
        result = contract.run(operation, target, live_port_request, **route)
        warning, = result["warnings"]
        assert warning["code"] == "live_port_change" and warning["ports"] == ["1/0/2"]
    contract.run("preview", target, {**request, "api_version": 2}, error="invalid_request", **route)
    contract.run("preview", target, {**request, "interface": {"port": "1/0/1"}}, error="invalid_request", **route)
    lldp = {"api_version": 1, "resource": "lldp", "action": "update", "lldp": {"enabled": False}}
    lldp_route = {"resource": "lldp", "method": "PATCH"}
    contract.run("preview", target, lldp, error="unsupported", **lldp_route)
    contract.run("preview", target, {**lldp, "lldp": {"enabled": None}}, error="invalid_request", **lldp_route)
    for method, action in (("POST", "create"), ("DELETE", "delete")):
        syslog = {"api_version": 1, "resource": "syslog", "action": action, "syslog": {"host": "collector.example"}}
        contract.run("preview", target, syslog, error="unsupported", resource="syslog", method=method)
    for resource, fields in (
        ("system_settings", {"contact": "", "name": "rack"}),
        ("storm_control", {"port": "1/0/1", "broadcast_kbps": 0}),
        ("qos_ports", {"port": "1/0/1", "cos": 0}),
        ("rstp", {"priority": 32768}),
        ("rstp", {"enabled": True, "protocol": "rstp"}),
        ("rstp", {"enabled": True, "protocol": "rstp", "expected_live_ports": ["4"]}),
        ("rstp", {"enabled": True, "protocol": "mstp", "expected_live_ports": ["4"]}),
        ("rstp", {"enabled": False, "expected_live_ports": ["4"]}),
        ("bpdu_passthrough", {"enabled": False, "expected_live_ports": ["4"]}),
        ("bpdu_passthrough", {"enabled": True, "port": "1/0/1"}),
        ("vlan_mode", {"mode": "none"}),
        ("rstp_ports", {"port": "1/0/1", "edge": True}),
        ("lag_config", {"id": "t1", "mode": "static", "members": ["1/0/1", "1/0/2"]}),
        ("lacp", {"system_priority": 1}),
        ("lacp_ports", {"port": "1/0/1", "timeout": "short"}),
        ("loop_detection", {"enabled": False}),
        ("igmp_config", {"global": {"enabled": False}}),
        ("mld_config", {"vlan": {"id": 42, "enabled": True}}),
        ("igmp_fast_leave", {"port": "1/0/1", "enabled": True}),
        ("mld_fast_leave", {"port": "1/0/1", "enabled": False}),
        ("dhcp_snooping", {"port": {"port": "1/0/1", "trusted": True}}),
        ("mirror_sessions", {"session_id": 1, "enabled": False}),
        ("poe_ports", {"port": "1/0/1", "enabled": False}),
        ("qos", {"trust_mode": "dscp"}),
        ("mstp_region", {"revision": 1}),
        ("arp_inspection", {"vlan": {"id": 42, "enabled": True}}),
    ):
        request = {"api_version": 1, "resource": resource, "action": "update", resource: fields}
        contract.run("preview", target, request, error="unsupported", resource=resource, method="PATCH")
    for method, action, fields in (
        ("POST", "create", {"id": 1, "vlans": [42]}),
        ("PATCH", "update", {"id": 1, "priority": 32768}),
        ("DELETE", "delete", {"id": 1}),
    ):
        request = {"api_version": 1, "resource": "mstp_instances", "action": action, "mstp_instances": fields}
        contract.run("preview", target, request, error="unsupported", resource="mstp_instances", method=method)
    for resource, fields in (
        ("igmp_config", {"global": {"enabled": False, "unknown": 1}}),
        ("mld_config", {"global": {"enabled": False}, "vlan": {"id": 42, "enabled": False}}),
        ("qos", {"wrr_weights": [None]}),
    ):
        request = {"api_version": 1, "resource": resource, "action": "update", resource: fields}
        contract.run("preview", target, request, error="invalid_request", resource=resource, method="PATCH")


def check_wifictl(binary):
    contract = Contract("wifictl", binary)
    fixture = ROOT / "internal/drivers/wireless/omada/testdata/eap773-v2"
    target = ["--replay", fixture]
    for operation in ("device", "capabilities", "wlans", "radios"):
        contract.run(operation, target)
    contract.run("neighbors", target, error="unsupported")
    contract.run("scan", target, error="unsupported", radio_id="radio1")
    request = {"api_version": 1, "operation": "wlan.delete", "ssid": "Fixture"}
    route = {"resource": "wlans", "method": "DELETE"}
    contract.run("preview", target, request, error="unsupported", **route)
    contract.run("apply", ["--host", "192.0.2.10"], {**request, "api_version": 2}, error="invalid_request", **route)


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(f"usage: {sys.argv[0]} SWITCHCTL WIFICTL")
    check_switchctl(sys.argv[1])
    check_wifictl(sys.argv[2])
    print("Both OpenAPI documents and CLI JSON contracts verified.")
