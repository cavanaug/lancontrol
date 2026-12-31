package switchcli

import (
	"fmt"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func runningQoSConfigSource(s switches.Services) runningConfigRead {
	if s.PortQoSWrite == nil {
		return nil
	}
	return runningConfigSource("port QoS configuration", s.PortQoSRead, switches.PortQoSReader.PortQoS,
		func(view *configurationView, rows []switches.PortQoS) {
			for _, row := range rows {
				if !eosNameToken(row.Port) {
					continue
				}
				priority := switches.PortQoSIntent{Port: row.Port, COS: &row.COS}
				if priority.Validate() == nil {
					view.addInterfaceCommands(row.Port, fmt.Sprintf("qos cos %d", row.COS))
				}
				// Native enabled trust inherits the device's global mode.
				if !row.Trust {
					view.addInterfaceCommands(row.Port, "no qos trust")
				}
			}
		})
}
