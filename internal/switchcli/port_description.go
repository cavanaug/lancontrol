package switchcli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type portDescriptionDraft struct {
	*settingsDraft
	logical bool
}

func (c *console) logicalDescriptionSelected() bool {
	if c.configMode != "config-if" {
		return false
	}
	if c.plan == nil && c.liveConfig {
		return c.liveLogical
	}
	draft, ok := c.plan.(*portDescriptionDraft)
	return ok && draft.logical
}

func (c *console) configurePortDescription(ctx context.Context, words []string) (bool, error) {
	logical := c.logicalDescriptionSelected()
	clear := logical && len(words) == 2 && strings.EqualFold(words[0], "no") &&
		strings.EqualFold(words[1], "description")
	if !clear && !strings.EqualFold(words[0], "description") {
		return false, nil
	}
	port, selected := strings.CutPrefix(c.stagedTarget, "interface ")
	if c.configMode != "config-if" || !selected || len(words) < 2 {
		return true, errors.New("select an interface and enter description TEXT")
	}
	if !logical && (!c.device.PortDescriptionForce || c.device.Status == nil) {
		return true, c.unsupported("staged port description")
	}
	description := ""
	if !clear {
		description = strings.Join(words[1:], " ")
	}
	if draft, ok := c.plan.(*portDescriptionDraft); ok {
		if draft.request.Interface.Description == nil {
			draft.request.Interface.Description = &description
		} else {
			*draft.request.Interface.Description = description
		}
		return true, nil
	}
	if c.pending() {
		return true, errors.New("finish the pending change before editing the description")
	}
	return true, c.retryExpiredRead(ctx, func() error {
		rows, err := c.device.Status.PortStatus(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Port != port {
				continue
			}
			if row.Description == nil {
				return switches.ErrUnsupported
			}
			c.plan = c.newPortDescriptionDraft(port, *row.Description, description, false)
			return nil
		}
		return fmt.Errorf("%w: port %s", switches.ErrNotFound, port)
	})
}

func (c *console) newLogicalDescriptionDraft(before switches.LogicalDescription) *portDescriptionDraft {
	if len(before.Members) == 0 {
		return c.newPortDescriptionDraft(before.Port, before.Description, before.Description, true)
	}
	intent := &switches.InterfaceIntent{Port: before.Port, ExpectedLAGMembers: before.Members}
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: intent}
	return &portDescriptionDraft{
		logical: true,
		settingsDraft: &settingsDraft{
			mutationDraft: mutationDraft{connection: c.device, request: request},
			lines: func() ([]string, []string) {
				var running, candidate []string
				for _, member := range before.Members {
					port := "interface " + sessionDisplayValue(member.Port)
					old, desired := member.Description, member.Description
					if intent.Description != nil {
						desired = switches.WithLAGMemberDescription(old, *intent.Description)
					}
					running = append(running, port)
					candidate = append(candidate, port)
					if old != "" {
						running = append(running, " description "+sessionDisplayValue(old))
					}
					if desired != "" {
						candidate = append(candidate, " description "+sessionDisplayValue(desired))
					}
				}
				return running, candidate
			},
		},
	}
}

func (c *console) newPortDescriptionDraft(port, before, description string, logical bool) *portDescriptionDraft {
	intent := &switches.InterfaceIntent{Port: port, Description: &description, ExpectedDescription: &before}
	request := switches.Mutation{Resource: "interface", Action: "update", Interface: intent}
	return &portDescriptionDraft{
		logical: logical,
		settingsDraft: candidateSettings(c.device, request, before,
			func(string) string { return description },
			func(value string) []string {
				lines := []string{"interface " + sessionDisplayValue(port)}
				if value != "" {
					lines = append(lines, " description "+sessionDisplayValue(value))
				}
				return lines
			}),
	}
}
