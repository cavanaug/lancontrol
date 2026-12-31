"""Validate the published API contracts and offline CLI responses."""

from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
from threading import Thread

from jsonschema import Draft202012Validator
from openapi_spec_validator import validate


ROOT = Path(__file__).resolve().parent.parent
TRANSPORT = "x-lanctl-transport"
SWITCH_FIXTURE_HOST = (ROOT / "internal/drivers/switching/tplinkjetstream/testdata/sg2008").as_uri().replace(
    "file:", "jetstream-fixture:", 1,
)
WIRELESS_REPLAY = ROOT / "internal/drivers/wireless/omada/testdata/eap773-v2"
ERROR_STATUS = {
    "invalid_request": "400", "authentication_failed": "401", "not_found": "404",
    "method_not_allowed": "405", "conflict": "409", "unsupported": "422",
    "fw_unsupported": "424", "apply_uncertain": "500", "unavailable": "501", "operation_failed": "503",
}


def run_cli(binary, args, request=None, *, password=""):
    result = subprocess.run(
        [binary, *args],
        input=json.dumps(request) if request is not None else "",
        capture_output=True,
        text=True,
        env={**os.environ, "LANCONTROL_USERNAME": "admin" if password else "", "LANCONTROL_PASSWORD": password},
        timeout=20,
    )
    assert not result.stderr, (binary, args, result.stderr)
    return result.returncode, json.loads(result.stdout)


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


def check_response(document, operation, response, status, error=None, *, context=None):
    assert status == (1 if error else 0), (context, status, response)
    response_label = "200"
    if error:
        code = response["error"]["code"]
        assert code in (error if isinstance(error, tuple) else (error,)), (context, response)
        response_label = ERROR_STATUS[code]
    responses = operation["responses"]
    response_spec = responses.get(response_label) or responses["default"]
    if "$ref" in response_spec:
        component = response_spec["$ref"].removeprefix("#/components/responses/")
        response_spec = document["components"]["responses"][component]
    schema_validator(document, json_schema(response_spec)).validate(response)


def route_invoker(binary, document, fixture_target):
    transport = document[TRANSPORT]

    def invoke(method, path, *, resource=None, body=None, error=None, mode=None,
               validate_body=True, target=None, password="", **parameters):
        operation = document["paths"][path][method]
        if resource is not None:
            parameters["id"] = resource
        path = path.format(**parameters)
        args = [
            token.replace("{method-lowercase}", method).replace("{resource-path}", path)
            for token in transport["argv"]
        ]
        required = operation.get("x-lanctl-required-arguments", operation.get("x-cli-required-args"))
        if required is not None:
            args.extend(token.format(**parameters) for token in required)
        elif method != "get":
            args.extend(transport["mutation"][mode or "preview"])
        assert ("requestBody" in operation) == (body is not None), (method, path)
        if body is not None:
            validator = schema_validator(document, json_schema(operation["requestBody"]))
            if validate_body:
                validator.validate(body)
            else:
                assert not validator.is_valid(body), (method, path, body)
            args.extend(transport["requestBody"]["flags"]["stdin"])
        if target is None:
            target = fixture_target
        status, response = run_cli(binary, [*args, *target], body, password=password)
        check_response(document, operation, response, status, error, context=(method, path))
        return response

    return invoke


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
            options = {"target": ["--host", f"http://127.0.0.1:{server.server_port}"],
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


def check_switch(binary, document):
    transport = document[TRANSPORT]
    assert transport["credentials"]["usernameEnvironmentVariable"] == "LANCONTROL_USERNAME"
    assert transport["credentials"]["passwordEnvironmentVariable"] == "LANCONTROL_PASSWORD"
    target = [flag.format(host=SWITCH_FIXTURE_HOST) for flag in transport["target"]["required"]]
    invoke = route_invoker(binary, document, target)

    fixture_reads = {
        "/device", "/system", "/capabilities", "/snapshot", "/vlans", "/vlans/{id}",
        "/vlan-definitions",
        "/interfaces", "/interfaces/{id}", "/interfaces/{id}/vlan",
        "/interface-status", "/interfaces/{id}/status",
        "/mirror-sessions", "/syslog",
    }
    bodies = {
        "createVLAN": {"vlan_id": 42, "name": "Fixture"},
        "patchVLAN": {"name": "Renamed"},
        "patchVLANMode": {"mode": "none"},
        "patchInterface": {"pvid": 30},
        "patchAccessVLAN": {"vlan_id": 30},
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
    assert all("get" in document["paths"][path] for path in fixture_reads)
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
                   error=None if supported else ("unsupported", "unavailable"))
    assert needed_bodies == set(bodies)
    vlan_rows = invoke("get", "/vlans")["data"]
    definitions = invoke("get", "/vlan-definitions")["data"]
    assert definitions == [{"vlan_id": row["vlan_id"], "name": row["name"]} for row in vlan_rows]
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
    invoke("patch", "/ntp", body={"remove": "time.example"}, error="unavailable")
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
    invoke("get", "/device", target=["--host", "http://127.0.0.1:1"], error="invalid_request")

    check_mirror_session(invoke)
    return len(seen_ids)


def check_wireless(binary, document):
    invoke = route_invoker(binary, document, ["--replay", WIRELESS_REPLAY])
    supported_reads = {"device", "capabilities", "wlans", "radios", "rf"}
    security = {"security": "wpa2-personal", "bands": ["5ghz"]}
    credentials = {"credentials": [{"passphrase": "fixture-only", "vlan": 42}]}
    bodies = {
        "wlan.create": {"ssid": "Fixture", **security, **credentials},
        "wlan.update": {**security, "vlan": 42},
        "wlan.rotate-credentials": {**security, **credentials},
        "radio.update": {"channel": 36},
        "regulatory.update": {"country": "US"},
        "client.disconnect": {"interface": "wlan0"},
    }
    identifiers = {"ssid": "Fixture", "id": "radio1", "mac": "02%3A00%3A00%3A00%3A00%3A01"}
    seen_ids = set()
    needed_bodies = set()
    for path, methods in document["paths"].items():
        for method, operation in methods.items():
            operation_id = operation["operationId"]
            assert operation_id not in seen_ids, operation_id
            seen_ids.add(operation_id)
            if "requestBody" in operation:
                needed_bodies.add(operation_id)
            response = invoke(method, path, body=bodies.get(operation_id), radio_id="radio1",
                              error=None if operation_id in supported_reads else "unavailable", **identifiers)
            if operation_id == "wlans":
                assert len(response["data"]) == 3
    assert supported_reads <= seen_ids
    assert needed_bodies == set(bodies)

    # Replay rejects all mutations before reading their body. With an explicit
    # loopback target, malformed input must instead fail before opening SSH.
    invoke("patch", "/radios/{id}", id="radio1", body={"channel": 36, "api_version": 2},
           mode="apply", target=["--host", "ssh://127.0.0.1:1"], error="invalid_request", validate_body=False)
    operation = document["paths"]["/radios"]["get"]
    args = ["api", "patch", "/radios", "--schema", "wireless-v1"]
    status, response = run_cli(binary, args)
    check_response(document, operation, response, status, "method_not_allowed", context=args)
    return len(seen_ids)


def check_change_set_protocol(binary, document, stage):
    session = document[TRANSPORT]["session"]
    unstage = {"op": "unstage", "step": 1}
    requests = [stage, unstage, unstage, {"op": "exit"}]
    for request in requests:
        schema_validator(document, session["request"]).validate(request)
    args = [arg.format(host=SWITCH_FIXTURE_HOST) for arg in session["argv"]]
    result = subprocess.run(
        [binary, *args],
        input="".join(json.dumps(request) + "\n" for request in requests),
        capture_output=True,
        text=True,
        timeout=20,
    )
    assert result.returncode == 0 and not result.stderr, (result.stdout, result.stderr)
    replies = [json.loads(line) for line in result.stdout.splitlines()]
    assert [reply.get("data") for reply in replies] == [{"step": 1}, {"step": 1}, None, {"exited": True}]
    assert replies[2]["error"]["code"] == "not_found"
    for reply in replies:
        schema_validator(document, session["response"]).validate(reply)


def check_lanctl(binary):
    status, index = run_cli(binary, ["api", "openapi"])
    assert status == 0 and index["executable"] == "lanctl"
    assert index["api_version"] == 1 and len(index["contracts"]) == 2
    specs = {}
    for contract in index["contracts"]:
        schema = contract["schema"]
        status, spec = run_cli(binary, contract["argv"])
        assert status == 0 and schema not in specs and "servers" not in spec and "x-cli" not in spec
        validate(spec)
        Draft202012Validator.check_schema({"$defs": spec["components"]["schemas"]})
        transport = spec[TRANSPORT]
        assert transport["executable"] == "lanctl" and transport["schema"] == schema and transport["type"] == "process"
        specs[schema] = spec
    assert set(specs) == {"switch-v1", "wireless-v1"}

    switch = specs["switch-v1"]
    wireless = specs["wireless-v1"]
    switch_operations = check_switch(binary, switch)
    wireless_operations = check_wireless(binary, wireless)
    for path in ("/device", "/capabilities"):
        args = ["api", "get", path, "--host", SWITCH_FIXTURE_HOST]
        status, response = run_cli(binary, args)
        for document in specs.values():
            check_response(document, document["paths"][path]["get"], response, status, "invalid_request", context=args)
    check_change_set_protocol(binary, switch, {
        "op": "stage", "method": "patch", "path": "/vlans/42", "body": {"name": "guest"},
    })
    check_change_set_protocol(binary, wireless, {
        "op": "stage", "method": "delete", "path": "/wlans/guest",
    })
    print(f"Validated emitted OpenAPI, {switch_operations} switch operations, "
          f"{wireless_operations} wireless operations, and both JSONL sessions.")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit(f"usage: {sys.argv[0]} LANCTL")
    with TemporaryDirectory(prefix="lanctl-api-schemas-") as isolated_config:
        # Never resolve fixture endpoints using the operator's client config.
        os.environ.update(XDG_CONFIG_HOME=isolated_config, LANCONTROL_CONFIG="", LANCONTROL_INVENTORY="",
                          LANCONTROL_USERNAME="", LANCONTROL_PASSWORD="")
        check_lanctl(Path(sys.argv[1]).resolve())
