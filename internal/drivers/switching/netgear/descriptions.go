package netgear

import (
	"net/http"
	"strings"
)

func commandDescription(command, method string) string {
	command, _, _ = strings.Cut(command, "&")
	verb := "Read "
	if method == http.MethodPost {
		verb = "Apply "
	}
	switch command {
	case "home_login":
		if method == http.MethodPost {
			return "Log in"
		}
		return "Probe NETGEAR JSON"
	case "home_loginAuth":
		return "Log in"
	case "home_loginStatus":
		return "Check login"
	case "home_home":
		return "Identify device"
	case "home_logout":
		return "Log out"
	case "home_save":
		return "Save configuration"
	case "file_http_export":
		return "Prepare startup export"
	case "sys_reboot":
		return "Reboot device"
	case "sys_info":
		if method == http.MethodPost {
			return "Apply system name"
		}
		return "Read system info"
	case "sys_cpu_status":
		return "Read CPU and memory"
	case "sys_ip":
		return verb + "management IPv4"
	case "sys_dnsConf":
		return "Read DNS"
	case firmwareStatusCommand:
		return "Read firmware slots"
	case firmwareConfigCommand:
		if method == http.MethodPost {
			return "Select boot image"
		}
		return "Read firmware slot"
	case "time_time":
		if method == http.MethodPost {
			return "Apply NTP mode"
		}
		return "Read clock"
	case ntpServersCommand:
		return verb + "NTP"
	case ntpServersCommand + "Add":
		return "Add NTP server"
	case ntpServersCommand + "Del":
		return "Delete NTP server"
	case "time_dls":
		return verb + "daylight saving"
	case syslogCommand:
		return verb + "syslog"
	case syslogCommand + "Add":
		return "Add syslog collector"
	case syslogCommand + "Del":
		return "Delete syslog collector"
	case httpAccessCommand:
		return verb + "web access"
	case telnetAccessCommand:
		return verb + "Telnet"
	case sshAccessCommand:
		return verb + "SSH access"
	case "port_port":
		if method == http.MethodPost {
			return "Apply port config"
		}
		return "Read port status"
	case "port_portStatistics":
		return "Read port counters"
	case "port_protect":
		return "Read port isolation"
	case "vlan_conf":
		if method == http.MethodPost {
			return "Edit VLAN"
		}
		return "List VLANs"
	case "vlan_status":
		return "List VLANs"
	case "vlan_intf":
		return verb + "port VLANs"
	case "vlan_confAdd":
		return "Create VLAN"
	case "vlan_confDel":
		return "Delete VLAN"
	case "vlan_membership":
		return "Apply VLAN membership"
	case "mac_tbl":
		return "Read MAC table"
	case "lldp_local":
		return "Read local LLDP"
	case "lldp_neighbor":
		return "Read LLDP neighbors"
	case "stp_conf":
		return "Read STP"
	case "stp_cst":
		return "Read common STP"
	case "stp_cstPortStatus":
		return "Read STP ports"
	case "stp_mst":
		return "Read MST instances"
	case igmpGlobalCommand:
		return verb + "IGMP snooping"
	case "mcast_igsTb":
		return "Read IGMP groups"
	case "mcast_igsIntf":
		return "Read IGMP ports"
	case "mcast_igsVlan":
		return "Read IGMP VLANs"
	case "mcast_igsQry":
		return "Read IGMP querier"
	case "mcast_igsRtIntf":
		return "Read multicast routers"
	case "mcast_igsRtVlan":
		return "Read router VLANs"
	case "lag_cfg":
		return "List LAGs"
	case "lag_mbr":
		return "Read LAG members"
	case mirrorCommand:
		return verb + "port mirroring"
	case "loop_protect":
		return verb + "loop detection"
	case cableCommand:
		if method == http.MethodPost {
			return "Start cable test"
		}
		return "Read cable results"
	default:
		return "Request NETGEAR command"
	}
}
