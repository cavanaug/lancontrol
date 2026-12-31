package trendnetrest

import (
	"net/http"
	"strings"
)

func requestDescription(method, path string) string {
	verb := "Read "
	if method != http.MethodGet {
		verb = "Apply "
	}
	switch strings.TrimSuffix(path, "/") {
	case "":
		return "Probe TRENDnet REST"
	case "/static/js/module_name.js":
		return "Read model marker"
	case "/api/system/login":
		return "Log in"
	case "/api/system/logout":
		return "Log out"
	case rebootPath:
		return "Reboot device"
	case systemSettingsPath:
		if method != http.MethodGet {
			return "Apply system name"
		}
		return "Read system name"
	case systemStatusPath:
		return "Read system status"
	case "/api/system/utilization":
		return "Read CPU and memory"
	case physicalBoardPath:
		return "Read board info"
	case sessionWebPath:
		return verb + "web access"
	case cliAccessPath:
		return verb + "CLI access"
	case ntpTimePath:
		return verb + "NTP"
	case syslogPath:
		return verb + "syslog"
	case syslogPath + "/remote":
		return "Apply syslog collector"
	case syslogPath + "/delete_remote":
		return "Delete syslog collector"
	case "/api/system/settings/jumboframe":
		return verb + "jumbo frames"
	case "/api/system/config/backup":
		return "Prepare config backup"
	case managementIPv4Path, managementIPv4ApplyPath:
		return verb + "management IPv4"
	case managementIPv4Path + "/ipv6/advanced":
		return "Read management IPv6"
	case "/api/system/settings/network":
		return "Read IPv4 interfaces"
	case "/api/system/settings/network/ipv6":
		return "Read IPv6 interfaces"
	case "/api/ports":
		if method != http.MethodGet {
			return "Apply port config"
		}
		return "Read port status"
	case "/api/ports/portprofile":
		return "Read port profiles"
	case "/api/ports/statistics":
		return "Read port counters"
	case vlanWritePath:
		if method != http.MethodGet {
			return "Apply VLAN config"
		}
		return "List VLANs"
	case "/api/delete_vlans":
		return "Delete VLANs"
	case "/api/vlans/advanced":
		return "Read port VLANs"
	case "/api/vlans/vtp":
		return "Read VTP"
	case "/api/gvrp":
		return "Read GVRP"
	case "/api/voicevlan":
		return "Read voice VLAN"
	case topologyLAGPath:
		return verb + "LAGs"
	case "/api/macaddr":
		return "Read MAC table"
	case lldpPath:
		return verb + "LLDP config"
	case lldpPath + "/local":
		return "Read local LLDP"
	case lldpPath + "/remote":
		return "Read LLDP neighbors"
	case stpConfigPath:
		return verb + "STP"
	case rstpPortsPath:
		return verb + "RSTP ports"
	case cistPortsPath:
		return verb + "CIST ports"
	case mstInstancesPath:
		return verb + "MST instances"
	case mstDeletePath:
		return "Delete MST instance"
	case loopDetectionPath:
		return verb + "loop detection"
	case mirrorPath:
		return verb + "port mirroring"
	case "/api/igmp":
		return verb + "IGMP snooping"
	case "/api/mld":
		return verb + "MLD snooping"
	case trafficDHCP:
		return verb + "DHCP snooping"
	case trafficDHCPTrust:
		return verb + "DHCP trust"
	case trafficDHCPBindings, trafficDHCPBindingsV2:
		return "Read DHCP bindings"
	case daiVLANPath:
		return verb + "DAI VLANs"
	case daiPortPath:
		return verb + "DAI ports"
	case daiValidationPath:
		return verb + "DAI validation"
	case stormControlPath:
		return verb + "storm control"
	case qosGlobalPath:
		return verb + "QoS"
	case portQoSPath:
		return verb + "port QoS"
	case poePortsPath:
		return verb + "PoE ports"
	case poeSchedulePath:
		return verb + "PoE schedule"
	case snmpPath:
		return verb + "SNMP"
	case snmpPath + "/users":
		return "Read SNMP users"
	case snmpPath + "/groups":
		return "Read SNMP groups"
	case snmpPath + "/views":
		return "Read SNMP views"
	case snmpPath + "/accesses", snmpPath + "/access":
		return "Read SNMP access"
	}
	switch {
	case strings.HasPrefix(path, "/backup/"):
		return "Download configuration"
	case strings.HasPrefix(path, "/tmp_result/"):
		return "Read cable results"
	case strings.HasPrefix(path, "/static/js/"):
		return "Check firmware bundle"
	case strings.HasPrefix(path, "/api/ports/sfpinfomation/"):
		return "Read transceivers"
	case strings.HasPrefix(path, "/api/igmp/"):
		return verb + "IGMP tables"
	case strings.HasPrefix(path, "/api/mld/"):
		return verb + "MLD tables"
	case strings.HasPrefix(path, snmpPath+"/"):
		return "Read SNMP table"
	default:
		return "Request TRENDnet REST"
	}
}
