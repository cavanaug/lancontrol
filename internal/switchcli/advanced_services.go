package switchcli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

func parseAdvancedCommand(port string, words []string) (switches.Mutation, bool, error) {
	var request switches.Mutation
	no := len(words) > 0 && strings.EqualFold(words[0], "no")
	if no {
		words = words[1:]
	}
	if len(words) < 2 {
		return request, false, nil
	}
	var err error
	switch {
	case strings.EqualFold(words[0], "qos") && strings.EqualFold(words[1], "global"):
		if port != "" {
			return request, true, errors.New("use qos global in global configuration")
		}
		request.Resource, request.Action = "qos", "update"
		request.QoSGlobal, err = parseGlobalQoS(words[2:], no)
	case strings.EqualFold(words[0], "spanning-tree") && strings.EqualFold(words[1], "mst"):
		if port != "" {
			return request, true, errors.New("use spanning-tree mst in global configuration")
		}
		request, err = parseMSTConfig(words[2:], no)
	case len(words) >= 3 && strings.EqualFold(words[0], "ip") &&
		strings.EqualFold(words[1], "arp") && strings.EqualFold(words[2], "inspection"):
		request.Resource, request.Action = "arp_inspection", "update"
		request.DAI, err = parseARPInspection(port, words[3:], no)
	default:
		return request, false, nil
	}
	return request, true, err
}

func parseGlobalQoS(words []string, no bool) (*switches.QoSGlobalIntent, error) {
	usage := errors.New("use [no] qos global enable, qos global trust MODE, qos global scheduler MODE [weights LIST], or qos global wrr-weights LIST")
	intent := &switches.QoSGlobalIntent{}
	if len(words) == 1 && strings.EqualFold(words[0], "enable") {
		enabled := !no
		intent.Enabled = &enabled
		return intent, nil
	}
	if no || len(words) < 2 {
		return nil, usage
	}
	switch strings.ToLower(words[0]) {
	case "trust":
		if len(words) != 2 {
			return nil, usage
		}
		mode := switches.QoSTrustMode(strings.ToLower(words[1]))
		intent.TrustMode = &mode
	case "scheduler":
		mode := switches.QoSScheduler(strings.ToLower(words[1]))
		intent.Scheduler = &mode
		if len(words) > 2 {
			if mode != switches.QoSSchedulerWRR || len(words) < 4 || !strings.EqualFold(words[2], "weights") {
				return nil, usage
			}
			intent.WRRWeights = parseWRRWeights(words[3:])
			if intent.WRRWeights == nil {
				return nil, usage
			}
		}
	case "wrr-weights":
		intent.WRRWeights = parseWRRWeights(words[1:])
		if intent.WRRWeights == nil {
			return nil, usage
		}
	default:
		return nil, usage
	}
	if err := intent.Validate(); err != nil {
		return nil, fmt.Errorf("%w: QoS trust must be cos, dscp, or cos-dscp; scheduler must be strict-priority or wrr", err)
	}
	return intent, nil
}

func parseWRRWeights(words []string) []int {
	fields := strings.Split(strings.Join(words, " "), ",")
	weights := make([]int, 0, len(fields))
	for _, field := range fields {
		weight, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || weight < 0 {
			return nil
		}
		weights = append(weights, weight)
	}
	return weights
}

func parseMSTConfig(words []string, no bool) (switches.Mutation, error) {
	usage := errors.New("use spanning-tree mst configuration {name NAME|revision N|instance ID [create] vlan LIST [priority N]}, no spanning-tree mst configuration instance ID, or spanning-tree mst ID priority N")
	var request switches.Mutation
	if len(words) == 0 {
		return request, usage
	}
	if !strings.EqualFold(words[0], "configuration") {
		if no || len(words) != 3 || !strings.EqualFold(words[1], "priority") {
			return request, usage
		}
		return parseMSTInstance(words[0], nil, words[2:], "update")
	}
	if len(words) < 3 {
		return request, usage
	}
	switch strings.ToLower(words[1]) {
	case "name":
		if no {
			return request, usage
		}
		name := strings.Join(words[2:], " ")
		request.MSTPRegion = &switches.MSTPRegionIntent{Name: &name}
	case "revision":
		if no || len(words) != 3 {
			return request, usage
		}
		revision, err := strconv.Atoi(words[2])
		if err != nil {
			return request, usage
		}
		request.MSTPRegion = &switches.MSTPRegionIntent{Revision: &revision}
	case "instance":
		if no && len(words) == 3 {
			return parseMSTInstance(words[2], nil, nil, "delete")
		}
		args, action := words[3:], "update"
		if len(args) > 0 && strings.EqualFold(args[0], "create") {
			args, action = args[1:], "create"
		}
		if no || len(args) < 2 || !strings.EqualFold(args[0], "vlan") {
			return request, usage
		}
		args = args[1:]
		for i, arg := range args {
			if strings.EqualFold(arg, "priority") {
				if i == 0 || i+2 != len(args) {
					return request, usage
				}
				return parseMSTInstance(words[2], args[:i], args[i+1:], action)
			}
		}
		return parseMSTInstance(words[2], args, nil, action)
	default:
		return request, usage
	}
	request.Resource, request.Action = "mstp_region", "update"
	if err := request.MSTPRegion.Validate(); err != nil {
		return request, fmt.Errorf("%w: MSTP name must be at most 32 bytes without control characters and revision must be 0–65535", err)
	}
	return request, nil
}

func parseMSTInstance(idText string, vlans, priority []string, action string) (switches.Mutation, error) {
	id, _ := strconv.Atoi(idText)
	intent := &switches.MSTPInstanceIntent{ID: id, Action: action}
	request := switches.Mutation{Resource: "mstp_instances", Action: action, MSTPInstance: intent}
	if vlans != nil {
		var err error
		intent.VLANs, err = parseVLANIDList(strings.Join(vlans, " "))
		if err != nil {
			return request, err
		}
	}
	if priority != nil {
		n, err := strconv.Atoi(priority[0])
		if err != nil {
			return request, fmt.Errorf("%w: expected a numeric MSTP priority", switches.ErrInvalidRequest)
		}
		intent.Priority = &n
	}
	if err := intent.Validate(); err != nil {
		return request, fmt.Errorf("%w: MSTP instance must be 1–4094, VLANs must be unique, and priority must be 0–61440 in steps of 4096", err)
	}
	return request, nil
}

func parseVLANIDList(text string) ([]int, error) {
	var vlans []int
	var seen [4095]bool
	for _, part := range strings.Split(text, ",") {
		first, last, rangeUsed := strings.Cut(part, "-")
		if !rangeUsed {
			last = first
		}
		start, startErr := strconv.Atoi(strings.TrimSpace(first))
		end, endErr := strconv.Atoi(strings.TrimSpace(last))
		if startErr != nil || endErr != nil || start < 1 || end < start || end > 4094 {
			return nil, fmt.Errorf("%w: expected VLAN IDs or ranges in 1–4094", switches.ErrInvalidRequest)
		}
		for vid := start; vid <= end; vid++ {
			if seen[vid] {
				return nil, fmt.Errorf("%w: VLAN %d appears more than once", switches.ErrInvalidRequest, vid)
			}
			seen[vid] = true
			vlans = append(vlans, vid)
		}
	}
	slices.Sort(vlans)
	return vlans, nil
}

func parseARPInspection(port string, words []string, no bool) (*switches.DAIIntent, error) {
	usage := errors.New("use [no] ip arp inspection vlan ID or ip arp inspection validate {src-mac|dst-mac|ip} in global configuration, or [no] ip arp inspection trust on an interface")
	if len(words) == 0 {
		return nil, usage
	}
	enabled := !no
	switch strings.ToLower(words[0]) {
	case "vlan":
		if port != "" || len(words) != 2 {
			return nil, usage
		}
		id, err := strconv.Atoi(words[1])
		if err != nil || id < 1 || id > 4094 {
			return nil, fmt.Errorf("%w: ARP inspection requires one VLAN ID in 1–4094", switches.ErrInvalidRequest)
		}
		return &switches.DAIIntent{VLAN: &switches.DAIVLANIntent{ID: id, Enabled: &enabled}}, nil
	case "trust":
		if port == "" || len(words) != 1 {
			return nil, usage
		}
		return &switches.DAIIntent{Port: &switches.DAIPortIntent{Port: port, Trusted: &enabled}}, nil
	case "validate":
		if port != "" || no != (len(words) == 1) {
			return nil, usage
		}
		var flags switches.DAIValidation
		for _, word := range words[1:] {
			var flag *bool
			switch strings.ToLower(word) {
			case "src-mac":
				flag = &flags.SourceMAC
			case "dst-mac":
				flag = &flags.DestinationMAC
			case "ip":
				flag = &flags.IP
			default:
				return nil, usage
			}
			if *flag {
				return nil, usage
			}
			*flag = true
		}
		return &switches.DAIIntent{Validation: &switches.DAIValidationIntent{
			SourceMAC: &flags.SourceMAC, DestinationMAC: &flags.DestinationMAC, IP: &flags.IP,
		}}, nil
	default:
		return nil, usage
	}
}

func (c *console) configureAdvanced(ctx context.Context, words []string) (bool, error) {
	var port string
	if c.configMode == "config-if" {
		port, _ = strings.CutPrefix(c.stagedTarget, "interface ")
	}
	request, handled, err := parseAdvancedCommand(port, words)
	if !handled || err != nil {
		return handled, err
	}
	if port == "" && c.configMode != "" && c.configMode != "config" {
		return true, errors.New("select global configuration mode for this setting")
	}
	if draft, ok := c.plan.(*settingsDraft); ok && draft.request.Resource == request.Resource {
		merged, err := mergeAdvancedDraft(draft, request)
		if merged || err != nil {
			return true, err
		}
	}
	if c.pending() {
		return true, errors.New("finish the pending change before editing a different resource or target")
	}
	err = c.retryExpiredRead(ctx, func() error { return c.stageAdvanced(ctx, request) })
	if err == nil && port == "" {
		c.stagedTarget = ""
	}
	return true, err
}

func (c *console) stageAdvanced(ctx context.Context, request switches.Mutation) error {
	switch request.Resource {
	case "qos":
		if c.device.QoSGlobalRead == nil || c.device.QoSGlobalWrite == nil {
			return c.unsupported("global QoS configuration")
		}
		before, err := c.device.QoSGlobalRead.QoSGlobal(ctx)
		if err != nil {
			return err
		}
		intent := request.QoSGlobal
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(cfg switches.QoSGlobal) switches.QoSGlobal {
			return overlayGlobalQoS(cfg, intent)
		}, globalQoSLines)
	case "mstp_region", "mstp_instances":
		return c.stageMSTConfig(ctx, request)
	case "arp_inspection":
		if c.device.DAIRead == nil || c.device.DAIWrite == nil {
			return c.unsupported("ARP inspection configuration")
		}
		before, err := c.device.DAIRead.DAI(ctx)
		if err != nil {
			return err
		}
		intent := request.DAI
		if intent.Port != nil && !slices.ContainsFunc(before.Ports, func(row switches.DAIPort) bool {
			return row.Port == intent.Port.Port
		}) {
			return fmt.Errorf("%w: ARP inspection interface %s", switches.ErrNotFound, sessionDisplayValue(intent.Port.Port))
		}
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(cfg switches.DAI) switches.DAI {
			return overlayARPInspection(cfg, intent)
		}, daiLines)
	}
	return nil
}

func (c *console) stageMSTConfig(ctx context.Context, request switches.Mutation) error {
	if c.device.MSTPRead == nil ||
		(request.MSTPRegion != nil && c.device.MSTPRegionWrite == nil) ||
		(request.MSTPInstance != nil && c.device.MSTPInstanceWrite == nil) {
		return c.unsupported("MSTP configuration")
	}
	before, err := c.device.MSTPRead.MSTP(ctx)
	if err != nil {
		return err
	}
	if before.Region == nil {
		return fmt.Errorf("%w: MSTP region configuration is unavailable", switches.ErrConflict)
	}
	if intent := request.MSTPRegion; intent != nil {
		intent.Expected = &before
		c.plan = candidateSettings(c.device, request, before, func(cfg switches.MSTP) switches.MSTP {
			region := *cfg.Region
			if intent.Name != nil {
				region.Name = *intent.Name
			}
			if intent.Revision != nil {
				region.Revision = *intent.Revision
			}
			cfg.Region = &region
			return cfg
		}, mstpLines)
		return nil
	}
	intent := request.MSTPInstance
	if err := resolveMSTInstanceAction(before, intent); err != nil {
		return err
	}
	request.Action, intent.Expected = intent.Action, &before
	c.plan = candidateSettings(c.device, request, before, func(cfg switches.MSTP) switches.MSTP {
		return overlayMSTInstance(cfg, intent)
	}, mstpLines)
	return nil
}

func resolveMSTInstanceAction(before switches.MSTP, intent *switches.MSTPInstanceIntent) error {
	exists := slices.ContainsFunc(before.Instances, func(row switches.MSTPInstance) bool { return row.ID == intent.ID })
	switch {
	case intent.Action == "create" && exists:
		return fmt.Errorf("%w: MSTP instance %d already exists", switches.ErrConflict, intent.ID)
	case intent.Action == "update" && !exists && intent.VLANs != nil:
		intent.Action = "create"
	case intent.Action == "update" && !exists:
		return fmt.Errorf("%w: MSTP instance %d; configure its VLAN mapping first", switches.ErrNotFound, intent.ID)
	}
	return nil
}

func mergeAdvancedDraft(draft *settingsDraft, patch switches.Mutation) (bool, error) {
	switch patch.Resource {
	case "qos":
		current, next := draft.request.QoSGlobal, patch.QoSGlobal
		replaceSetting(&current.Enabled, next.Enabled)
		replaceSetting(&current.TrustMode, next.TrustMode)
		replaceSetting(&current.Scheduler, next.Scheduler)
		if next.WRRWeights != nil || next.Scheduler != nil && *next.Scheduler == switches.QoSSchedulerStrict {
			current.WRRWeights = next.WRRWeights
		}
	case "mstp_region":
		current, next := draft.request.MSTPRegion, patch.MSTPRegion
		replaceSetting(&current.Name, next.Name)
		replaceSetting(&current.Revision, next.Revision)
	case "mstp_instances":
		current, next := draft.request.MSTPInstance, patch.MSTPInstance
		if current.ID != next.ID {
			return false, nil
		}
		if current.Action == "delete" && next.Action != "delete" {
			return true, fmt.Errorf("%w: MSTP instance %d is staged for deletion; commit or abort first", switches.ErrConflict, current.ID)
		}
		if next.Action == "update" {
			if next.VLANs == nil {
				next.VLANs = current.VLANs
			}
			if next.Priority == nil {
				next.Priority = current.Priority
			}
		}
		if err := resolveMSTInstanceAction(*current.Expected, next); err != nil {
			return true, err
		}
		next.Expected = current.Expected
		*current, draft.request.Action = *next, next.Action
	case "arp_inspection":
		current, next := draft.request.DAI, patch.DAI
		switch {
		case current.VLAN != nil && next.VLAN != nil && current.VLAN.ID == next.VLAN.ID:
			current.VLAN = next.VLAN
		case current.Port != nil && next.Port != nil && current.Port.Port == next.Port.Port:
			current.Port = next.Port
		case current.Validation != nil && next.Validation != nil:
			current.Validation = next.Validation
		default:
			return false, nil
		}
	}
	return true, nil
}

func overlayGlobalQoS(before switches.QoSGlobal, intent *switches.QoSGlobalIntent) switches.QoSGlobal {
	if intent.Enabled != nil {
		before.Enabled = *intent.Enabled
	}
	if intent.TrustMode != nil {
		before.TrustMode = *intent.TrustMode
	}
	if intent.Scheduler != nil {
		before.Scheduler = *intent.Scheduler
	}
	if intent.WRRWeights != nil {
		before.WRRWeights = intent.WRRWeights
	} else if before.Scheduler == switches.QoSSchedulerStrict {
		before.WRRWeights = nil
	}
	return before
}

func overlayMSTInstance(before switches.MSTP, intent *switches.MSTPInstanceIntent) switches.MSTP {
	rows := slices.Clone(before.Instances)
	index := slices.IndexFunc(rows, func(row switches.MSTPInstance) bool { return row.ID == intent.ID })
	if intent.Action == "delete" {
		if index >= 0 {
			before.Instances = slices.Delete(rows, index, index+1)
		}
		return before
	}
	row := switches.MSTPInstance{ID: intent.ID, Priority: 32768}
	if index >= 0 {
		row = rows[index]
	}
	if intent.VLANs != nil {
		row.VLANs = intent.VLANs
	}
	if intent.Priority != nil {
		row.Priority = *intent.Priority
	}
	if index < 0 {
		rows = append(rows, row)
	} else {
		rows[index] = row
	}
	before.Instances = rows
	return before
}

func overlayARPInspection(before switches.DAI, intent *switches.DAIIntent) switches.DAI {
	switch {
	case intent.VLAN != nil:
		id, enabled := intent.VLAN.ID, *intent.VLAN.Enabled
		index := slices.Index(before.VLANs, id)
		if enabled && index < 0 {
			before.VLANs = append(slices.Clone(before.VLANs), id)
		} else if !enabled && index >= 0 {
			before.VLANs = slices.Delete(slices.Clone(before.VLANs), index, index+1)
		}
	case intent.Port != nil:
		index := slices.IndexFunc(before.Ports, func(row switches.DAIPort) bool { return row.Port == intent.Port.Port })
		before.Ports = slices.Clone(before.Ports)
		before.Ports[index].Trusted = *intent.Port.Trusted
	case intent.Validation != nil:
		flags := intent.Validation
		before.Validation = switches.DAIValidation{
			SourceMAC: *flags.SourceMAC, DestinationMAC: *flags.DestinationMAC, IP: *flags.IP,
		}
	}
	return before
}

func globalQoSLines(cfg switches.QoSGlobal) []string {
	enabled := "no qos global enable"
	if cfg.Enabled {
		enabled = "qos global enable"
	}
	lines := []string{enabled}
	if cfg.TrustMode != "" {
		lines = append(lines, "qos global trust "+sessionDisplayValue(string(cfg.TrustMode)))
	}
	if cfg.Scheduler != "" {
		lines = append(lines, "qos global scheduler "+sessionDisplayValue(string(cfg.Scheduler)))
	}
	if len(cfg.WRRWeights) > 0 {
		lines = append(lines, "qos global wrr-weights "+formatAdvancedNumbers(cfg.WRRWeights))
	}
	return lines
}

func mstpLines(cfg switches.MSTP) []string {
	mode := "none"
	if cfg.Enabled {
		mode = sessionDisplayValue(cfg.Protocol)
	}
	lines := []string{"spanning-tree mode " + mode}
	if cfg.Region != nil {
		lines = append(lines,
			"spanning-tree mst configuration name "+sessionDisplayValue(cfg.Region.Name),
			fmt.Sprintf("spanning-tree mst configuration revision %d", cfg.Region.Revision))
	}
	rows := slices.Clone(cfg.Instances)
	slices.SortFunc(rows, func(a, b switches.MSTPInstance) int { return a.ID - b.ID })
	for _, row := range rows {
		vlans := slices.Sorted(slices.Values(row.VLANs))
		lines = append(lines, fmt.Sprintf("spanning-tree mst configuration instance %d vlan %s", row.ID, formatAdvancedNumbers(vlans)),
			fmt.Sprintf("spanning-tree mst %d priority %d", row.ID, row.Priority))
	}
	return lines
}

func daiLines(cfg switches.DAI) []string {
	lines := make([]string, 0, len(cfg.VLANs)+2*len(cfg.Ports)+1)
	for _, id := range slices.Sorted(slices.Values(cfg.VLANs)) {
		lines = append(lines, fmt.Sprintf("ip arp inspection vlan %d", id))
	}
	var validation []string
	if cfg.Validation.SourceMAC {
		validation = append(validation, "src-mac")
	}
	if cfg.Validation.DestinationMAC {
		validation = append(validation, "dst-mac")
	}
	if cfg.Validation.IP {
		validation = append(validation, "ip")
	}
	if len(validation) == 0 {
		lines = append(lines, "no ip arp inspection validate")
	} else {
		lines = append(lines, "ip arp inspection validate "+strings.Join(validation, " "))
	}
	for _, row := range cfg.Ports {
		trust := " no ip arp inspection trust"
		if row.Trusted {
			trust = " ip arp inspection trust"
		}
		lines = append(lines, "interface "+sessionDisplayValue(row.Port), trust)
	}
	return lines
}

func formatAdvancedNumbers(values []int) string {
	text := make([]string, len(values))
	for i, value := range values {
		text[i] = strconv.Itoa(value)
	}
	return strings.Join(text, ",")
}

func showQoSGlobal(out io.Writer, cfg switches.QoSGlobal) error {
	return showSettings(out, globalQoSLines(cfg))
}

func showMSTP(out io.Writer, cfg switches.MSTP) error {
	return showSettings(out, mstpLines(cfg))
}

func showDAI(out io.Writer, cfg switches.DAI) error {
	return showSettings(out, daiLines(cfg))
}
