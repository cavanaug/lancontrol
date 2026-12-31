package switchcli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const accessVLANCommand = "switchport access vlan"

func isAccessVLANCommand(words []string) bool {
	return len(words) >= 2 && strings.EqualFold(words[0], "switchport") && strings.EqualFold(words[1], "access")
}

func parseAccessVLANCommand(port string, words []string) (switches.Mutation, error) {
	if len(words) == 4 && strings.EqualFold(words[2], "vlan") {
		if vlan, err := strconv.Atoi(words[3]); err == nil {
			request := switches.Mutation{
				Resource: "access_vlan", Action: "update",
				AccessVLAN: &switches.AccessVLAN{Port: port, VLAN: vlan},
			}
			if err := switchclient.ValidateMutation(request); err == nil {
				return request, nil
			}
		}
	}
	return switches.Mutation{}, fmt.Errorf("%w: use %s VLAN (1–4094)", switches.ErrInvalidRequest, accessVLANCommand)
}

type accessVLANDraft struct {
	service changeset.Service[switches.Mutation]
	op      changeset.Operation[switches.Mutation]
	preview changeset.Preview
	before  switches.AccessVLAN
}

func (c *console) stageAccessVLAN(ctx context.Context, request switches.Mutation) error {
	if c.device.WriteCapabilityError != nil {
		return c.device.WriteCapabilityError
	}
	if c.device.AccessVLANChangeSet == nil {
		return c.unsupported(accessVLANCommand)
	}
	if c.pending() {
		return errors.New("finish the pending change before editing the access VLAN")
	}
	draft := &accessVLANDraft{
		service: c.device.AccessVLANChangeSet,
		op:      changeset.Operation[switches.Mutation]{Step: 1, Mutation: request},
	}
	return c.retryExpiredRead(ctx, func() error {
		preview, before, err := draft.preflight(ctx)
		if err != nil {
			return err
		}
		if before != *request.AccessVLAN {
			draft.preview, draft.before = preview, before
			c.plan = draft
			for _, warning := range preview.Steps[0].Warnings {
				fmt.Fprintf(c.out, "Warning: %s\n", warning)
			}
		}
		return nil
	})
}

func (d *accessVLANDraft) preflight(ctx context.Context) (changeset.Preview, switches.AccessVLAN, error) {
	preview, err := d.service.PreviewChangeSet(ctx, []changeset.Operation[switches.Mutation]{d.op})
	if err != nil {
		return changeset.Preview{}, switches.AccessVLAN{}, err
	}
	if preview.Baseline == nil || len(preview.Steps) != 1 || preview.Steps[0].Step != d.op.Step {
		return changeset.Preview{}, switches.AccessVLAN{}, errors.New("driver did not preview the access VLAN")
	}
	step, want := preview.Steps[0], *d.op.Mutation.AccessVLAN
	before, beforeOK := step.Before.(switches.AccessVLAN)
	after, afterOK := step.After.(switches.AccessVLAN)
	if !beforeOK || !afterOK || before.Port != want.Port || before.VLAN < 1 || after != want ||
		(before == after && step.Status != "unchanged") || (before != after && step.Status != "planned") {
		return changeset.Preview{}, switches.AccessVLAN{}, errors.New("driver returned an inconsistent access VLAN preview")
	}
	return preview, before, nil
}

func (d *accessVLANDraft) Change() switches.Change {
	port := "interface " + sessionDisplayValue(d.before.Port)
	before := []string{port, " " + accessVLANLine(d.before.VLAN)}
	after := []string{port, " " + accessVLANLine(d.op.Mutation.AccessVLAN.VLAN)}
	return switches.Change{BeforeSettings: &before, AfterSettings: &after}
}

func (d *accessVLANDraft) Check(ctx context.Context) error {
	_, before, err := d.preflight(ctx)
	if err == nil && before != d.before {
		return fmt.Errorf("%w: access VLAN changed; abort and restage", switches.ErrConflict)
	}
	return err
}

func (d *accessVLANDraft) Apply(ctx context.Context) (bool, error) {
	result, err := d.service.CommitChangeSet(ctx, []changeset.Operation[switches.Mutation]{d.op}, &d.preview)
	if err != nil {
		return result.Attempted || errors.Is(err, switches.ErrApplyUncertain), err
	}
	if result.Attempted && verifiedConfigCopy(d.preview.Steps, result.Steps) {
		return true, nil
	}
	return true, fmt.Errorf("%w: driver did not verify the requested access VLAN", switches.ErrApplyUncertain)
}

func accessVLANLine(vlan int) string {
	return fmt.Sprintf("%s %d", accessVLANCommand, vlan)
}

func (c *configurationView) addAccessVLANs(rows []switches.AccessVLAN) {
	for _, row := range rows {
		if eosNameToken(row.Port) && row.VLAN > 0 && row.VLAN <= 4094 {
			c.addInterfaceCommands(row.Port, accessVLANLine(row.VLAN))
		}
	}
}
