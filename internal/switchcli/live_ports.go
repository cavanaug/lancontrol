package switchcli

import (
	"fmt"
	"io"
	"strings"

	"github.com/cavanaug/switchctl/internal/display"
)

type livePortWarning struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Ports   []string `json:"ports"`
}

func portWarning(ports []string) livePortWarning {
	return livePortWarning{
		Code:    "live_port_change",
		Message: "This change may interrupt traffic on live ports.",
		Ports:   ports,
	}
}

func printLivePortWarning(out io.Writer, ports []string) {
	if len(ports) == 0 {
		return
	}
	warning := portWarning(ports)
	fmt.Fprintf(out, "Warning: %s Ports: %s\n", warning.Message, display.Value(strings.Join(ports, ", ")))
}
