package switchcli

import (
	"context"

	"github.com/cavanaug/switchctl/internal/switchclient"
)

type apiRead func(*switchclient.Client, context.Context) (any, error)

func readResource[T any](read func(*switchclient.Client, context.Context) (T, error)) apiRead {
	return func(client *switchclient.Client, ctx context.Context) (any, error) {
		return read(client, ctx)
	}
}

var apiReads = map[string]apiRead{
	"device":             func(client *switchclient.Client, _ context.Context) (any, error) { return client.Device(), nil },
	"snapshot":           readResource((*switchclient.Client).Snapshot),
	"vlans":              readResource((*switchclient.Client).VLANs),
	"interfaces":         readResource((*switchclient.Client).Interfaces),
	"lags":               readResource((*switchclient.Client).LAGs),
	"management_ipv4":    readResource((*switchclient.Client).ManagementIPv4),
	"management_ipv6":    readResource((*switchclient.Client).ManagementIPv6),
	"system_info":        readResource((*switchclient.Client).SystemInfo),
	"syslog":             readResource((*switchclient.Client).Syslog),
	"lldp":               readResource((*switchclient.Client).LLDPConfig),
	"lldp_local":         readResource((*switchclient.Client).LLDPLocal),
	"lldp_neighbors":     readResource((*switchclient.Client).LLDPNeighbors),
	"spanning_tree":      readResource((*switchclient.Client).SpanningTree),
	"rstp":               readResource((*switchclient.Client).RSTPConfig),
	"bpdu_passthrough":   readResource((*switchclient.Client).BPDUPassthrough),
	"rstp_ports":         readResource((*switchclient.Client).RSTPPorts),
	"lag_config":         readResource((*switchclient.Client).LAGConfig),
	"loop_detection":     readResource((*switchclient.Client).LoopDetection),
	"loop_ports":         readResource((*switchclient.Client).LoopPorts),
	"igmp_config":        readResource((*switchclient.Client).IGMPConfig),
	"igmp_groups":        readResource((*switchclient.Client).IGMPGroups),
	"mld_config":         readResource((*switchclient.Client).MLDConfig),
	"mld_groups":         readResource((*switchclient.Client).MLDGroups),
	"igmp_fast_leave":    readResource((*switchclient.Client).IGMPFastLeave),
	"mld_fast_leave":     readResource((*switchclient.Client).MLDFastLeave),
	"dhcp_snooping":      readResource((*switchclient.Client).DHCPConfig),
	"dhcp_bindings":      readResource((*switchclient.Client).DHCPBindings),
	"mirror_sessions":    readResource((*switchclient.Client).PortMirroring),
	"poe_ports":          readResource((*switchclient.Client).PoEPorts),
	"qos":                readResource((*switchclient.Client).QoSGlobal),
	"mstp":               readResource((*switchclient.Client).MSTP),
	"arp_inspection":     readResource((*switchclient.Client).DAI),
	"igmp_snooping":      readResource((*switchclient.Client).IGMPSnooping),
	"loop_protection":    readResource((*switchclient.Client).LoopProtection),
	"jumbo_frames":       readResource((*switchclient.Client).JumboFrames),
	"mac_table":          readResource((*switchclient.Client).MACTable),
	"interface_status":   readResource((*switchclient.Client).InterfaceStatus),
	"interface_counters": readResource((*switchclient.Client).InterfaceCounters),
	"storm_control":      readResource((*switchclient.Client).StormControl),
	"qos_ports":          readResource((*switchclient.Client).PortQoS),
}

type apiWriteResource struct {
	bodyKey string
	fields  []string
}

var apiWrites = map[string]apiWriteResource{
	"vlans":            {"vlan", []string{"vlan_id", "name", "tagged_ports", "untagged_ports"}},
	"interfaces":       {"interface", []string{"port", "pvid", "description", "enabled", "admission", "isolated", "force"}},
	"vlan_mode":        {"vlan_mode", []string{"mode"}},
	"telnet_cli":       {"telnet_cli", []string{"enabled"}},
	"ssh_cli":          {"ssh_cli", []string{"enabled"}},
	"management_ipv4":  {"management_ipv4", []string{"mode", "address", "gateway", "name_servers"}},
	"system_settings":  {"system_settings", []string{"name", "location", "contact"}},
	"syslog":           {"syslog", []string{"host"}},
	"lldp":             {"lldp", []string{"enabled", "advertisement_interval_seconds", "hold_multiplier"}},
	"storm_control":    {"storm_control", []string{"port", "broadcast_kbps", "unknown_multicast_kbps", "unknown_unicast_kbps"}},
	"qos_ports":        {"qos_ports", []string{"port", "cos", "trust_enabled"}},
	"rstp":             {"rstp", []string{"enabled", "protocol", "priority", "forward_delay_seconds", "max_age_seconds", "transmit_hold_count", "hello_time_seconds", "expected_live_ports"}},
	"bpdu_passthrough": {"bpdu_passthrough", []string{"enabled", "port", "expected_live_ports"}},
	"rstp_ports":       {"rstp_ports", []string{"port", "enabled", "priority", "path_cost", "edge", "point_to_point"}},
	"loop_detection":   {"loop_detection", []string{"enabled"}},
	"lag_config":       {"lag_config", []string{"id", "mode", "members"}},
	"lacp":             {"lacp", []string{"system_priority", "load_balance_algorithm"}},
	"lacp_ports":       {"lacp_ports", []string{"port", "timeout"}},
	"igmp_config":      {"igmp_config", []string{"global", "vlan"}},
	"mld_config":       {"mld_config", []string{"global", "vlan"}},
	"igmp_fast_leave":  {"igmp_fast_leave", []string{"port", "enabled"}},
	"mld_fast_leave":   {"mld_fast_leave", []string{"port", "enabled"}},
	"dhcp_snooping":    {"dhcp_snooping", []string{"global", "vlan", "port"}},
	"mirror_sessions": {"mirror_sessions", []string{
		"session_id", "enabled", "destination_port", "destination_ingress", "rx_source_ports", "tx_source_ports",
	}},
	"poe_ports":      {"poe_ports", []string{"port", "enabled", "priority", "power_limit_watts"}},
	"qos":            {"qos", []string{"enabled", "trust_mode", "scheduler", "wrr_weights"}},
	"mstp_region":    {"mstp_region", []string{"name", "revision"}},
	"mstp_instances": {"mstp_instances", []string{"id", "vlans", "priority"}},
	"arp_inspection": {"arp_inspection", []string{"vlan", "port", "validation"}},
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
