package switchcli

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type apiRead func(*switchclient.Client, context.Context, string) (any, error)

type apiRoute struct {
	apiOperation
	read apiRead
}

// Only map routes when the profile flag covers the exact requested operation.
// For example, no configurable web timeout does not mean GET management/web
// is unsupported: the firmware may report a fixed timeout.
var apiFirmwareFeature = map[string]switches.FirmwareFeature{
	"/ntp":                        switches.FirmwareNTP,
	"/syslog":                     switches.FirmwareSyslog,
	"/syslog/{id}":                switches.FirmwareSyslog,
	"/lldp/local":                 switches.FirmwareLLDPLocal,
	"/lldp/config":                switches.FirmwareLLDPConfig,
	"/lldp/neighbors":             switches.FirmwareLLDP,
	"/mirror-sessions":            switches.FirmwareMirroring,
	"/mirror-sessions/{id}":       switches.FirmwareMirroring,
	"/qos":                        switches.FirmwareQoS,
	"/qos/ports":                  switches.FirmwarePortQoS,
	"/qos/ports/{id}":             switches.FirmwarePortQoS,
	"/storm-control":              switches.FirmwareStormControl,
	"/storm-control/{id}":         switches.FirmwareStormControl,
	"/jumbo-frames":               switches.FirmwareJumboFrames,
	"/dhcp-snooping":              switches.FirmwareDHCPSnooping,
	"/dhcp-snooping/bindings":     switches.FirmwareDHCPSnooping,
	"/arp-inspection":             switches.FirmwareDAI,
	"/lag-config":                 switches.FirmwareLAGConfig,
	"/lag-config/{id}":            switches.FirmwareLAGConfig,
	"/igmp-snooping/config":       switches.FirmwareIGMPConfig,
	"/loop-detection":             switches.FirmwareLoopConfig,
	"/boot/firmware":              switches.FirmwareImageBoot,
	"/poe/ports":                  switches.FirmwarePoE,
	"/interfaces/{id}/poe":        switches.FirmwarePoE,
	"/startup-config/save":        switches.FirmwareStartupSave,
	"/system/reboot":              switches.FirmwareReboot,
	"/interfaces/{id}/cable-test": switches.FirmwareCableTest,
}

func (r apiRoute) capabilityError(client *switchclient.Client, err error) error {
	if !errors.Is(err, switches.ErrUnsupported) || errors.Is(err, switches.ErrApplyUncertain) {
		return err
	}
	operation := r.Method + " " + r.Path
	if client.FirmwareLacks(apiFirmwareFeature[r.Path]) {
		return &apiFailure{Code: "fw_unsupported", Message: "The exact stock firmware was confirmed not to support " + operation + "."}
	}
	var missing switches.MissingCapability
	// The option alone does not establish why the capability is absent.
	// Preserve a qualification rejection only when the driver reports one.
	if errors.As(err, &missing) {
		return switches.MissingCapability(operation)
	}
	return err
}

func getRoute[T any](path, opID, schema string, read func(*switchclient.Client, context.Context) (T, error)) apiRoute {
	return apiRoute{
		apiOperation: apiOperation{Method: "GET", Path: path, ID: opID, ReadSchema: schema},
		read: func(client *switchclient.Client, ctx context.Context, _ string) (any, error) {
			return read(client, ctx)
		},
	}
}

func applyRoute[T any](path, opID, schema string, apply func(*switchclient.Client, context.Context) (T, error)) apiRoute {
	return apiRoute{
		apiOperation: apiOperation{Method: "POST", Path: path, ID: opID, ReadSchema: schema, ApplyOnly: true},
		read: func(client *switchclient.Client, ctx context.Context, _ string) (any, error) {
			return apply(client, ctx)
		},
	}
}

func instanceRoute[T any](path, opID, schema, idType string,
	read func(*switchclient.Client, context.Context) ([]T, error), key func(T) string,
) apiRoute {
	return apiRoute{
		apiOperation: apiOperation{Method: "GET", Path: path, ID: opID, ReadSchema: schema, IDType: idType},
		read: func(client *switchclient.Client, ctx context.Context, id string) (any, error) {
			rows, err := read(client, ctx)
			if err != nil {
				return nil, err
			}
			var found *T
			for _, row := range rows {
				if key(row) == id {
					if found != nil {
						return nil, errors.New("duplicate device resource identity")
					}
					found = &row
				}
			}
			if found == nil {
				return nil, switchclient.ErrNotFound
			}
			return *found, nil
		},
	}
}

func patchRoute(path, opID, resource, idField, idType string) apiRoute {
	return writeRoute("PATCH", path, opID, resource, idField, idType, "update")
}

func writeRoute(method, path, opID, resource, idField, idType, action string) apiRoute {
	return apiRoute{apiOperation: apiOperation{
		Method: method, Path: path, ID: opID, WriteResource: resource,
		Action: action, IDField: idField, IDType: idType, BodyRequired: method != "DELETE",
	}}
}

func readSystem(client *switchclient.Client, ctx context.Context) (switchclient.SystemInfo, error) {
	info, err := client.SystemInfo(ctx)
	if errors.Is(err, switchclient.ErrUnsupported) {
		return switchclient.SystemInfo{Device: client.Device()}, nil
	}
	return info, err
}

var apiRoutes = []apiRoute{
	getRoute("/device", "getDevice", "device", func(client *switchclient.Client, _ context.Context) (switchclient.Device, error) {
		return client.Device(), nil
	}),
	getRoute("/system", "getSystem", "system_info", readSystem),
	patchRoute("/system", "patchSystem", "system_settings", "", ""),
	getRoute("/capabilities", "getCapabilities", "capabilities", func(client *switchclient.Client, _ context.Context) (map[string]bool, error) {
		return client.Capabilities()
	}),
	getRoute("/snapshot", "getSnapshot", "snapshot", (*switchclient.Client).Snapshot),
	getRoute("/boot/firmware", "getFirmwareBoot", "boot_firmware", (*switchclient.Client).FirmwareBoot),
	patchRoute("/boot/firmware", "patchFirmwareBoot", "boot_firmware", "", ""),
	getRoute("/boot/configuration", "getConfigurationBoot", "boot_configuration", (*switchclient.Client).ConfigurationBoot),
	patchRoute("/boot/configuration", "patchConfigurationBoot", "boot_configuration", "", ""),
	applyRoute("/startup-config/save", "saveStartupConfiguration", "startup_save_result", (*switchclient.Client).SaveStartup),
	applyRoute("/system/reboot", "rebootSwitch", "reboot_result", (*switchclient.Client).Reboot),
	firmwareRoute("/firmware/prepare", "prepareFirmware", "prepare", "firmware_prepare_request"),
	firmwareRoute("/firmware/deploy", "deployFirmware", "deploy", "firmware_deploy_request"),
	firmwareRoute("/firmware/upgrade", "upgradeFirmware", "upgrade", "firmware_upgrade_request"),
	getRoute("/vlans", "listVLANs", "vlans", (*switchclient.Client).VLANs),
	getRoute("/vlan-definitions", "listVLANDefinitions", "vlan_definitions", (*switchclient.Client).VLANDefinitions),
	instanceRoute("/vlans/{id}", "getVLAN", "vlan", "integer", (*switchclient.Client).VLANs,
		func(row switchclient.VLAN) string { return strconv.Itoa(row.ID) }),
	writeRoute("POST", "/vlans", "createVLAN", "vlan", "", "", "create"),
	patchRoute("/vlans/{id}", "patchVLAN", "vlan", "vlan_id", "integer"),
	writeRoute("DELETE", "/vlans/{id}", "deleteVLAN", "vlan", "vlan_id", "integer", "delete"),
	patchRoute("/vlans/mode", "patchVLANMode", "vlan_mode", "", ""),
	getRoute("/interfaces", "listInterfaces", "interfaces", (*switchclient.Client).InterfaceDetails),
	instanceRoute("/interfaces/{id}", "getInterface", "interface", "string", (*switchclient.Client).InterfaceDetails,
		func(row switchclient.Interface) string { return row.Port }),
	patchRoute("/interfaces/{id}", "patchInterface", "interface", "port", "string"),
	cableTestAPIRoute(),
	getRoute("/interface-status", "listInterfaceStatus", "interface_status", (*switchclient.Client).InterfaceStatus),
	instanceRoute("/interfaces/{id}/status", "getInterfaceStatus", "interface_status_row", "string", (*switchclient.Client).InterfaceStatus,
		func(row switchclient.InterfaceStatus) string { return row.Port }),
	getRoute("/interface-counters", "listInterfaceCounters", "interface_counters", (*switchclient.Client).InterfaceCounters),
	instanceRoute("/interfaces/{id}/counters", "getInterfaceCounters", "interface_counter_row", "string", (*switchclient.Client).InterfaceCounters,
		func(row switches.PortCounters) string { return row.Port }),
	{
		apiOperation: apiOperation{Method: "GET", Path: "/interfaces/{id}/vlan", ID: "getInterfaceVLAN", ReadSchema: "interface_vlan", IDType: "string"},
		read: func(client *switchclient.Client, ctx context.Context, id string) (any, error) {
			return client.InterfaceVLAN(ctx, id)
		},
	},
	patchRoute("/interfaces/{id}/vlan", "patchAccessVLAN", "access_vlan", "port", "string"),
	getRoute("/poe/ports", "listPoEPorts", "poe_ports", (*switchclient.Client).PoEPorts),
	instanceRoute("/interfaces/{id}/poe", "getInterfacePoE", "poe_port", "string", (*switchclient.Client).PoEPorts,
		func(row switches.PoEPort) string { return row.Port }),
	patchRoute("/interfaces/{id}/poe", "patchInterfacePoE", "poe_ports", "port", "string"),
	getRoute("/lags", "listLAGs", "lags", (*switchclient.Client).LAGs),
	instanceRoute("/lags/{id}", "getLAG", "lag", "string", (*switchclient.Client).LAGs,
		func(row switchclient.LAG) string { return row.ID }),
	getRoute("/lag-config", "getLAGConfig", "lag_config", (*switchclient.Client).LAGConfig),
	patchRoute("/lag-config/{id}", "patchLAGConfig", "lag_config", "id", "string"),
	patchRoute("/lacp", "patchLACP", "lacp", "", ""),
	patchRoute("/lacp/ports/{id}", "patchLACPPort", "lacp_ports", "port", "string"),
	getRoute("/management/ipv4", "getManagementIPv4", "management_ipv4", (*switchclient.Client).ManagementIPv4),
	patchRoute("/management/ipv4", "planManagementIPv4", "management_ipv4", "", ""),
	getRoute("/management/ipv6", "getManagementIPv6", "management_ipv6", (*switchclient.Client).ManagementIPv6),
	getRoute("/management/web", "getManagementWeb", "management_web", (*switchclient.Client).ManagementWeb),
	patchRoute("/management/web", "patchManagementWeb", "management_web", "", ""),
	patchRoute("/management/telnet-cli", "patchTelnetCLI", "telnet_cli", "", ""),
	patchRoute("/management/ssh-cli", "patchSSHCLI", "ssh_cli", "", ""),
	getRoute("/ntp", "getNTP", "ntp", (*switchclient.Client).NTP),
	patchRoute("/ntp", "patchNTP", "ntp", "", ""),
	getRoute("/syslog", "getSyslog", "syslog", (*switchclient.Client).Syslog),
	writeRoute("POST", "/syslog", "createSyslogDestination", "syslog", "", "", "create"),
	writeRoute("DELETE", "/syslog/{id}", "deleteSyslogDestination", "syslog", "host", "string", "delete"),
	getRoute("/lldp/config", "getLLDPConfig", "lldp", (*switchclient.Client).LLDPConfig),
	patchRoute("/lldp/config", "patchLLDPConfig", "lldp", "", ""),
	getRoute("/lldp/local", "getLLDPLocal", "lldp_local", (*switchclient.Client).LLDPLocal),
	getRoute("/lldp/neighbors", "listLLDPNeighbors", "lldp_neighbors", (*switchclient.Client).LLDPNeighbors),
	getRoute("/spanning-tree", "getSpanningTree", "spanning_tree", (*switchclient.Client).SpanningTree),
	getRoute("/spanning-tree/rstp", "getRSTPConfig", "rstp", (*switchclient.Client).RSTPConfig),
	patchRoute("/spanning-tree/rstp", "patchRSTPConfig", "rstp", "", ""),
	getRoute("/spanning-tree/rstp/ports", "listRSTPPorts", "rstp_ports", (*switchclient.Client).RSTPPorts),
	patchRoute("/spanning-tree/rstp/ports/{id}", "patchRSTPPort", "rstp_ports", "port", "string"),
	getRoute("/spanning-tree/bpdu-passthrough", "listBPDUPassthrough", "bpdu_passthrough", (*switchclient.Client).BPDUPassthrough),
	patchRoute("/spanning-tree/bpdu-passthrough", "patchBPDUPassthrough", "bpdu_passthrough", "", ""),
	getRoute("/spanning-tree/mstp", "getMSTP", "mstp", (*switchclient.Client).MSTP),
	patchRoute("/spanning-tree/mstp/region", "patchMSTPRegion", "mstp_region", "", ""),
	writeRoute("POST", "/spanning-tree/mstp/instances", "createMSTPInstance", "mstp_instances", "", "", "create"),
	patchRoute("/spanning-tree/mstp/instances/{id}", "patchMSTPInstance", "mstp_instances", "id", "integer"),
	writeRoute("DELETE", "/spanning-tree/mstp/instances/{id}", "deleteMSTPInstance", "mstp_instances", "id", "integer", "delete"),
	getRoute("/loop-detection", "getLoopDetection", "loop_detection", (*switchclient.Client).LoopDetection),
	patchRoute("/loop-detection", "patchLoopDetection", "loop_detection", "", ""),
	getRoute("/loop-detection/ports", "listLoopDetectionPorts", "loop_ports", (*switchclient.Client).LoopPorts),
	getRoute("/loop-protection", "getLoopProtection", "loop_protection", (*switchclient.Client).LoopProtection),
	getRoute("/igmp-snooping", "getIGMPSnooping", "igmp_snooping", (*switchclient.Client).IGMPSnooping),
	getRoute("/igmp-snooping/config", "getIGMPSnoopingConfig", "multicast_config", (*switchclient.Client).IGMPConfig),
	patchRoute("/igmp-snooping/config", "patchIGMPSnoopingConfig", "igmp_config", "", ""),
	getRoute("/igmp-snooping/groups", "listIGMPGroups", "multicast_groups", (*switchclient.Client).IGMPGroups),
	getRoute("/igmp-snooping/fast-leave", "listIGMPFastLeave", "multicast_fast_leave", (*switchclient.Client).IGMPFastLeave),
	patchRoute("/igmp-snooping/fast-leave/{id}", "patchIGMPFastLeave", "igmp_fast_leave", "port", "string"),
	getRoute("/mld-snooping/config", "getMLDSnoopingConfig", "multicast_config", (*switchclient.Client).MLDConfig),
	patchRoute("/mld-snooping/config", "patchMLDSnoopingConfig", "mld_config", "", ""),
	getRoute("/mld-snooping/groups", "listMLDGroups", "multicast_groups", (*switchclient.Client).MLDGroups),
	getRoute("/mld-snooping/fast-leave", "listMLDFastLeave", "multicast_fast_leave", (*switchclient.Client).MLDFastLeave),
	patchRoute("/mld-snooping/fast-leave/{id}", "patchMLDFastLeave", "mld_fast_leave", "port", "string"),
	getRoute("/dhcp-snooping", "getDHCPSnooping", "dhcp_config", (*switchclient.Client).DHCPConfig),
	patchRoute("/dhcp-snooping", "patchDHCPSnooping", "dhcp_snooping", "", ""),
	getRoute("/dhcp-snooping/bindings", "listDHCPBindings", "dhcp_bindings", (*switchclient.Client).DHCPBindings),
	getRoute("/mirror-sessions", "listMirrorSessions", "mirror_sessions", (*switchclient.Client).PortMirroring),
	patchRoute("/mirror-sessions/{id}", "patchMirrorSession", "mirror_sessions", "session_id", "integer"),
	getRoute("/qos", "getQoS", "qos_global", (*switchclient.Client).QoSGlobal),
	patchRoute("/qos", "patchQoS", "qos", "", ""),
	getRoute("/qos/ports", "listQoSPorts", "qos_ports", (*switchclient.Client).PortQoS),
	patchRoute("/qos/ports/{id}", "patchQoSPort", "qos_ports", "port", "string"),
	getRoute("/arp-inspection", "getARPInspection", "dai", (*switchclient.Client).DAI),
	patchRoute("/arp-inspection", "patchARPInspection", "arp_inspection", "", ""),
	getRoute("/jumbo-frames", "getJumboFrames", "jumbo_frames", (*switchclient.Client).JumboFrames),
	getRoute("/bridge/fdb", "listBridgeFDB", "mac_table", (*switchclient.Client).MACTable),
	getRoute("/storm-control", "listStormControl", "storm_control", (*switchclient.Client).StormControl),
	patchRoute("/storm-control/{id}", "patchStormControl", "storm_control", "port", "string"),
}

func apiOperations() []apiOperation {
	operations := make([]apiOperation, 0, len(apiRoutes))
	for _, route := range apiRoutes {
		operations = append(operations, route.apiOperation)
	}
	return operations
}

func findAPIRoute(method, path string) (apiRoute, string, error) {
	method = strings.ToUpper(method)
	switch method {
	case "GET", "POST", "PATCH", "DELETE":
	default:
		return apiRoute{}, "", invalidAPI("method must be get, post, patch, or delete")
	}
	raw, decoded, err := apiPathSegments(path)
	if err != nil {
		return apiRoute{}, "", err
	}
	// Prefer a registered literal path even if that method is unavailable on
	// it; e.g. GET /vlans/mode cannot fall through to GET /vlans/{id}.
	bestSpecificity := -1
	var best apiRoute
	var id string
	for _, route := range apiRoutes {
		candidateID, specificity := matchAPIPath(route.Path, raw, decoded)
		if specificity < 0 || specificity < bestSpecificity {
			continue
		}
		if specificity > bestSpecificity {
			best, bestSpecificity = apiRoute{}, specificity
		}
		if route.Method == method {
			best, id = route, candidateID
		}
	}
	if bestSpecificity == -1 {
		return apiRoute{}, "", &apiFailure{Code: "not_found", Message: "The resource path does not exist."}
	}
	if best.Method == "" {
		return apiRoute{}, "", &apiFailure{Code: "method_not_allowed", Message: "The resource does not support this method."}
	}
	if best.IDType == "integer" {
		n, err := strconv.Atoi(id)
		if err != nil || n < 1 || strconv.Itoa(n) != id ||
			(strings.HasPrefix(best.Path, "/vlans/") || best.IDField == "id") && n > 4094 {
			return apiRoute{}, "", invalidAPI("resource ID is outside its canonical decimal range")
		}
	}
	return best, id, nil
}

func apiPathSegments(path string) (raw, decoded []string, err error) {
	if len(path) < 2 || len(path) > maxAPIInput || path[0] != '/' || strings.ContainsAny(path, "?#\\") {
		return nil, nil, invalidAPI("expected an absolute resource path without a query or fragment")
	}
	raw = strings.Split(path[1:], "/")
	decoded = make([]string, len(raw))
	for i, part := range raw {
		value, err := url.PathUnescape(part)
		if err != nil || !utf8.ValidString(value) || strings.ContainsFunc(part, unicode.IsSpace) ||
			value == "" || strings.TrimSpace(value) != value || value == "." || value == ".." ||
			strings.ContainsFunc(value, unicode.IsControl) {
			return nil, nil, invalidAPI("resource path contains an invalid segment")
		}
		decoded[i] = value
	}
	return raw, decoded, nil
}

func matchAPIPath(template string, raw, decoded []string) (id string, specificity int) {
	parts := strings.Split(template[1:], "/")
	if len(raw) != len(parts) {
		return "", -1
	}
	for i, part := range parts {
		if part == "{id}" {
			id = decoded[i]
		} else if part == raw[i] {
			specificity++
		} else {
			return "", -1
		}
	}
	return id, specificity
}

var apiWriteFields = map[string][]string{
	"boot_firmware":      {"next_boot"},
	"boot_configuration": {"next_boot"},

	"vlan":             {"vlan_id", "name", "tagged_ports"},
	"interface":        {"port", "pvid", "description", "enabled", "admission", "isolated", "force"},
	"access_vlan":      {"port", "vlan_id"},
	"vlan_mode":        {"mode"},
	"telnet_cli":       {"enabled"},
	"ssh_cli":          {"enabled"},
	"management_ipv4":  {"mode", "address", "gateway", "name_servers"},
	"management_web":   {"idle_timeout_minutes"},
	"system_settings":  {"name", "location", "contact"},
	"syslog":           {"host", "port"},
	"ntp":              {"add", "remove", "mode", "servers"},
	"lldp":             {"enabled", "advertisement_interval_seconds", "hold_multiplier"},
	"storm_control":    {"port", "broadcast_kbps", "unknown_multicast_kbps", "unknown_unicast_kbps"},
	"qos_ports":        {"port", "cos", "trust_enabled"},
	"rstp":             {"enabled", "protocol", "priority", "forward_delay_seconds", "max_age_seconds", "transmit_hold_count", "hello_time_seconds", "expected_live_ports"},
	"bpdu_passthrough": {"enabled", "port", "expected_live_ports"},
	"rstp_ports":       {"port", "enabled", "priority", "path_cost", "edge", "point_to_point"},
	"loop_detection":   {"enabled", "mode"},
	"lag_config":       {"id", "mode", "members"},
	"lacp":             {"system_priority", "load_balance_algorithm"},
	"lacp_ports":       {"port", "timeout"},
	"igmp_config":      {"global", "vlan"},
	"mld_config":       {"global", "vlan"},
	"igmp_fast_leave":  {"port", "enabled"},
	"mld_fast_leave":   {"port", "enabled"},
	"dhcp_snooping":    {"global", "vlan", "port"},
	"mirror_sessions":  {"session_id", "enabled", "destination_port", "destination_ingress", "rx_source_ports", "tx_source_ports"},
	"poe_ports":        {"port", "enabled", "priority", "power_limit_watts"},
	"qos":              {"enabled", "trust_mode", "scheduler", "wrr_weights"},
	"mstp_region":      {"name", "revision"},
	"mstp_instances":   {"id", "vlans", "priority"},
	"arp_inspection":   {"vlan", "port", "validation"},
}

var snoopingWriteFields = map[string][]string{
	"global": {"enabled", "report_suppression"},
	"vlan":   {"id", "enabled", "version"},
}

var nestedWriteFields = map[string]map[string][]string{
	"igmp_config": snoopingWriteFields,
	"mld_config":  snoopingWriteFields,
	"dhcp_snooping": {
		"global": {"enabled", "mac_verify"},
		"vlan":   {"id", "enabled"},
		"port":   {"port", "trusted"},
	},
	"arp_inspection": {
		"vlan":       {"id", "enabled"},
		"port":       {"port", "trusted"},
		"validation": {"source_mac", "destination_mac", "ip"},
	},
}
