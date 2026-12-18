package switchcli

import (
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/switchctl/internal/display"
)

type portAdvisory struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Ports   []string `json:"ports"`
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

func printLivePortWarning(out io.Writer, ports []string) {
	if len(ports) == 0 {
		return
	}
	printPortAdvisory(out, portWarning(ports))
}

func printPortAdvisory(out io.Writer, warning portAdvisory) {
	fmt.Fprintf(out, "Warning: %s Ports: %s\n", warning.Message, display.Value(strings.Join(warning.Ports, ", ")))
}
