package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/switchctl/internal/switches"
)

func (c *console) pending() bool {
	return c.plan != nil && c.plan.Change() != (switches.Change{})
}

func (c *console) canConfigure() bool { return c.device.VLANEdit != nil || c.device.PortEdit != nil }

func (c *console) clearPlan() {
	c.plan = nil
	c.configMode = ""
}

func (c *console) configure(ctx context.Context, command string, words []string) (bool, error) {
	switch command {
	case "configure terminal":
		if !c.canConfigure() {
			return true, c.unsupported(command)
		}
		c.configuring = true
		return true, nil
	case "end":
		c.configuring = false
		return true, nil
	case "abort":
		c.clearPlan()
		c.configuring = false
		fmt.Fprintln(c.out, "Pending changes discarded.")
		return true, nil
	case "show pending":
		if c.pending() {
			fmt.Fprintln(c.out, formatChange(c.plan.Change()))
		} else {
			fmt.Fprintln(c.out, "No pending changes.")
		}
		return true, nil
	case "commit --dry-run", "commit check", "commit":
		if !c.canConfigure() {
			return true, c.unsupported(command)
		}
		return true, c.commit(ctx, command != "commit")
	}
	if !c.configuring {
		return false, nil
	}
	switch {
	case len(words) == 2 && strings.EqualFold(words[0], "vlan"):
		return true, c.selectTarget(ctx, "vlan", words[1])
	case len(words) == 3 && strings.HasPrefix(command, "no vlan "):
		return true, c.selectTarget(ctx, "no vlan", words[2])
	case len(words) == 3 && strings.HasPrefix(command, "interface port "):
		return true, c.selectTarget(ctx, "interface", words[2])
	}
	if c.plan == nil {
		return false, nil
	}
	switch {
	case c.configMode == "config-vlan" && len(words) >= 2 && strings.EqualFold(words[0], "name"):
		return true, c.plan.(switches.VLANPlan).SetName(strings.Join(words[1:], " "))
	case c.configMode == "config-vlan" && len(words) >= 3 && (strings.HasPrefix(command, "tagged ports ") || strings.HasPrefix(command, "untagged ports ")):
		ports, err := parseMembers(strings.Join(words[2:], " "))
		if err != nil {
			return true, err
		}
		return true, c.plan.(switches.VLANPlan).SetMembers(strings.EqualFold(words[0], "tagged"), ports)
	case c.configMode == "config-if" && len(words) == 3 && strings.HasPrefix(command, "switchport pvid "):
		vid, err := strconv.Atoi(words[2])
		if err != nil {
			return true, errors.New("expected a numeric PVID")
		}
		return true, c.plan.(switches.PortPlan).SetPVID(vid)
	case c.configMode == "config-if" && len(words) == 3 && strings.HasPrefix(command, "switchport accept-frame "):
		return true, c.plan.(switches.PortPlan).SetAdmission(words[2])
	default:
		return false, nil
	}
}

func (c *console) selectTarget(ctx context.Context, kind, number string) error {
	if c.pending() {
		return errors.New("finish the pending VLAN or port change before selecting another target")
	}
	var plan switches.Plan
	var err error
	mode := "config-vlan"
	if kind == "interface" {
		if c.device.PortEdit == nil {
			return c.unsupported("interface port configuration")
		}
		if editor, ok := c.device.PortEdit.(switches.PortLabelEditor); ok {
			plan, err = editor.StagePortLabel(ctx, number)
		} else {
			id, err := strconv.Atoi(number)
			if err != nil {
				return errors.New("expected a numeric physical port")
			}
			p, err := c.device.PortEdit.StagePort(ctx, id)
			if err != nil {
				return err
			}
			plan = p
		}
		mode = "config-if"
	} else {
		if c.device.VLANEdit == nil {
			return c.unsupported("VLAN configuration")
		}
		id, parseErr := strconv.Atoi(number)
		if parseErr != nil {
			return errors.New("expected a numeric VLAN ID")
		}
		plan, err = c.device.VLANEdit.StageVLAN(ctx, id, kind == "no vlan")
		if kind == "no vlan" {
			mode = "config"
		}
	}
	if err != nil {
		return err
	}
	c.plan = plan
	c.configMode = mode
	return nil
}

func (c *console) commit(ctx context.Context, checkOnly bool) error {
	if c.configuring {
		return errors.New("enter end before commit")
	}
	if !c.pending() {
		c.clearPlan()
		fmt.Fprintln(c.out, "No pending changes.")
		return nil
	}
	if checkOnly {
		fmt.Fprintln(c.out, formatChange(c.plan.Change()))
		if err := c.plan.Check(ctx); err != nil {
			return err
		}
		fmt.Fprintln(c.out, "Commit check passed.")
		return nil
	}
	attempted, err := c.plan.Apply(ctx)
	if attempted {
		c.clearPlan()
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Committed and verified running configuration.")
	return nil
}

func parseMembers(text string) ([]string, error) {
	if strings.EqualFold(text, "none") || text == "-" {
		return nil, nil
	}
	var ports []string
	for field := range strings.SplitSeq(text, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			return nil, errors.New("empty port in membership list")
		}
		if len(ports) >= 4096 {
			return nil, errors.New("port list is too large")
		}
		if left, right, rangeFound := strings.Cut(field, "-"); rangeFound {
			first, firstErr := strconv.Atoi(strings.TrimSpace(left))
			last, lastErr := strconv.Atoi(strings.TrimSpace(right))
			if firstErr != nil || lastErr != nil || first < 1 || first > last || last > 4096 ||
				last-first+1 > 4096-len(ports) {
				return nil, errors.New("invalid physical port range")
			}
			for port := first; port <= last; port++ {
				ports = append(ports, strconv.Itoa(port))
			}
		} else {
			ports = append(ports, field)
		}
	}
	return ports, nil
}

func formatChange(delta switches.Change) string {
	if delta.BeforePort != nil && delta.AfterPort != nil {
		before, after := delta.BeforePort, delta.AfterPort
		return fmt.Sprintf("Port %s: PVID %d -> %d, accepted frames %q -> %q",
			after.Port, before.PVID, after.PVID, before.Admission, after.Admission)
	}
	before, after := delta.BeforeVLAN, delta.AfterVLAN
	describe := func(vlan *switches.VLAN) string {
		return fmt.Sprintf("name %q, tagged [%s], untagged [%s]", vlan.Name,
			strings.Join(vlan.Tagged, ","), strings.Join(vlan.Untagged, ","))
	}
	switch {
	case before == nil && after != nil:
		return fmt.Sprintf("Create VLAN %d: %s", after.ID, describe(after))
	case before != nil && after == nil:
		return fmt.Sprintf("Delete VLAN %d: %s", before.ID, describe(before))
	case before != nil && after != nil:
		return fmt.Sprintf("VLAN %d:\n- %s\n+ %s", after.ID, describe(before), describe(after))
	default:
		return "No pending changes."
	}
}
