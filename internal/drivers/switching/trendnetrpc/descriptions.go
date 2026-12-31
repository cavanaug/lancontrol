package trendnetrpc

func templateDescription(template string) string {
	switch template {
	case "sysSystemInfo":
		return "Read system info"
	case "sysSystemCtrl":
		return "Read system config"
	case "sysCloudCtrl":
		return "Read cloud control"
	case "sysConfig":
		return "Read startup slots"
	case "sysFW":
		return "Read firmware slots"
	case "fwInfoEntry":
		return "Read firmware images"
	case "multiIfMainEntry":
		return "Read VLAN interfaces"
	case "multiIfIpEntry":
		return "Read IPv4 addresses"
	case "multiRouteConfigEntry":
		return "Read IPv4 routes"
	case "dnsGlobal":
		return "Read DNS"
	case "sntpGeneralGroup":
		return "Read NTP"
	case "sntpServerEntry":
		return "List NTP servers"
	case "sntpTzDSTGroup":
		return "Read timezone"
	case "vlanGlobal":
		return "Read VLAN mode"
	case "dot1qVlanStaticEntry":
		return "List VLANs"
	case "dot1qPortVlanEntry":
		return "Read port VLANs"
	case "laPortChannelEntry":
		return "List LAGs"
	case "statisticsChartEntry":
		return "Read port counters"
	case "stpProtocolSetting":
		return "Read STP"
	case "stpPortConfigurationEntry":
		return "Read STP ports"
	case "mstConfiguration":
		return "Read MST region"
	case "mstVlanMstiMappingEntry":
		return "Read MST VLANs"
	case "lldpSystem":
		return "Read LLDP config"
	case "lldpLocalData":
		return "Read local LLDP"
	case "lldpRemEntry":
		return "Read LLDP neighbors"
	case "lldpPortConfigEntry":
		return "Read LLDP ports"
	case "lbdGlobal":
		return "Read loop detection"
	case "lbdCtrlEntry":
		return "Read loop detection ports"
	case "igsSystem":
		return "Read IGMP snooping"
	case "mldSystem":
		return "Read MLD snooping"
	case "igsVlanMcastMacFwdEntry":
		return "Read IGMP groups"
	case "mldVlanMcastMacFwdEntry":
		return "Read MLD groups"
	case "dhcpSnpDbBindingEntry":
		return "Read DHCP bindings"
	case "syslogLogSrv":
		return "Read syslog"
	case "sysCableDiag":
		return "Read cable test state"
	case "cableDiagEntry":
		return "Read cable results"
	case mirrorTemplate:
		return "Read port mirroring"
	default:
		return "Read TRENDnet template"
	}
}

func actionDescription(name string) string {
	switch name {
	case "LBDGlobal_Set":
		return "Apply loop detection"
	case "Port_Set":
		return "Apply port config"
	case "TaggedVLAN_Del":
		return "Delete VLAN"
	case "CreateVlanAndWait":
		return "Reserve VLAN"
	case "TaggedVLAN_Add":
		return "Create VLAN"
	case "TaggedVLAN_Mod":
		return "Edit VLAN"
	case "STPProtocol_Set":
		return "Apply STP"
	case "CheckIPv4":
		return "Check management IPv4"
	case "IpAddrModify":
		return "Apply management IPv4"
	default:
		return "Run TRENDnet action"
	}
}
