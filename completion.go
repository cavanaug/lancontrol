package main

import (
	"slices"
	"strings"
	"unicode"
)

type consoleCompleter func([]rune, int) ([][]rune, int)

func (complete consoleCompleter) Do(line []rune, cursor int) ([][]rune, int) {
	return complete(line, cursor)
}

func (c *console) complete(line []rune, cursor int) ([][]rune, int) {
	// Readline inserts a suffix at the cursor. Leave an existing word intact
	// when the cursor is inside it, and don't add a second separator.
	if cursor < len(line) && !unicode.IsSpace(line[cursor]) {
		return nil, 0
	}
	start := cursor
	for start > 0 && !unicode.IsSpace(line[start-1]) {
		start--
	}
	words := strings.Fields(strings.ToLower(string(line[:start])))
	prefix := strings.ToLower(string(line[start:cursor]))
	seen := make(map[string]bool)
	var candidates []string
	for _, command := range c.completionCommands() {
		fields := strings.Fields(command)
		if len(fields) <= len(words) || !slices.Equal(fields[:len(words)], words) {
			continue
		}
		word := fields[len(words)]
		if word == strings.ToLower(word) && !strings.HasPrefix(word, "[") &&
			strings.HasPrefix(word, prefix) && !seen[word] {
			seen[word] = true
			candidates = append(candidates, word)
		}
	}
	if len(candidates) == 0 {
		return nil, 0
	}
	slices.Sort(candidates)
	matches := make([][]rune, 0, len(candidates))
	for _, word := range candidates {
		match := word[len(prefix):]
		if len(candidates) == 1 && cursor == len(line) {
			match += " "
		}
		matches = append(matches, []rune(match))
	}
	return matches, cursor - start
}

func (c *console) completionCommands() []string {
	commands := []string{"?", "help", "exit", "quit"}
	if c.device == nil {
		return append(commands, "connect --help", "connect -h")
	}

	commands = append(commands, "disconnect", "show capabilities", "show session-config diffs")
	for _, entry := range c.liveCommands() {
		if entry.run != nil {
			commands = append(commands, entry.name)
			if entry.name == "show front-panel" {
				commands = append(commands, "show front-panel uplink PORT")
			}
			if entry.alias != "" {
				commands = append(commands, entry.alias)
			}
		}
	}
	if c.device.Backup != nil {
		commands = append(commands, "export config")
	}
	return append(commands, c.configurationCommands()...)
}

func (c *console) configurationCommands() []string {
	if !c.canConfigure() {
		return nil
	}
	commands := []string{"abort"}
	legacyCommitMode := !c.configuring && c.configSession == ""
	sessionCommitMode := c.configuring && c.configSession != ""
	if legacyCommitMode || sessionCommitMode {
		commands = append(commands, "commit --dry-run")
		if _, management := c.plan.(*managementIPv4Draft); !management &&
			(c.device.VLANEdit != nil || c.device.PortEdit != nil) {
			commands = append(commands, "commit")
		}
	}
	if !c.configuring {
		return append(commands, "configure session [NAME]")
	}

	commands = append(commands, "end")
	if c.device.VLANEdit != nil {
		commands = append(commands, "vlan ID", "no vlan ID")
	}
	if c.device.PortEdit != nil {
		commands = append(commands, "interface PORT")
	}
	if c.configSession != "" && c.device.ManagementIPv4Plan != nil && c.configMode == "" {
		commands = append(commands, "interface MANAGEMENT_INTERFACE", "ip route 0.0.0.0/0 GATEWAY",
			"no ip route 0.0.0.0/0 GATEWAY", "ip name-server ADDRESS", "no ip name-server ADDRESS")
	}
	switch c.configMode {
	case "config-vlan":
		commands = append(commands, "name NAME", "tagged ports none", "tagged ports LIST",
			"untagged ports none", "untagged ports LIST")
	case "config-if":
		if _, management := c.plan.(*managementIPv4Draft); management {
			commands = append(commands, "ip address dhcp", "ip address ADDRESS/PREFIX")
		} else {
			commands = append(commands, "switchport pvid ID", "switchport accept-frame all",
				"switchport accept-frame tagged-only", "switchport accept-frame untagged-only")
		}
	}
	return commands
}
