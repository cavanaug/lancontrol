package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type managementIPv4Draft struct {
	planner      switches.ManagementIPv4Planner
	writer       switches.ManagementIPv4Writer
	intent       switches.ManagementIPv4Intent
	verification string
}

func managementIPv4ReconnectWarning(before *switches.ManagementIPv4, intent switches.ManagementIPv4Intent) portAdvisory {
	const code = "management_ipv4_reconnect"
	if intent.Mode != nil && *intent.Mode == switches.IPv4DHCP && (before == nil || before.Mode != switches.IPv4DHCP) {
		return portAdvisory{Code: code, Message: "Reconnect at the switch's DHCP-assigned address. Find the lease by the switch's MAC if the address changed."}
	}
	if intent.Address != nil {
		address, _, _ := strings.Cut(*intent.Address, "/")
		if before != nil {
			for _, current := range []*switches.IPv4Network{before.Configured, before.Effective} {
				if current != nil {
					host, _, _ := strings.Cut(current.Address, "/")
					if address == host {
						return portAdvisory{}
					}
				}
			}
		}
		return portAdvisory{Code: code, Message: fmt.Sprintf("Reconnect to the switch at its new management address, %s.", address)}
	}
	return portAdvisory{}
}

func (d *managementIPv4Draft) Change() switches.Change {
	before := d.intent.Expected
	after := d.request().Candidate(*before)
	if before.SameConfiguration(after) {
		return switches.Change{}
	}
	return switches.Change{BeforeManagementIPv4: before, AfterManagementIPv4: &after}
}

func (d *managementIPv4Draft) Check(ctx context.Context) error {
	_, err := d.planner.PlanManagementIPv4(ctx, d.request())
	return err
}

func (d *managementIPv4Draft) Apply(ctx context.Context) (bool, error) {
	if d.writer == nil {
		return false, fmt.Errorf("%w: this profile supports management IPv4 preview only", switches.ErrUnsupported)
	}
	result, err := d.writer.ApplyManagementIPv4(ctx, d.request())
	d.verification = result.Verification
	return result.Changed || errors.Is(err, switches.ErrApplyUncertain), err
}

func (d *managementIPv4Draft) request() switches.ManagementIPv4Intent {
	intent := d.intent
	if intent.Mode != nil && *intent.Mode == switches.IPv4DHCP {
		// Retain static edits in the draft if the operator switches back.
		intent.Address, intent.Gateway = nil, nil
	}
	return intent
}

func (c *console) stageManagementIPv4(ctx context.Context, name string) (*managementIPv4Draft, error) {
	if c.device.ManagementIPv4Read == nil || c.device.ManagementIPv4Plan == nil {
		return nil, c.unsupported("management IPv4 configuration")
	}
	draft, ok := c.plan.(*managementIPv4Draft)
	if !ok {
		if c.pending() {
			return nil, errors.New("finish the pending VLAN or port change before editing management IPv4")
		}
		var before switches.ManagementIPv4
		if err := c.retryExpiredRead(ctx, func() error {
			var err error
			before, err = c.device.ManagementIPv4Read.ManagementIPv4(ctx)
			return err
		}); err != nil {
			return nil, err
		}
		draft = &managementIPv4Draft{planner: c.device.ManagementIPv4Plan, writer: c.device.ManagementIPv4Write,
			intent: switches.ManagementIPv4Intent{Expected: &before}}
	}
	current := draft.intent.Expected
	interfaceName := managementIPv4Interface(current)
	if name != "" && !strings.EqualFold(name, current.Interface) && !strings.EqualFold(name, interfaceName) {
		return nil, fmt.Errorf("%s is not the current management interface (%s)",
			sessionDisplayValue(name), sessionDisplayValue(interfaceName))
	}
	c.plan = draft
	c.stagedTarget = ""
	return draft, nil
}

func (c *console) configureManagementIPv4(ctx context.Context, command string, words []string) (bool, error) {
	if c.configSession == "" {
		return false, nil
	}
	switch {
	case c.device.ManagementIPv4Read != nil && len(words) == 2 &&
		strings.EqualFold(words[0], "interface") && (strings.HasPrefix(strings.ToLower(words[1]), "vlan") ||
		strings.EqualFold(words[1], "management")):
		if _, err := c.stageManagementIPv4(ctx, words[1]); err != nil {
			return true, err
		}
		c.configMode = "config-if"
		return true, nil
	case strings.HasPrefix(command, "ip address "):
		draft, ok := c.plan.(*managementIPv4Draft)
		if !ok || c.configMode != "config-if" {
			return true, errors.New("select the management interface before setting its IPv4 address")
		}
		if len(words) != 3 {
			return true, errors.New("usage: ip address {ADDRESS/PREFIX|dhcp}")
		}
		return true, draft.setAddress(words[2])
	case strings.HasPrefix(command, "ip route ") || strings.HasPrefix(command, "no ip route "):
		remove := strings.EqualFold(words[0], "no")
		if remove {
			words = words[1:]
		}
		if c.configMode != "" || len(words) != 4 || words[2] != "0.0.0.0/0" || !switches.IPv4Host(words[3]) {
			return true, errors.New("use [no] ip route 0.0.0.0/0 GATEWAY in session configuration mode")
		}
		draft, err := c.stageManagementIPv4(ctx, "")
		if err != nil {
			return true, err
		}
		return true, draft.setGateway(words[3], remove)
	case strings.HasPrefix(command, "ip name-server ") || strings.HasPrefix(command, "no ip name-server "):
		remove := strings.EqualFold(words[0], "no")
		if remove {
			words = words[1:]
		}
		if c.configMode != "" {
			return true, errors.New("enter ip name-server in session configuration mode")
		}
		for _, host := range words[2:] {
			if !switches.IPv4Host(host) {
				return true, errors.New("ip name-server requires IPv4 host addresses")
			}
		}
		draft, err := c.stageManagementIPv4(ctx, "")
		if err != nil {
			return true, err
		}
		draft.setNameServers(words[2:], remove)
		return true, nil
	}
	return false, nil
}

func (d *managementIPv4Draft) setAddress(value string) error {
	mode := switches.IPv4Static
	if strings.EqualFold(value, switches.IPv4DHCP) {
		mode = switches.IPv4DHCP
	} else {
		address := switches.ManagementIPv4Intent{Address: &value}
		if err := address.Validate(); err != nil {
			return err
		}
		d.intent.Address = &value
	}
	d.intent.Mode = &mode
	return nil
}

func (d *managementIPv4Draft) setGateway(gateway string, remove bool) error {
	after := d.request().Candidate(*d.intent.Expected)
	if after.Configured == nil {
		return errors.New("select a static management address before editing the default route")
	}
	if remove {
		if after.Configured.Gateway != gateway {
			gateway = after.Configured.Gateway
		} else {
			gateway = ""
		}
	} else if after.Configured.Gateway != "" && after.Configured.Gateway != gateway {
		return errors.New("remove the existing static default route before adding a different gateway")
	}
	d.intent.Gateway = &gateway
	return nil
}

func (d *managementIPv4Draft) setNameServers(hosts []string, remove bool) {
	after := d.request().Candidate(*d.intent.Expected)
	servers := append([]string{}, after.NameServers...)
	if remove {
		servers = slices.DeleteFunc(servers, func(host string) bool { return slices.Contains(hosts, host) })
	} else {
		for _, host := range hosts {
			if !slices.Contains(servers, host) {
				servers = append(servers, host)
			}
		}
	}
	d.intent.NameServers = &servers
}

func showManagementIPv4(out io.Writer, current switches.ManagementIPv4) error {
	table := shellio.NewTable(out, "Management IPv4", "Value")
	table.Column(1, shellio.IPAddress)
	table.Row("Interface", managementIPv4Interface(&current))
	table.Row("Mode", current.Mode)
	for _, setting := range []struct {
		label   string
		network *switches.IPv4Network
	}{{"Configured", current.Configured}, {"Effective", current.Effective}} {
		if setting.network != nil {
			table.Row(setting.label+" address", setting.network.Address)
			if setting.network.Gateway != "" {
				table.Row(setting.label+" gateway", setting.network.Gateway)
			}
		}
	}
	table.Row("DNS enabled", strconv.FormatBool(current.DNSEnabled))
	table.Row("IPv4 name servers", strings.Join(current.NameServers, ", "))
	return table.Flush()
}

func managementIPv4Interface(m *switches.ManagementIPv4) string {
	if m.VLAN != 0 {
		return "Vlan" + strconv.Itoa(m.VLAN)
	}
	return m.Interface
}

func managementIPv4Lines(m *switches.ManagementIPv4) []string {
	lines := []string{"interface " + managementIPv4Interface(m)}
	if m.Mode == switches.IPv4DHCP {
		lines = append(lines, " ip address dhcp")
	} else if m.Configured != nil {
		if m.Configured.Address != "" {
			lines = append(lines, " ip address "+m.Configured.Address)
		}
		if m.Configured.Gateway != "" {
			lines = append(lines, "ip route 0.0.0.0/0 "+m.Configured.Gateway)
		}
	}
	for _, server := range m.NameServers {
		lines = append(lines, "ip name-server "+server)
	}
	return lines
}
