package grandstream

func commandDescription(command string, body any) string {
	switch command {
	case "get_product_name":
		return "Probe Grandstream"
	case "get_nonce":
		return "Read login challenge"
	case "login":
		return "Log in"
	case "logout":
		return "Log out"
	case "get_sysinfo":
		return "Read system info"
	case "set_sysinfo":
		return "Apply system name"
	case "get_port_basic":
		return "Read port layout"
	case "get_port":
		return "Read port status"
	case "set_port":
		return "Apply port config"
	case "sfp_port_mod_info":
		return "Read transceivers"
	case "get_mib_state":
		return "Read port counters"
	case "get_vlan_state":
		return "Read VLAN mode"
	case "enable_vlan":
		return "Apply VLAN mode"
	case "get_8021q_vlan":
		return "List VLANs"
	case "add_8021q_vlan":
		return "Create VLAN"
	case "edit_8021q_vlan":
		return "Edit VLAN"
	case "del_8021q_vlan":
		return "Delete VLAN"
	case "get_8021q_pvid":
		return "Read PVIDs"
	case "edit_8021q_pvid":
		return "Apply PVIDs"
	case "get_admin_vlan":
		return "Read management VLAN"
	case "get_ip":
		return "Read management IPv4"
	case "set_ip":
		return "Apply management IPv4"
	case "get_lag_list":
		return "List LAGs"
	case "edit_lag_list":
		return "Apply LAG"
	case "reset_lag_list":
		return "Delete LAG"
	case "stp_global":
		return "Read STP"
	case "stp_port":
		return "Read STP ports"
	case "get_lldp_config":
		return "Read LLDP config"
	case "get_lldp_nei_info":
		return "Read LLDP neighbors"
	case "get_loop_info":
		return "Read loop detection"
	case "set_port_loop":
		return "Apply loop detection"
	case "get_mirror_info":
		return "Read port mirroring"
	case "edit_mirror_list":
		return "Apply port mirroring"
	case "reset_mirror_list":
		return "Delete mirror session"
	case "get_snooping_info":
		return "Read IGMP snooping"
	case "get_l2mc_entry":
		return "Read multicast groups"
	case "get_dhcp_snoop_state":
		return "Read DHCP snooping"
	case "get_dhcp_snoop_list":
		return "Read DHCP trust"
	case "get_storm_ctrl_info":
		return "Read storm control"
	case "get_qos_info":
		return "Read QoS"
	case "poe_get_portlist":
		return "Read PoE ports"
	case "poe_edit_portlist":
		return "Apply PoE ports"
	case "get_jumbo_cfg":
		return "Read jumbo frames"
	case "snmp_global":
		return "Read SNMP"
	case "snmp_notify_edit":
		return "Read SNMP traps"
	case "cable_diag_test":
		return "Start cable test"
	case "get_cable_diag_result":
		return "Read cable results"
	case "get_cfgfile":
		return "Download configuration"
	case "save_configure":
		return "Save configuration"
	case "flah_addr_ready":
		return "Check flash readiness"
	case "fwupgrade_request":
		return "Prepare firmware upload"
	case "fwupgrade_verify":
		return "Verify firmware"
	case "fwupgrade_install":
		if payload, ok := body.(map[string]int); ok && payload["reqFlag"] == 0 {
			return "Cancel firmware install"
		}
		return "Install firmware"
	case "reboot":
		return "Reboot device"
	default:
		return "Request Grandstream API"
	}
}
