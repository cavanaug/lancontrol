package switchcli

import "github.com/cavanaug/lancontrol/internal/switches"

func (c *configurationView) addInterfaceCommands(port string, lines ...string) {
	if port == "" || len(lines) == 0 {
		return
	}
	if c.ports == nil {
		c.ports = make(map[string]switches.Interface)
	}
	if _, ok := c.ports[port]; !ok {
		c.ports[port] = switches.Interface{Port: port}
	}
	if c.interfaceCommands == nil {
		c.interfaceCommands = make(map[string][]string)
	}
	c.interfaceCommands[port] = append(c.interfaceCommands[port], lines...)
}
