package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	snmpGroupUsage = "snmp-server group NAME v3 priv read VIEW"
	snmpUserUsage  = "snmp-server user USER GROUP v3 auth sha env:AUTH_ENV priv aes env:PRIV_ENV"
)

type snmpDraft struct {
	writer switches.SNMPWriter
	intent switches.SNMPProvisionIntent
}

func (d *snmpDraft) Check(ctx context.Context) error {
	if err := d.intent.Validate(); err != nil {
		return err
	}
	_, err := d.writer.ProvisionSNMP(ctx, d.intent, false)
	return err
}

func (d *snmpDraft) Apply(ctx context.Context) (bool, error) {
	if err := d.intent.Validate(); err != nil {
		return false, err
	}
	result, err := d.writer.ProvisionSNMP(ctx, d.intent, true)
	return result.Changed || errors.Is(err, switches.ErrApplyUncertain), err
}

func (d *snmpDraft) Change() switches.Change {
	i := d.intent
	before := []string{}
	after := []string{
		"snmp-server group " + sessionDisplayValue(i.Group) + " v3 priv read " + sessionDisplayValue(i.ReadView),
	}
	if i.User != "" {
		after = append(after, "snmp-server user "+sessionDisplayValue(i.User)+" "+sessionDisplayValue(i.Group)+
			" v3 auth sha <redacted> priv aes <redacted>")
		if !i.Expected.Enabled {
			before = append(before, "! native SNMP agent disabled")
			after = append(after, "! native SNMP agent enabled after access verification")
		}
	}
	return switches.Change{BeforeSettings: &before, AfterSettings: &after}
}

func (c *console) configureSNMP(ctx context.Context, words []string) (bool, error) {
	if len(words) < 2 || !strings.EqualFold(words[0], "snmp-server") {
		return false, nil
	}
	command := strings.ToLower(words[1])
	if command != "group" && command != "user" {
		return false, nil
	}
	if c.device.SNMPRead == nil || c.device.SNMPWrite == nil {
		return true, c.unsupported("SNMPv3 provisioning")
	}
	if c.configSession == "" || c.configMode != "" {
		return true, errors.New("use global configuration mode in a configure session for SNMPv3 provisioning")
	}
	draft, _ := c.plan.(*snmpDraft)
	if command == "group" {
		if len(words) != 7 || !strings.EqualFold(strings.Join(words[3:6], " "), "v3 priv read") {
			return true, errors.New("use " + snmpGroupUsage)
		}
		group := switches.SNMPProvisionIntent{Group: words[2], ReadView: words[6]}
		if err := group.ValidateGroup(); err != nil {
			return true, err
		}
		if draft != nil {
			if draft.intent.Group != group.Group {
				return true, errors.New("abort the current draft before staging a different SNMP group")
			}
			draft.intent.ReadView = group.ReadView
			return true, nil
		}
		if c.pending() {
			return true, errors.New("finish the pending change before provisioning SNMP")
		}
		return true, c.retryExpiredRead(ctx, func() error {
			before, err := c.device.SNMPRead.SNMPConfig(ctx)
			if err != nil {
				return err
			}
			group.Expected = &before
			c.plan = &snmpDraft{writer: c.device.SNMPWrite, intent: group}
			c.stagedTarget = ""
			return nil
		})
	}

	if len(words) != 11 || !strings.EqualFold(strings.Join(words[4:7], " "), "v3 auth sha") ||
		!strings.EqualFold(strings.Join(words[8:10], " "), "priv aes") {
		return true, errors.New("use " + snmpUserUsage)
	}
	auth, authOK := strings.CutPrefix(words[7], "env:")
	privacy, privacyOK := strings.CutPrefix(words[10], "env:")
	if !authOK || !privacyOK {
		return true, errors.New("use " + snmpUserUsage)
	}
	if draft == nil || draft.intent.Group != words[3] {
		return true, errors.New("stage the matching SNMP group before its user")
	}
	intent := draft.intent
	intent.User, intent.AuthEnv, intent.PrivacyEnv = words[2], auth, privacy
	if err := intent.Validate(); err != nil {
		return true, err
	}
	draft.intent = intent
	return true, nil
}

func snmpHistoryAllowed(line string) bool {
	words := strings.Fields(strings.ToLower(line))
	if len(words) > 0 && words[0] == "no" {
		words = words[1:]
	}
	return len(words) < 2 || words[0] != "snmp-server" || words[1] != "user"
}

func showSNMPConfig(out io.Writer, config switches.SNMPConfig) error {
	table := shellio.NewTable(out, "SNMP", "Value")
	table.Row("Enabled", strconv.FormatBool(config.Enabled))
	table.Row("Engine ID", config.EngineID)
	table.Row("Communities", strconv.Itoa(config.CommunityCount))
	table.Row("Notification targets", strconv.Itoa(config.NotificationTargets))
	for _, u := range config.Users {
		table.Row("User "+u.Name, fmt.Sprintf("%s, auth %s, privacy %s, engine %s",
			u.Privilege, u.Authentication, u.Privacy, u.EngineID))
	}
	for _, g := range config.Groups {
		table.Row("Group "+g.Name, g.Version+" security name "+g.User)
	}
	for _, a := range config.Access {
		table.Row("Access "+a.Group, fmt.Sprintf("%s %s, read %q, write %q, notify %q",
			a.Version, a.Privilege, a.ReadView, a.WriteView, a.NotifyView))
	}
	for _, v := range config.Views {
		table.Row("View "+v.Name, fmt.Sprintf("%s %s (mask %q)", v.Type, v.Subtree, v.Mask))
	}
	return table.Flush()
}
