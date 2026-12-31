package switchcli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switches"
)

func (c *console) pending() bool {
	if draft, ok := c.plan.(*managementIPv4Draft); ok {
		return draft.intent.Mode != nil || draft.intent.Gateway != nil || draft.intent.NameServers != nil
	}
	return c.plan != nil && c.plan.Change() != (switches.Change{})
}

func (c *console) canConfigure() bool {
	return c.device.ManagementIPv4Plan != nil || c.canWrite()
}

func (c *console) canWrite() bool {
	s := c.device.Services
	return s.VLANEdit != nil || s.PortEdit != nil || s.LLDPWrite != nil || s.RSTPConfigWrite != nil ||
		s.SystemSettingsWrite != nil || s.ManagementWebWrite != nil || s.LogicalDescEdit != nil || s.SNMPWrite != nil || s.SyslogWrite != nil || s.NTPWrite != nil ||
		s.RSTPPortWrite != nil || s.BPDUPassthroughWrite != nil || s.LoopConfigWrite != nil || s.LAGConfigWrite != nil || s.LACPWrite != nil ||
		s.LACPPortWrite != nil || s.StormControlWrite != nil || s.IGMPConfigWrite != nil || s.MLDConfigWrite != nil ||
		s.IGMPFastLeaveWrite != nil || s.MLDFastLeaveWrite != nil ||
		s.DHCPConfigWrite != nil || s.MirroringWrite != nil || s.PoEWrite != nil || s.PortQoSWrite != nil ||
		s.QoSGlobalWrite != nil || s.MSTPRegionWrite != nil || s.MSTPInstanceWrite != nil || s.DAIWrite != nil ||
		s.FirmwareBootWrite != nil || s.ConfigBootWrite != nil
}

func (c *console) clearPlan() {
	c.plan = nil
	c.liveLogical = false
	c.configMode = ""
	c.stagedTarget = ""
}

func (c *console) closeConfigSession() {
	c.clearPlan()
	c.configuring = false
	c.liveConfig = false
	c.configSession = ""
}

func (c *console) exitConfiguration() {
	if c.liveConfig {
		if c.configMode != "" {
			c.clearPlan()
		} else {
			c.closeConfigSession()
		}
		return
	}
	if c.configSession != "" && c.configMode != "" {
		c.configMode = ""
		return
	}
	if c.logicalDescriptionSelected() {
		c.configMode = ""
	}
	c.configuring = false
}

func isConfigureSession(words []string) bool {
	return len(words) >= 2 && strings.EqualFold(words[0], "configure") &&
		strings.EqualFold(words[1], "session")
}

func (c *console) beginConfigSession(words []string) error {
	if !c.canConfigure() {
		return c.unsupported("configure session")
	}
	if len(words) > 3 {
		return errors.New("usage: configure session [NAME]")
	}
	if c.liveConfig {
		return errors.New("enter end before opening a configuration session")
	}
	name := "lanctl"
	if len(words) == 3 {
		name = words[2]
	}
	if c.configSession != "" && c.configSession != name {
		return fmt.Errorf("configuration session %s is already open; commit or abort it first", sessionDisplayValue(c.configSession))
	}
	if c.configSession == "" && c.pending() {
		return errors.New("commit or abort the existing draft before opening a configuration session")
	}
	if c.configSession == "" {
		c.clearPlan()
	}
	c.configSession = name
	c.configuring = true
	c.configMode = ""
	return nil
}

func (c *console) configure(ctx context.Context, command string, words []string) (bool, error) {
	if isConfigureSession(words) {
		return true, c.beginConfigSession(words)
	}
	switch command {
	case "configure terminal":
		if !c.canWrite() {
			return true, c.unsupported(command)
		}
		if c.configSession != "" {
			return true, errors.New("resume the existing configuration session with configure session")
		}
		if c.pending() {
			return true, errors.New("commit or abort the existing draft before entering configure terminal")
		}
		c.clearPlan()
		c.liveConfig = true
		c.configuring = true
		return true, nil
	case "exit":
		if c.configuring {
			c.exitConfiguration()
			return true, nil
		}
	case "end":
		if c.liveConfig {
			c.closeConfigSession()
			return true, nil
		}
		c.configuring = false
		if c.configSession != "" || c.logicalDescriptionSelected() {
			c.configMode = ""
		}
		return true, nil
	case "abort":
		if c.liveConfig {
			return true, errors.New("abort is only available in a configuration session; configure terminal changes take effect immediately")
		}
		c.closeConfigSession()
		fmt.Fprintln(c.out, "Pending changes discarded.")
		return true, nil
	case "show pending", "show session-config diffs":
		c.showDraft(command == "show session-config diffs")
		return true, nil
	case "commit --dry-run", "commit check", "commit", "commit --force", "commit --dry-run --force", "commit --force --dry-run":
		if c.liveConfig {
			return true, errors.New("commit is only used for staged changes; configure terminal changes take effect immediately")
		}
		if !c.canConfigure() {
			return true, c.unsupported(command)
		}
		checkOnly := command == "commit check" || strings.Contains(command, " --dry-run")
		return true, c.commit(ctx, checkOnly, strings.Contains(command, " --force"))
	}
	if !c.configuring {
		return false, nil
	}
	if c.liveConfig {
		return c.configureRunning(ctx, command, words)
	}
	return c.configureEdit(ctx, command, words)
}

func (c *console) configureEdit(ctx context.Context, command string, words []string) (bool, error) {
	if command == "shutdown" || command == "no shutdown" {
		return true, c.configureInterfaceAdmin(ctx, words)
	}
	if isAccessVLANCommand(words) {
		port, selected := strings.CutPrefix(c.stagedTarget, "interface ")
		if c.configMode != "config-if" || !selected {
			return true, errors.New("select an interface to edit its access VLAN")
		}
		request, err := parseAccessVLANCommand(port, words)
		if err != nil {
			return true, err
		}
		return true, c.stageAccessVLAN(ctx, request)
	}
	if c.logicalDescriptionSelected() {
		if strings.EqualFold(words[0], "show") {
			return false, nil
		}
		if handled, err := c.configurePortDescription(ctx, words); handled {
			return true, err
		}
		return true, errors.New("use description TEXT or no description on a logical interface; enter exit to select another target")
	}
	if handled, err := c.configureManagementIPv4(ctx, command, words); handled {
		return true, err
	}
	if handled, err := c.configureManagementWeb(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configureSystem(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configureSyslog(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configureNTP(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configureSNMP(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configureLLDP(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configureAdvanced(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configureTopology(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configureSnooping(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configurePhysical(ctx, words); handled {
		return true, err
	}
	if kind, label := configurationTarget(command, words); kind != "" {
		return true, c.selectTarget(ctx, kind, label)
	}
	if c.plan == nil {
		return false, nil
	}
	if handled, err := c.configurePortPolicy(ctx, words); handled {
		return true, err
	}
	if handled, err := c.configurePortDescription(ctx, words); handled {
		return true, err
	}
	_, policy := c.plan.(*portPolicyDraft)
	_, settings := c.plan.(*settingsDraft)
	_, description := c.plan.(*portDescriptionDraft)
	_, admin := c.plan.(*interfaceAdminDraft)
	if admin && c.configMode == "config-if" &&
		(strings.HasPrefix(command, "switchport ") || strings.HasPrefix(command, "no switchport ")) {
		return true, errors.New("finish the pending interface administrative change before editing switchport settings")
	}
	if (policy || settings || description) && c.configMode == "config-if" &&
		(strings.HasPrefix(command, "switchport ") || strings.HasPrefix(command, "no switchport ")) {
		if c.pending() {
			return true, errors.New("finish the pending port policy change before editing switchport settings")
		}
		port := strings.TrimPrefix(c.stagedTarget, "interface ")
		if err := c.retryExpiredRead(ctx, func() error { return c.stageTarget(ctx, "interface", port) }); err != nil {
			return true, err
		}
	}
	if c.configMode == "config-vlan" {
		plan := c.plan.(switches.VLANPlan)
		switch {
		case len(words) >= 2 && strings.EqualFold(words[0], "name"):
			return true, plan.SetName(strings.Join(words[1:], " "))
		case strings.HasPrefix(command, "tagged ports "):
			ports, err := parseMembers(strings.Join(words[2:], " "))
			if err != nil {
				return true, err
			}
			return true, plan.SetMembers(true, ports)
		}
	}
	if c.configMode == "config-if" && (command == "switchport isolated" || command == "no switchport isolated") {
		editor, ok := c.plan.(interface{ SetIsolated(bool) error })
		if !ok {
			return true, c.unsupported("port isolation")
		}
		return true, editor.SetIsolated(command == "switchport isolated")
	}
	if plan, ok := c.plan.(switches.PortPlan); ok && c.configMode == "config-if" && len(words) == 3 {
		switch {
		case strings.HasPrefix(command, "switchport pvid "):
			vid, err := strconv.Atoi(words[2])
			if err != nil {
				return true, errors.New("expected a numeric PVID")
			}
			return true, plan.SetPVID(vid)
		case strings.HasPrefix(command, "switchport accept-frame "):
			return true, plan.SetAdmission(words[2])
		}
	}
	return false, nil
}

func configurationTarget(command string, words []string) (kind, label string) {
	switch {
	case len(words) == 2 && strings.EqualFold(words[0], "vlan"):
		return "vlan", words[1]
	case len(words) == 3 && strings.HasPrefix(command, "no vlan "):
		return "no vlan", words[2]
	case len(words) == 3 && strings.HasPrefix(command, "interface port "):
		return "interface", words[2]
	case len(words) == 2 && strings.EqualFold(words[0], "interface"):
		return "interface", words[1]
	}
	return "", ""
}

func (c *console) configureRunning(ctx context.Context, command string, words []string) (bool, error) {
	if strings.EqualFold(words[0], "show") {
		return false, nil
	}
	// Each command owns a fresh candidate, while the CLI keeps its selected
	// VLAN or interface as the context for the next command.
	defer func() {
		c.liveLogical = c.logicalDescriptionSelected()
		c.plan = nil
	}()
	kind, _ := configurationTarget(command, words)
	if kind == "" && (c.configMode == "config-if" || c.configMode == "config-vlan") && c.stagedTarget != "" {
		target, label, _ := strings.Cut(c.stagedTarget, " ")
		if err := c.retryExpiredRead(ctx, func() error { return c.stageTarget(ctx, target, label) }); err != nil {
			return true, err
		}
		if change := c.plan.Change(); target == "vlan" && change.BeforeVLAN == nil && change.AfterVLAN != nil {
			return true, fmt.Errorf("%w: VLAN %s no longer exists; select it again to create it", switches.ErrNotFound, label)
		}
	}
	handled, err := c.configureEdit(ctx, command, words)
	if err != nil || !handled || !c.pending() {
		return handled, err
	}
	change := c.plan.Change()
	if kind == "vlan" && change.BeforeVLAN == nil && change.AfterVLAN != nil && change.AfterVLAN.Name == "" {
		if err := c.plan.(switches.VLANPlan).SetName(fmt.Sprintf("VLAN%04d", change.AfterVLAN.ID)); err != nil {
			return true, err
		}
		change = c.plan.Change()
	}
	_, err = c.applyConfigurationPlan(c.configurationWarnings(ctx, change, false), c.plan)
	if errors.Is(err, switches.ErrApplyUncertain) {
		c.closeConfigSession()
	}
	if err == nil {
		fmt.Fprintln(c.out, "Applied to running configuration.")
	}
	return true, err
}

func (c *console) selectTarget(ctx context.Context, kind, number string) error {
	target := kind + " " + number
	_, policy := c.plan.(*portPolicyDraft)
	_, settings := c.plan.(*settingsDraft)
	if c.configSession != "" && c.plan != nil && c.stagedTarget == target && (!(policy || settings) || c.pending()) {
		switch kind {
		case "vlan":
			c.configMode = "config-vlan"
		case "interface":
			c.configMode = "config-if"
		}
		return nil
	}
	if c.pending() {
		return errors.New("finish the pending change before selecting another target")
	}
	return c.retryExpiredRead(ctx, func() error {
		return c.stageTarget(ctx, kind, number)
	})
}

func (c *console) stageTarget(ctx context.Context, kind, number string) error {
	var plan switches.Plan
	var err error
	mode := "config-vlan"
	if kind == "interface" {
		if editor := c.device.LogicalDescEdit; editor != nil {
			before, err := editor.LogicalPortDescription(ctx, number)
			switch {
			case err == nil:
				c.plan = c.newLogicalDescriptionDraft(before)
				c.configMode = "config-if"
				c.stagedTarget = "interface " + number
				return nil
			case !errors.Is(err, switches.ErrNotFound):
				return err
			}
		}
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
	c.stagedTarget = kind + " " + number
	if mode == "config" && (c.configSession != "" || c.liveConfig) {
		c.configMode = ""
	}
	if mode == "config" && c.liveConfig {
		c.stagedTarget = ""
	}
	return nil
}

func (c *console) commit(ctx context.Context, checkOnly, force bool) error {
	if c.configSession != "" && !c.configuring {
		return fmt.Errorf("resume configuration session %s before committing", sessionDisplayValue(c.configSession))
	}
	if c.configSession == "" && c.configuring {
		return errors.New("enter end before commit")
	}
	plan := c.plan
	var forcedPort string
	var change switches.Change
	if plan != nil {
		change = plan.Change()
	}
	if _, admin := plan.(*interfaceAdminDraft); force && admin {
		return errors.New("--force is not supported for interface administrative state")
	}
	if _, access := plan.(*accessVLANDraft); force && access {
		return errors.New("--force is not supported for access VLAN changes")
	}
	protectionForce := force && c.device != nil && c.device.PortProtectionForce &&
		(change.BeforeVLAN != nil || change.AfterVLAN != nil || change.AfterPort != nil)
	if force && !protectionForce {
		draft, ok := plan.(*portDescriptionDraft)
		if !ok {
			return errors.New("--force requires a staged interface description")
		}
		if draft.logical {
			return errors.New("--force is not supported for logical interface descriptions")
		}
		forced := *draft.settingsDraft
		intent := *forced.request.Interface
		intent.Force = true
		forced.request.Interface = &intent
		plan = &forced
		forcedPort = intent.Port
	}
	if !c.pending() {
		if !checkOnly {
			c.closeConfigSession()
		}
		fmt.Fprintln(c.out, "No pending changes.")
		return nil
	}
	ctx = c.configurationWarnings(ctx, change, protectionForce)
	if draft, ok := plan.(*managementIPv4Draft); ok {
		if warning := managementIPv4ReconnectWarning(draft.intent.Expected, draft.request()); warning.Code != "" {
			printPortAdvisory(c.out, warning)
		}
	}
	if checkOnly {
		c.showDraft(c.configSession != "")
		if err := c.retryExpiredRead(ctx, func() error { return plan.Check(ctx) }); err != nil {
			return err
		}
		if forcedPort != "" {
			printPortAdvisory(c.out, forcePortAdvisory(forcedPort))
		}
		fmt.Fprintln(c.out, "Commit check passed.")
		return nil
	}
	attempted, err := c.applyConfigurationPlan(ctx, plan)
	if draft, ok := plan.(*managementIPv4Draft); ok {
		if attempted {
			c.disconnect()
		}
		if err != nil {
			return err
		}
		if !attempted {
			c.closeConfigSession()
			_, err = fmt.Fprintln(c.out, "No management IPv4 changes.")
			return err
		}
		if draft.verification == switches.IPv4Acknowledged {
			_, err = fmt.Fprintln(c.out, "Management IPv4 change acknowledged; readback is unavailable.")
		} else {
			_, err = fmt.Fprintln(c.out, "Management IPv4 change verified.")
		}
		return err
	}
	if attempted {
		if forcedPort != "" {
			printPortAdvisory(c.out, forcePortAdvisory(forcedPort))
		}
		c.closeConfigSession()
	}
	if err != nil {
		return err
	}
	c.closeConfigSession()
	fmt.Fprintln(c.out, "Committed and verified running configuration.")
	return nil
}

func (c *console) configurationWarnings(ctx context.Context, change switches.Change, force bool) context.Context {
	ctx = withPortWarnings(ctx, force, func(warning portAdvisory) {
		printPortAdvisory(c.out, warning)
	})
	var affected []string
	if change.AfterPort != nil {
		affected = []string{change.AfterPort.Port}
	}
	if draft, ok := c.plan.(*accessVLANDraft); ok {
		affected = []string{draft.before.Port}
	}
	if change.BeforeVLAN != nil || change.AfterVLAN != nil {
		var before, after switches.VLAN
		if change.BeforeVLAN != nil {
			before = *change.BeforeVLAN
		}
		if change.AfterVLAN != nil {
			after = *change.AfterVLAN
		}
		affected = switches.VLANMembershipChanges(before, after)
	}
	printLivePortWarning(c.out, c.device.LivePorts(ctx, affected))
	return ctx
}

func (c *console) applyConfigurationPlan(ctx context.Context, plan switches.Plan) (bool, error) {
	if err := shellio.CheckApply(ctx); err != nil {
		return false, err
	}
	attempted, err := plan.Apply(ctx)
	if !attempted {
		var retry bool
		retry, err = c.renewExpiredSession(ctx, err)
		if retry {
			attempted, err = plan.Apply(ctx)
		}
	}
	if attempted && err != nil && !errors.Is(err, switches.ErrApplyUncertain) {
		err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
	}
	return attempted, err
}

func (c *console) showDraft(eos bool) {
	var delta switches.Change
	if c.plan != nil {
		delta = c.plan.Change()
	}
	switch {
	case delta == (switches.Change{}):
		fmt.Fprintln(c.out, "No pending changes.")
	case eos:
		fmt.Fprintln(c.out, formatSessionDiff(delta))
	default:
		fmt.Fprintln(c.out, formatChange(delta))
	}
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
	if delta.AfterManagementIPv4 != nil || delta.AfterLLDP != nil || delta.AfterStormControl != nil || delta.AfterPortQoS != nil || delta.AfterSettings != nil {
		return formatSessionDiff(delta)
	}
	if delta.BeforePort != nil && delta.AfterPort != nil {
		before, after := delta.BeforePort, delta.AfterPort
		if before.Isolated != nil && after.Isolated != nil && *before.Isolated != *after.Isolated {
			return formatSessionDiff(delta)
		}
		return fmt.Sprintf("Port %s: PVID %d -> %d, accepted frames %s -> %s",
			sessionDisplayValue(after.Port), before.PVID, after.PVID,
			sessionDisplayValue(before.Admission), sessionDisplayValue(after.Admission))
	}
	before, after := delta.BeforeVLAN, delta.AfterVLAN
	describe := func(vlan *switches.VLAN) string {
		return fmt.Sprintf("name %s, tagged [%s], untagged [%s]", sessionDisplayValue(vlan.Name),
			sessionDisplayValue(strings.Join(vlan.Tagged, ",")), sessionDisplayValue(strings.Join(vlan.Untagged, ",")))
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
