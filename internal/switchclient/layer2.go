package switchclient

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func readService[S, T any](ctx context.Context, service S, read func(S, context.Context) (T, error)) (T, error) {
	if any(service) == nil {
		var zero T
		return zero, switches.MissingCapability("this read operation")
	}
	return read(service, ctx)
}

func (c *Client) LLDPNeighbors(ctx context.Context) ([]switches.Neighbor, error) {
	rows, err := readService(ctx, c.connection.LLDP, switches.LLDPReader.LLDPNeighbors)
	return nonNil(rows), err
}

func (c *Client) LLDPConfig(ctx context.Context) (switches.LLDPConfig, error) {
	return readService(ctx, c.connection.LLDPRead, switches.LLDPConfigReader.LLDPConfig)
}

func (c *Client) LLDPLocal(ctx context.Context) (switches.LLDPLocal, error) {
	return readService(ctx, c.connection.LLDPLocal, switches.LLDPLocalReader.LLDPLocal)
}

func (c *Client) SpanningTree(ctx context.Context) (switches.STPStatus, error) {
	state, err := readService(ctx, c.connection.STP, switches.STPReader.SpanningTree)
	state.Ports = nonNil(state.Ports)
	return state, err
}

func (c *Client) IGMPSnooping(ctx context.Context) (switches.IGMPStatus, error) {
	state, err := readService(ctx, c.connection.IGMP, switches.IGMPReader.IGMPSnooping)
	state.Groups = nonNil(state.Groups)
	return state, err
}

func (c *Client) LoopProtection(ctx context.Context) (switches.LoopStatus, error) {
	return readService(ctx, c.connection.Loop, switches.LoopReader.LoopProtection)
}

func (c *Client) JumboFrames(ctx context.Context) (switches.JumboFrameConfig, error) {
	return readService(ctx, c.connection.JumboFrames, switches.JumboFrameReader.JumboFrames)
}

func (c *Client) MACTable(ctx context.Context) ([]switches.MACEntry, error) {
	rows, err := readService(ctx, c.connection.MAC, switches.MACReader.MACTable)
	return nonNil(rows), err
}

func (c *Client) PortVLANs(ctx context.Context) ([]switches.PortVLAN, error) {
	return readService(ctx, c.connection.PortVLAN, switches.PortVLANReader.PortVLANs)
}

type InterfaceStatus struct {
	Port        string  `json:"port"`
	Admin       string  `json:"admin,omitempty"`
	Enabled     *bool   `json:"enabled,omitempty"`
	LinkUp      *bool   `json:"link_up,omitempty"`
	Speed       string  `json:"speed,omitempty"`
	Negotiated  string  `json:"negotiated,omitempty"`
	FlowControl string  `json:"flow_control,omitempty"`
	ActiveFlow  string  `json:"active_flow_control,omitempty"`
	Description *string `json:"description,omitempty"`
	SFPModule   string  `json:"sfp_module,omitempty"`
}

func (c *Client) InterfaceStatus(ctx context.Context) ([]InterfaceStatus, error) {
	rows, err := readService(ctx, c.connection.Status, switches.StatusReader.PortStatus)
	if err != nil {
		return nil, err
	}
	media := map[switches.SFPModule]string{
		switches.SFPModuleFiber: "fiber",
		switches.SFPModuleRJ45:  "rj45",
		switches.SFPModuleDAC:   "dac",
		switches.SFPModuleEmpty: "empty",
	}
	result := make([]InterfaceStatus, 0, len(rows))
	for _, row := range rows {
		result = append(result, InterfaceStatus{
			Port: row.Port, Admin: row.Admin, Enabled: row.Enabled, LinkUp: row.LinkUp,
			Speed: row.Speed, Negotiated: row.Negotiated, FlowControl: row.FlowControl,
			ActiveFlow: row.ActiveFlow, Description: row.Description, SFPModule: media[row.SFPModule],
		})
	}
	return result, nil
}

func (c *Client) InterfaceCounters(ctx context.Context) ([]switches.PortCounters, error) {
	rows, err := readService(ctx, c.connection.Counters, switches.CounterReader.PortCounters)
	return nonNil(rows), err
}

func (c *Client) InterfaceTrafficCounters(ctx context.Context) ([]switches.PortCounters, error) {
	rows, err := readService(ctx, c.connection.TrafficCounters, switches.CounterReader.PortCounters)
	return nonNil(rows), err
}

func (c *Client) StormControl(ctx context.Context) ([]switches.StormControl, error) {
	rows, err := readService(ctx, c.connection.StormControlRead, switches.StormControlReader.StormControl)
	return nonNil(rows), err
}

func (c *Client) PortQoS(ctx context.Context) ([]switches.PortQoS, error) {
	rows, err := readService(ctx, c.connection.PortQoSRead, switches.PortQoSReader.PortQoS)
	return nonNil(rows), err
}

func (c *Client) RSTPConfig(ctx context.Context) (switches.RSTPConfig, error) {
	return readService(ctx, c.connection.RSTPConfigRead, switches.RSTPReader.RSTPConfig)
}

func (c *Client) BPDUPassthrough(ctx context.Context) ([]switches.BPDUPassthroughPort, error) {
	rows, err := readService(ctx, c.connection.BPDUPassthroughRead, switches.BPDUPassthroughReader.BPDUPassthrough)
	return nonNil(rows), err
}

func (c *Client) RSTPPorts(ctx context.Context) ([]switches.RSTPPortConfig, error) {
	rows, err := readService(ctx, c.connection.RSTPPortRead, switches.RSTPPortReader.RSTPPorts)
	return nonNil(rows), err
}

func (c *Client) LAGConfig(ctx context.Context) (switches.LinkAggregationConfig, error) {
	return readService(ctx, c.connection.LAGConfigRead, switches.LinkAggregationConfigReader.LinkAggregationConfig)
}

func (c *Client) LoopDetection(ctx context.Context) (switches.LoopDetectionConfig, error) {
	return readService(ctx, c.connection.LoopConfigRead, switches.LoopDetectionReader.LoopDetectionConfig)
}

func (c *Client) LoopPorts(ctx context.Context) ([]switches.LoopDetectionPortStatus, error) {
	rows, err := readService(ctx, c.connection.LoopPortsRead, switches.LoopDetectionPortsReader.LoopDetectionPorts)
	return nonNil(rows), err
}

func (c *Client) IGMPConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	return readService(ctx, c.connection.IGMPConfigRead, switches.IGMPConfigReader.IGMPConfig)
}

func (c *Client) IGMPGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	rows, err := readService(ctx, c.connection.IGMPGroupsRead, switches.IGMPGroupsReader.IGMPGroups)
	return nonNil(rows), err
}

func (c *Client) MLDConfig(ctx context.Context) (switches.MulticastSnoopingConfig, error) {
	return readService(ctx, c.connection.MLDConfigRead, switches.MLDConfigReader.MLDConfig)
}

func (c *Client) MLDGroups(ctx context.Context) ([]switches.MulticastGroup, error) {
	rows, err := readService(ctx, c.connection.MLDGroupsRead, switches.MLDGroupsReader.MLDGroups)
	return nonNil(rows), err
}

func (c *Client) IGMPFastLeave(ctx context.Context) ([]switches.MulticastFastLeave, error) {
	rows, err := readService(ctx, c.connection.IGMPFastLeaveRead, switches.IGMPFastLeaveReader.IGMPFastLeave)
	return nonNil(rows), err
}

func (c *Client) MLDFastLeave(ctx context.Context) ([]switches.MulticastFastLeave, error) {
	rows, err := readService(ctx, c.connection.MLDFastLeaveRead, switches.MLDFastLeaveReader.MLDFastLeave)
	return nonNil(rows), err
}

func (c *Client) DHCPConfig(ctx context.Context) (switches.DHCPSnoopingConfig, error) {
	return readService(ctx, c.connection.DHCPConfigRead, switches.DHCPSnoopingConfigReader.DHCPSnoopingConfig)
}

func (c *Client) DHCPBindings(ctx context.Context) ([]switches.DHCPSnoopingBinding, error) {
	rows, err := readService(ctx, c.connection.DHCPBindingsRead, switches.DHCPSnoopingBindingsReader.DHCPSnoopingBindings)
	return nonNil(rows), err
}

func (c *Client) PortMirroring(ctx context.Context) ([]switches.MirrorSession, error) {
	rows, err := readService(ctx, c.connection.MirroringRead, switches.PortMirroringReader.PortMirroring)
	return nonNil(rows), err
}

func (c *Client) PoEPorts(ctx context.Context) ([]switches.PoEPort, error) {
	rows, err := readService(ctx, c.connection.PoERead, switches.PoEReader.PoE)
	return nonNil(rows), err
}

func (c *Client) QoSGlobal(ctx context.Context) (switches.QoSGlobal, error) {
	return readService(ctx, c.connection.QoSGlobalRead, switches.QoSGlobalReader.QoSGlobal)
}

func (c *Client) MSTP(ctx context.Context) (switches.MSTP, error) {
	return readService(ctx, c.connection.MSTPRead, switches.MSTPReader.MSTP)
}

func (c *Client) DAI(ctx context.Context) (switches.DAI, error) {
	return readService(ctx, c.connection.DAIRead, switches.DAIReader.DAI)
}
