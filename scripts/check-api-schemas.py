"""Validate the published contracts and offline CLI responses for both tools."""

from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import subprocess
import sys
from threading import Thread
from urllib.parse import urljoin

from jsonschema import Draft202012Validator
from openapi_spec_validator import validate
from referencing import Registry, Resource


ROOT = Path(__file__).resolve().parent.parent


def run_cli(binary, args, request=None, *, password=""):
    result = subprocess.run(
        [binary, *args],
        input=json.dumps(request) if request is not None else "",
        capture_output=True,
        text=True,
        env={**os.environ, "SWITCHCTL_PASSWORD": password},
        timeout=20,
    )
    assert not result.stderr, (binary, args, result.stderr)
    return result.returncode, json.loads(result.stdout)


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
        exit_code, response = run_cli(self.binary, [*args, *target], request)
        assert exit_code == (1 if error else 0), (self.binary, operation, exit_code, response)
        self.schemas[self.cli["stdout"]].validate(response)
        if error:
            assert response["error"]["code"] == error, (self.binary, operation, response)
        else:
            self.schemas[spec["data"]].validate(response["data"])
        return response


def schema_validator(document, schema):
    return Draft202012Validator(
        {
            "$schema": "https://json-schema.org/draft/2020-12/schema",
            "$ref": "#/$defs/subject",
            "$defs": {"subject": schema},
            "components": document["components"],
        },
        format_checker=Draft202012Validator.FORMAT_CHECKER,
    )


def json_schema(content):
    return content["content"]["application/json"]["schema"]


def check_mirror_session(invoke):
    """Check successful mirror dispatch against a local EdgeSmart fixture."""
    mirror = "var ds_MirrorEn=0; var ds_MirrTag=0; var ds_MirrSrc='00000';"
    writes = 0

    class MirrorFixture(BaseHTTPRequestHandler):
        pages = {
            "/login.html": '''<script src="/DS/Const.js"></script><script src="/DS/ConfigBlink.js"></script>
            <script>function submitForm(sForm,sCGI){method='post';action='/cgi/'+sCGI;}
            var md=CryptoJS.MD5(Password);submitForm(document.fmLog,"login.cgi");</script>''',
            "/": '<script src="/iss/treeitems.js"></script><iframe id="myframe"></iframe>',
            "/DS/ConfigBlink.js": "var g_SwitchInfo=['TEG-S50ES','1.01.020','1.00.004'];",
            "/DS/Const.js": "var g_PortNum=5; var g_MaxVlanNum=32; var g_TrunkNum=1; var g_bPoE_Support=0;",
            "/DS/switch.js": "var g_DeviceInfo=['V1.0R','fixture','02:00:00:00:02:35'];",
            "/DS/QVLAN.js": """var ds_QVEnable=1; var ds_MgtEnable=1; var ds_MgtVID=1; var ds_AsyVlanEn=0;
                var ds_QVLANList=[[1,'default','UUUUU',1]]; var ds_PVID=[1,1,1,1,1];
                var ds_VVEnable=0; var ds_SVEnable=0;""",
            "/DS/Port.js": "var ds_PortSetting=[" + ",".join(["[0,1,0,0,1]"] * 5) +
            "]; var ds_TrunkStat=1; var ds_TrunkList=['00000'];",
            "/DS/PVLAN.js": "var ds_PVEnable=0;",
        }

        def log_message(self, *_):
            pass

        def reply(self, text=""):
            self.send_response(200)
            self.end_headers()
            self.wfile.write(text.encode())

        def do_GET(self):
            if self.path == "/DS/Mirror.js":
                self.reply(mirror)
            elif self.path in self.pages:
                self.reply(self.pages[self.path])
            else:
                self.send_error(404)

        def do_POST(self):
            nonlocal mirror, writes
            body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
            if self.path == "/cgi/login.cgi":
                self.reply("<script>document.cookie='SessID=3;path=/';"
                           "document.cookie='Gambit=fixtureOnly;path=/';</script>")
            elif self.path == "/cgi/logout.cgi":
                self.reply()
            elif self.path == "/cgi/PortMirroring.cgi" and body == b"SrcLst=00110&cEn=1&sMode=2&sTagP=5":
                mirror = "var ds_MirrorEn=3; var ds_MirrTag=5; var ds_MirrSrc='00110';"
                writes += 1
                self.reply()
            else:
                self.send_error(400)

    with HTTPServer(("127.0.0.1", 0), MirrorFixture) as server:
        worker = Thread(target=server.serve_forever)
        worker.start()
        try:
            options = {"target": ["--host", f"http://127.0.0.1:{server.server_port}", "--username", "admin"],
                       "password": "fixture-password"}
            body = {"enabled": True, "destination_port": "5",
                    "rx_source_ports": ["3", "4"], "tx_source_ports": ["3", "4"]}
            before, = invoke("get", "/mirror-sessions", **options)["data"]
            assert before["session_id"] == 1 and not before["enabled"]
            for mode, applied in (("preview", False), ("apply", True)):
                result = invoke("patch", "/mirror-sessions/{id}", resource="1", body=body,
                                mode=mode, **options)["data"]
                assert result["before"] == before
                assert result["after"] == {**before, **body}
                assert result["changed"] == applied and writes == int(applied)
            assert invoke("get", "/mirror-sessions", **options)["data"] == [result["after"]]
        finally:
            server.shutdown()
            worker.join()


def check_switchctl(binary):
    binary = Path(binary).resolve()
    status, document = run_cli(binary, ["api", "openapi"])
    assert status == 0
    validate(document)
    transport = document["x-switchctl-transport"]
    assert transport["executable"] == "switchctl" and transport["type"] == "process"
    assert "servers" not in document
    fixture = ROOT / "internal/drivers/switching/tplinkjetstream/testdata/sg2008"
    host = fixture.as_uri().replace("file:", "jetstream-fixture:", 1)
    fixture_target = [flag.replace("{host}", host) for flag in transport["target"]["required"]]

    def invoke(method, path, *, resource=None, body=None, error=None, mode=None,
               validate_body=True, target=None, password=""):
        operation = document["paths"][path][method]
        if resource is not None:
            path = path.replace("{id}", resource)
        args = [
            token.replace("{method-lowercase}", method).replace("{resource-path}", path)
            for token in transport["argv"]
        ]
        if "x-switchctl-required-arguments" in operation:
            args.extend(operation["x-switchctl-required-arguments"])
        elif method != "get":
            args.extend(transport["mutation"][mode or "preview"])
        if body is not None:
            validator = schema_validator(document, json_schema(operation["requestBody"]))
            if validate_body:
                validator.validate(body)
            else:
                assert not validator.is_valid(body), (method, path, body)
            args.extend(transport["requestBody"]["flags"]["stdin"])
        exit_code, response = run_cli(binary, [*args, *(target or fixture_target)], body, password=password)
        assert exit_code == (1 if error else 0), (method, path, response)
        if error:
            assert response["error"]["code"] == error, (method, path, response)
            response_key = {
                "invalid_request": "400", "not_found": "404", "method_not_allowed": "405",
                "conflict": "409", "apply_uncertain": "500", "unsupported": "501", "unavailable": "503",
            }[error]
        else:
            response_key = "200"
        response_spec = operation["responses"][response_key]
        if "$ref" in response_spec:
            component = response_spec["$ref"].removeprefix("#/components/responses/")
            response_spec = document["components"]["responses"][component]
        schema_validator(document, json_schema(response_spec)).validate(response)
        return response

    fixture_reads = {
        "/device", "/system", "/capabilities", "/snapshot", "/vlans", "/vlans/{id}",
        "/interfaces", "/interfaces/{id}", "/interfaces/{id}/vlan",
        "/interface-status", "/interfaces/{id}/status",
        "/mirror-sessions", "/mirror-sessions/{id}", "/syslog",
    }
    bodies = {
        "createVLAN": {"vlan_id": 42, "name": "Fixture"},
        "patchVLAN": {"name": "Renamed"},
        "patchVLANMode": {"mode": "none"},
        "patchInterface": {"pvid": 30},
        "patchInterfacePoE": {"enabled": False},
        "patchSystem": {"contact": "", "name": "rack"},
        "patchFirmwareBoot": {"next_boot": "image2"},
        "patchConfigurationBoot": {"next_boot": "config2"},
        "prepareFirmware": {"directory": "prepared", "latest": True},
        "deployFirmware": {"directory": "prepared"},
        "upgradeFirmware": {"directory": "prepared"},
        "patchLAGConfig": {"mode": "static", "members": ["1/0/1", "1/0/2"]},
        "patchLACP": {"system_priority": 1},
        "patchLACPPort": {"timeout": "short"},
        "planManagementIPv4": {"mode": "dhcp"},
        "patchTelnetCLI": {"enabled": False},
        "patchSSHCLI": {"enabled": False},
        "createSyslogDestination": {"host": "collector.example"},
        "patchNTP": {"add": {"host": "time.example", "port": 123}},
        "patchLLDPConfig": {"enabled": False},
        "patchRSTPConfig": {"priority": 32768},
        "patchRSTPPort": {"edge": True},
        "patchBPDUPassthrough": {"enabled": False, "expected_live_ports": ["4"]},
        "patchMSTPRegion": {"revision": 1},
        "createMSTPInstance": {"id": 1, "vlans": [42]},
        "patchMSTPInstance": {"priority": 32768},
        "patchLoopDetection": {"enabled": False},
        "patchIGMPSnoopingConfig": {"global": {"enabled": False}},
        "patchIGMPFastLeave": {"enabled": True},
        "patchMLDSnoopingConfig": {"vlan": {"id": 42, "enabled": True}},
        "patchMLDFastLeave": {"enabled": False},
        "patchDHCPSnooping": {"port": {"port": "1/0/1", "trusted": True}},
        "patchMirrorSession": {"enabled": False},
        "patchQoS": {"trust_mode": "dscp"},
        "patchQoSPort": {"cos": 0},
        "patchARPInspection": {"vlan": {"id": 42, "enabled": True}},
        "patchStormControl": {"broadcast_kbps": 0},
        "patchManagementWeb": {"idle_timeout_minutes": 15},
    }
    fixture_writes = {"createVLAN", "patchVLAN", "deleteVLAN", "patchInterface"}
    seen_ids = set()
    needed_bodies = set()
    for path, methods in document["paths"].items():
        for method, operation in methods.items():
            operation_id = operation["operationId"]
            assert operation_id not in seen_ids, operation_id
            seen_ids.add(operation_id)
            if "{id}" not in path:
                resource = None
            elif path.startswith("/vlans/"):
                resource = "30"
            elif path.startswith(("/mirror-sessions/", "/spanning-tree/mstp/")):
                resource = "1"
            elif path.startswith(("/lags/", "/lag-config/")):
                resource = "t1"
            elif path.startswith("/syslog/"):
                resource = "collector.example"
            else:
                resource = "1%2F0%2F7"
            if "requestBody" in operation:
                needed_bodies.add(operation_id)
            supported = path in fixture_reads if method == "get" else operation_id in fixture_writes
            invoke(method, path, resource=resource, body=bodies.get(operation_id),
                   error=None if supported else "unsupported")
    assert needed_bodies == set(bodies)
    ntp_patch = document["paths"]["/ntp"]["patch"]
    servers = [{"host": "192.0.2.10", "role": "primary", "port": 123},
               {"host": "time.example", "role": "secondary", "port": 123}]
    schema_validator(document, json_schema(ntp_patch["requestBody"])).validate(
        {"mode": "unicast", "servers": servers})
    response_schema = schema_validator(document, json_schema(ntp_patch["responses"]["200"]))
    for dry_run in (True, False):
        data = {"changed": not dry_run, "dry_run": dry_run,
                "before": {"mode": "local", "servers": []},
                "after": {"mode": "unicast", "servers": servers}}
        if dry_run:
            data["would_change"] = True
        response_schema.validate({"api_version": 1, "data": data})
    invoke("patch", "/ntp", body={"remove": "time.example"}, error="unsupported")
    for body in ({"add": {"host": "time.example"}, "remove": ""}, {"add": {"host": "time.example", "port": 0}}):
        invoke("patch", "/ntp", body=body, error="invalid_request", validate_body=False)

    for mode in ("preview", "apply"):
        response = invoke("post", "/vlans", mode=mode, body={
            "vlan_id": 42, "name": "Fixture", "tagged_ports": ["1/0/2", "1/0/5"],
        })
        assert response["data"]["before"] is None and response["data"]["after"]["vlan_id"] == 42
        assert response["data"]["changed"] == (mode == "apply")
        assert response["data"].get("would_change") == (True if mode == "preview" else None)
        warning, = response["warnings"]
        assert warning["code"] == "live_port_change" and warning["ports"] == ["1/0/2"]
    invoke("get", "/vlans/{id}", resource="42", error="not_found")
    for path, resource, body in (
        ("/interfaces/{id}", "1%2F0%2F7", {"enabled": None}),
        ("/interfaces/{id}", "1%2F0%2F7", {"port": "1/0/8", "enabled": False}),
        ("/igmp-snooping/config", None, {"global": {"enabled": False, "unknown": 1}}),
        ("/mld-snooping/config", None, {"global": {"enabled": False}, "vlan": {"id": 42, "enabled": False}}),
        ("/mirror-sessions/{id}", "1", {"enabled": False, "destination_ingress": False}),
        ("/loop-detection", None, {"enabled": True, "mode": "detection"}),
        ("/qos", None, {"wrr_weights": [None]}),
    ):
        invoke("patch", path, resource=resource, body=body, error="invalid_request", validate_body=False)
    invoke("patch", "/loop-detection", body={"mode": "detection"}, error="unsupported")
    invoke("post", "/firmware/prepare", body={
        "directory": "prepared", "latest": True, "image": "sysupgrade.bin",
    }, error="invalid_request", validate_body=False)

    check_mirror_session(invoke)


def check_wifictl(binary):
    contract = Contract("wifictl", binary)
    fixture = ROOT / "internal/drivers/wireless/omada/testdata/eap773-v2"
    target = ["--replay", fixture]
    for operation in ("device", "capabilities", "wlans", "radios", "rf"):
        contract.run(operation, target)
    contract.run("neighbors", target, error="unsupported")
    contract.run("regulatory", target, error="unsupported")
    contract.run("scan", target, error="unsupported", radio_id="radio1")
    request = {"api_version": 1, "operation": "wlan.delete", "ssid": "Fixture"}
    route = {"resource": "wlans", "method": "DELETE"}
    contract.run("preview", target, request, error="unsupported", **route)
    contract.run("apply", ["--host", "192.0.2.10"], {**request, "api_version": 2}, error="invalid_request", **route)


def check_change_set_protocol(binary, stage):
    code, document = run_cli(binary, ["api", "openapi"])
    assert code == 0
    validate(document)
    session = document["x-switchctl-transport"]["session"]
    requests = [stage, {"op": "unstage", "step": 1}, {"op": "exit"}]
    for request in requests:
        schema_validator(document, session["request"]).validate(request)
    args = [arg.format(host="192.0.2.10") for arg in session["argv"]]
    result = subprocess.run(
        [binary, *args],
        input="".join(json.dumps(request) + "\n" for request in requests),
        capture_output=True,
        text=True,
        timeout=20,
    )
    assert result.returncode == 0 and not result.stderr, (result.stdout, result.stderr)
    replies = [json.loads(line) for line in result.stdout.splitlines()]
    assert [reply.get("data") for reply in replies] == [{"step": 1}, {"step": 1}, {"exited": True}]
    for reply in replies:
        schema_validator(document, session["response"]).validate(reply)


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(f"usage: {sys.argv[0]} SWITCHCTL WIFICTL")
    check_switchctl(sys.argv[1])
    check_wifictl(sys.argv[2])
    check_change_set_protocol(sys.argv[1], {
        "op": "stage", "method": "patch", "path": "/vlans/42", "body": {"name": "guest"},
    })
    check_change_set_protocol(sys.argv[2], {
        "op": "stage", "method": "delete", "path": "/wlans/guest",
    })
    print("Both OpenAPI documents and CLI JSON contracts verified.")
