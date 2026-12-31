package trendnetrpc

import (
	"fmt"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type physicalProtection struct {
	media, bpduPassthrough number
	indexWire, mediaWire   string
	mode, speed, duplex    string
	flow, eap, jumbo       string
}

type topologyProtection struct {
	ports    [PortCount]physicalProtection
	lagModes [stockLAGCount]number
	copper   int
}

func checkPhysicalLayout(inventory State) error {
	if inventory.topology == nil {
		return fmt.Errorf("%w: TRENDnet physical protection state could not be verified", ErrConflict)
	}
	for index, port := range inventory.topology.ports[:len(inventory.Interfaces)] {
		wantMedia := number(1)
		if index >= inventory.topology.copper {
			wantMedia = 2
		}
		if port.media != wantMedia {
			return fmt.Errorf("%w: TRENDnet physical layout could not be verified at port %d", ErrConflict, index+1)
		}
	}
	return nil
}

func checkTopologyProtection(inventory State, expectedLive *[]string) error {
	if err := checkPhysicalLayout(inventory); err != nil {
		return err
	}
	var live []string
	for index := 1; index <= len(inventory.Interfaces); index++ {
		port := inventory.Interfaces[index]
		if !port.LinkKnown {
			return fmt.Errorf("%w: TRENDnet port %d link state is unknown", ErrConflict, index)
		}
		if port.LinkUp {
			live = append(live, strconv.Itoa(index))
		}
	}
	if err := switches.CheckExpectedLivePorts(expectedLive, live); err != nil {
		return err
	}
	for _, lag := range inventory.LAGs {
		if inventory.topology.lagModes[lag.ID-1] != 4 || len(lag.Members) != 0 {
			return fmt.Errorf("%w: TRENDnet LAG %d must be confirmed disabled with no configured members", ErrConflict, lag.ID)
		}
	}
	return nil
}

func checkTopologyConfig(expected, current State) error {
	if !sameConfig(expected, current) || *expected.topology != *current.topology {
		return fmt.Errorf("%w: TRENDnet physical interface, VLAN or LAG configuration differs from expected state", ErrConflict)
	}
	return nil
}
