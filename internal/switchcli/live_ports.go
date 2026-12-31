package switchcli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/lancontrol/internal/display"
	"github.com/cavanaug/lancontrol/internal/switches"
)

type portAdvisory struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Ports   []string `json:"ports,omitempty"`
}

func portWarning(ports []string) portAdvisory {
	return portAdvisory{
		Code:    "live_port_change",
		Message: "This change may interrupt traffic on live ports.",
		Ports:   ports,
	}
}

func forcePortAdvisory(port string) portAdvisory {
	return portAdvisory{
		Code:    "management_uplink_override",
		Message: "Force permits a description-only write on the management uplink.",
		Ports:   []string{port},
	}
}

func withPortWarnings(ctx context.Context, force bool, warn func(portAdvisory)) context.Context {
	return switches.WithPortProtection(ctx, switches.PortProtectionOptions{
		Force: force,
		Warn: func(ports []string, forced bool) {
			warning := portAdvisory{
				Code:    "protected_port_change",
				Message: "This change adds tagged VLAN membership on ports reserved by the switch profile.",
				Ports:   ports,
			}
			if forced {
				warning.Code = "protected_port_override"
				warning.Message = "Force permits a change on protected ports that may interrupt management access."
			}
			warn(warning)
		},
	})
}

func printLivePortWarning(out io.Writer, ports []string) {
	if len(ports) == 0 {
		return
	}
	printPortAdvisory(out, portWarning(ports))
}

func printPortAdvisory(out io.Writer, warning portAdvisory) {
	if len(warning.Ports) == 0 {
		fmt.Fprintf(out, "Warning: %s\n", warning.Message)
		return
	}
	fmt.Fprintf(out, "Warning: %s Ports: %s\n", warning.Message, display.Value(strings.Join(warning.Ports, ", ")))
}
