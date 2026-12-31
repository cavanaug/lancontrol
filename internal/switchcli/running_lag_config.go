package switchcli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *configurationView) addLAGMembership(groups []switches.LAG) {
	for _, group := range groups {
		if len(group.Members) == 0 {
			continue
		}
		mode := strings.ToLower(group.Mode)
		number, eosMode := group.ChannelGroup, ""
		switch mode {
		case string(switches.LAGModeStatic):
			if n, err := strconv.Atoi(group.ID); err == nil && strconv.Itoa(n) == group.ID {
				number, eosMode = n, "on"
			}
		case string(switches.LAGModeLACP):
			if group.LACPRole == switches.LACPRoleActive || group.LACPRole == switches.LACPRolePassive {
				eosMode = string(group.LACPRole)
			}
		}
		if number > 0 && number <= 2000 && eosMode != "" &&
			!slices.ContainsFunc(group.Members, func(port string) bool { return !eosNameToken(port) }) {
			for _, port := range group.Members {
				c.addInterfaceCommands(port, fmt.Sprintf("channel-group %d mode %s", number, eosMode))
			}
			continue
		}
		label := ""
		switch mode {
		case string(switches.LAGModeLACP):
			mode = "LACP"
			if eosMode == "" {
				label = "; active/passive role not reported"
			} else {
				mode += " " + eosMode
			}
		case "":
			mode = "mode not reported"
		}
		c.globals = append(c.globals, fmt.Sprintf("! LAG %s (%s): configured members %s%s.",
			sessionDisplayValue(group.ID), sessionDisplayValue(mode),
			sessionDisplayValue(strings.Join(group.Members, ", ")), label))
	}
}
