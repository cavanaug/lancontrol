package switchcli

import (
	"fmt"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func runningPoEConfigSource(s switches.Services) runningConfigRead {
	// Some profiles report PoE configuration but cannot apply it.
	if s.PoEWrite == nil {
		return nil
	}
	return runningConfigSource("PoE configuration", s.PoERead, switches.PoEReader.PoE, func(view *configurationView, rows []switches.PoEPort) {
		for _, row := range rows {
			cfg := row.PoEConfig
			if !eosNameToken(cfg.Port) {
				continue
			}
			view.addInterfaceCommands(cfg.Port, snoopingToggle("poe disabled", !cfg.Enabled))
			if cfg.PowerLimitMode == "manual" && cfg.PowerLimitWatts > 0 {
				view.addInterfaceCommands(cfg.Port, fmt.Sprintf("poe limit %d watts", cfg.PowerLimitWatts))
			}
		}
	})
}
