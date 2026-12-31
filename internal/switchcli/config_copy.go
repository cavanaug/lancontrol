package switchcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cavanaug/lancontrol/internal/changeset"
	"github.com/cavanaug/lancontrol/internal/lanconfig"
	"github.com/cavanaug/lancontrol/internal/shellio"
	"github.com/cavanaug/lancontrol/internal/switchclient"
	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	copyRunningConfigCommand = "copy client:PATH running-config"
	maxConfigCopyBytes       = 1 << 20
)

type configCopyScope struct {
	writes        switches.ConfigCopyWrites
	access        bool
	lldp          bool
	syslog        bool
	managementWeb bool
	trunk         bool
}

type configCopyAssertion struct {
	line   int
	port   string
	vlan   int
	text   string
	name   *string
	tagged *[]string
}

// compileConfigCopy translates the file without running any console commands.
// The VLAN upsert action is resolved against the target before native planning.
func compileConfigCopy(contents string, scope configCopyScope) ([]changeset.Operation[switches.Mutation], []configCopyAssertion, []error) {
	var ops []changeset.Operation[switches.Mutation]
	var trunks []changeset.Operation[switches.Mutation]
	var assertions []configCopyAssertion
	var issues []error
	var vlan *switches.VLANIntent
	var lldp *switches.LLDPIntent
	var vlanLine int
	port := ""
	var portLine int
	hasPortSettings := false
	ended := false
	accessPorts := make(map[string]bool)
	trunkPorts := make(map[string]bool)
	var trunk configCopyTrunk
	closeBlock := func() {
		if vlan != nil {
			if scope.writes&switches.CopyVLAN != 0 {
				ops = append(ops, changeset.Operation[switches.Mutation]{
					Step: vlanLine, Mutation: switches.Mutation{Resource: "vlan", Action: "upsert", VLAN: vlan},
				})
			} else if scope.writes&switches.CopyVLANMembership != 0 && vlan.Tagged != nil {
				membership := &switches.VLANIntent{ID: vlan.ID, Tagged: vlan.Tagged}
				ops = append(ops, changeset.Operation[switches.Mutation]{
					Step: vlanLine, Mutation: switches.Mutation{Resource: "vlan", Action: "update", VLAN: membership},
				})
			}
			vlan = nil
		}
		if port != "" && !hasPortSettings {
			issues = append(issues, fmt.Errorf("line %d: interface declarations must include a supported setting", portLine))
		}
		if trunk.line != 0 {
			switch {
			case !trunk.complete():
				issues = append(issues, fmt.Errorf("line %d: trunk requires mode, native VLAN and an allowed list including the native VLAN", trunk.line))
			case trunkPorts[port] || accessPorts[port]:
				issues = append(issues, fmt.Errorf("line %d: duplicate or conflicting switchport settings for %s", trunk.line, port))
			default:
				intent := trunk.vlan
				intent.Port = port
				trunkPorts[port] = true
				trunks = append(trunks, changeset.Operation[switches.Mutation]{Step: trunk.line,
					Mutation: switches.Mutation{Resource: "trunk_vlan", Action: "update", TrunkVLAN: &intent}})
			}
		}
		trunk = configCopyTrunk{}
		port = ""
		hasPortSettings = false
	}
	for i, raw := range strings.Split(contents, "\n") {
		line := i + 1
		raw = strings.TrimSuffix(raw, "\r")
		text := strings.TrimSpace(raw)
		if text == "" {
			continue
		}
		indented := strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t")
		if !indented {
			closeBlock()
		}
		if strings.HasPrefix(text, "!") {
			continue
		}
		if ended {
			issues = append(issues, fmt.Errorf("line %d: unexpected text after end", line))
			continue
		}
		statement := strings.TrimLeftFunc(raw, unicode.IsSpace)
		words, err := configCopyWords(statement, indented && port != "")
		if err != nil {
			issues = append(issues, fmt.Errorf("line %d: %w", line, err))
			continue
		}
		if len(words) == 1 && (strings.EqualFold(words[0], "end") || strings.EqualFold(words[0], "exit")) {
			closeBlock()
			ended = strings.EqualFold(words[0], "end")
			continue
		}
		if !indented && len(words) == 2 && strings.EqualFold(words[0], "vlan") {
			id, err := strconv.Atoi(words[1])
			if err != nil || id < 1 || id > 4094 {
				issues = append(issues, fmt.Errorf("line %d: invalid VLAN ID", line))
			} else {
				vlan, vlanLine = &switches.VLANIntent{ID: id}, line
				if scope.writes&switches.CopyVLAN == 0 {
					assertions = append(assertions, configCopyAssertion{line: line, vlan: id})
				}
			}
			continue
		}
		if !indented && len(words) == 2 && strings.EqualFold(words[0], "interface") {
			port, portLine = words[1], line
			if port == "" || strings.ContainsFunc(port, unicode.IsSpace) {
				issues = append(issues, fmt.Errorf("line %d: invalid interface identifier", line))
				port = ""
			}
			continue
		}
		var request switches.Mutation
		switch {
		case indented && vlan != nil:
			request, err = parseVLANCommand(append([]string{"vlan", strconv.Itoa(vlan.ID)}, words...))
			if err == nil && request.Resource == "vlan" && request.VLAN != nil && request.VLAN.ID == vlan.ID {
				if request.VLAN.Name != nil {
					if vlan.Name != nil || !eosNameToken(*request.VLAN.Name) {
						issues = append(issues, fmt.Errorf("line %d: invalid or duplicate VLAN name", line))
					} else {
						vlan.Name = request.VLAN.Name
						if scope.writes&switches.CopyVLAN == 0 {
							assertions = append(assertions, configCopyAssertion{line: line, vlan: vlan.ID, name: vlan.Name})
						}
					}
				}
				if request.VLAN.Tagged != nil {
					if vlan.Tagged != nil {
						issues = append(issues, fmt.Errorf("line %d: duplicate tagged VLAN membership", line))
					} else {
						vlan.Tagged = request.VLAN.Tagged
						if scope.writes&(switches.CopyVLAN|switches.CopyVLANMembership) == 0 {
							assertions = append(assertions, configCopyAssertion{line: line, vlan: vlan.ID, tagged: vlan.Tagged})
						}
					}
				}
				continue
			}
			issues = append(issues, fmt.Errorf("line %d: invalid VLAN setting", line))
			continue
		case indented && port != "":
			if scope.trunk {
				if handled, parseErr := trunk.parse(words, line); handled {
					hasPortSettings = true
					if parseErr != nil {
						issues = append(issues, fmt.Errorf("line %d: %w", line, parseErr))
					}
					continue
				}
			}
			request, err = parseInterfaceCommand(append([]string{"interface", port}, words...))
		case !indented:
			request, err = parseCommandMutation(words)
		default:
			issues = append(issues, fmt.Errorf("line %d: indented setting has no configuration block", line))
			continue
		}
		if port != "" {
			hasPortSettings = true
		}
		if err != nil {
			assertions = append(assertions, configCopyAssertion{line: line, port: port, text: statement})
			continue
		}
		if err := switchclient.ValidateMutation(request); err != nil {
			issues = append(issues, fmt.Errorf("line %d: invalid %s settings", line, request.Resource))
			continue
		}
		if !scope.writable(request) {
			assertions = append(assertions, configCopyAssertion{line: line, port: port, text: statement})
			continue
		}
		if request.LLDP != nil {
			if lldp != nil {
				if !mergeConfigCopyLLDP(lldp, request.LLDP) {
					issues = append(issues, fmt.Errorf("line %d: duplicate LLDP setting", line))
				}
				continue
			}
			lldp = request.LLDP
		}
		if access := request.AccessVLAN; access != nil {
			if accessPorts[access.Port] || trunkPorts[access.Port] {
				issues = append(issues, fmt.Errorf("line %d: duplicate or conflicting access VLAN for interface %s", line, access.Port))
			}
			accessPorts[access.Port] = true
		}
		ops = append(ops, changeset.Operation[switches.Mutation]{Step: line, Mutation: request})
	}
	closeBlock()
	if len(trunks) != 0 {
		for _, op := range ops {
			if vlan := op.Mutation.VLAN; vlan != nil && vlan.Tagged != nil {
				issues = append(issues, fmt.Errorf("line %d: do not mix per-VLAN tagged membership with interface trunk stanzas", op.Step))
			}
		}
	}
	// Define VLANs before projecting an interface's allowed list onto them.
	return append(ops, trunks...), assertions, issues
}

func mergeConfigCopyLLDP(target, add *switches.LLDPIntent) bool {
	switch {
	case add.Enabled != nil && target.Enabled == nil:
		target.Enabled = add.Enabled
	case add.AdvertisementIntervalSeconds != nil && target.AdvertisementIntervalSeconds == nil:
		target.AdvertisementIntervalSeconds = add.AdvertisementIntervalSeconds
	case add.HoldMultiplier != nil && target.HoldMultiplier == nil:
		target.HoldMultiplier = add.HoldMultiplier
	default:
		return false
	}
	return true
}

func configCopyWords(line string, inInterface bool) ([]string, error) {
	if firstSpace := strings.IndexFunc(line, unicode.IsSpace); inInterface && firstSpace > 0 &&
		strings.EqualFold(line[:firstSpace], "description") {
		// EOS descriptions take the rest of the line as text. Re-tokenizing
		// it would collapse repeated spaces and could consume literal quotes.
		return []string{line[:firstSpace], strings.TrimLeftFunc(line[firstSpace:], unicode.IsSpace)}, nil
	}
	return shellio.SplitQuotedLine(line)
}

func (s configCopyScope) writable(request switches.Mutation) bool {
	switch request.Resource {
	case "vlan":
		return s.writes&switches.CopyVLAN != 0 || (s.writes&switches.CopyVLANMembership != 0 && request.Action == "update" &&
			request.VLAN != nil && request.VLAN.Name == nil && request.VLAN.Tagged != nil)
	case "interface":
		return s.writes.SupportsInterface(request.Interface)
	case "access_vlan":
		return s.access
	case "syslog":
		return s.syslog
	case "lldp":
		return s.lldp
	case "management_web":
		return s.managementWeb
	default:
		return false
	}
}

func (c *console) copyRunningConfig(ctx context.Context, args []string) error {
	if len(args) != 3 || !strings.EqualFold(args[1], "running-config") ||
		(args[2] != "--dry-run" && args[2] != "--apply") {
		return fmt.Errorf("usage: %s {--dry-run|--apply}", copyRunningConfigCommand)
	}
	if args[2] == "--apply" {
		if err := shellio.CheckApply(ctx); err != nil {
			return err
		}
	}
	prefix, path, ok := strings.Cut(args[0], ":")
	if !ok || !strings.EqualFold(prefix, "client") || strings.TrimSpace(path) == "" {
		return errors.New("configuration source must be client:PATH")
	}
	if c.configuring || c.pending() || c.configSession != "" {
		return errors.New("finish the configuration session before copying to running-config")
	}
	if c.device.WriteCapabilityError != nil {
		return c.device.WriteCapabilityError
	}
	if c.device.ChangeSet == nil && c.device.AccessVLANChangeSet == nil {
		return c.unsupported(copyRunningConfigCommand)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("check configuration file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("configuration source must be a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open configuration file: %w", err)
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("configuration source must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxConfigCopyBytes+1))
	if err != nil {
		return fmt.Errorf("read configuration file: %w", err)
	}
	if len(data) > maxConfigCopyBytes || !utf8.Valid(data) || strings.ContainsFunc(string(data), func(r rune) bool {
		return unicode.IsControl(r) && r != '\r' && r != '\n' && r != '\t'
	}) {
		return errors.New("configuration must be a UTF-8 text file no larger than 1 MiB")
	}
	plan, err := c.previewConfigCopy(ctx, c.out, string(data), args[2] == "--dry-run", false)
	if err != nil || args[2] == "--dry-run" || plan.Apply == nil {
		return err
	}
	return plan.Apply(ctx, c.out)
}

// previewConfigCopy uses the live typed switch parser and change-set service
// for both standalone EOS copy and the unified backup. Unified restore is
// strict, and its diagnostics never echo untrusted file or native data.
func (c *console) previewConfigCopy(ctx context.Context, out io.Writer, contents string, dryRun, unified bool) (lanconfig.Plan, error) {
	var plan lanconfig.Plan
	if c.configuring || c.pending() || c.configSession != "" {
		return plan, errors.New("finish the configuration session before copying to running-config")
	}
	if c.device.WriteCapabilityError != nil {
		if unified {
			return plan, safeConfigCopyError(c.device.WriteCapabilityError, "switch configuration write capability probe failed")
		}
		return plan, c.device.WriteCapabilityError
	}
	service := c.device.ChangeSet
	scope := configCopyScope{access: c.device.AccessVLANChangeSet != nil}
	if service != nil {
		scope.writes = c.device.ConfigCopyWrites
		scope.lldp = c.device.LLDPChangeSet
		scope.syslog = c.device.SyslogChangeSet
		scope.managementWeb = c.device.ManagementWebChangeSet
		scope.trunk = c.device.TrunkVLANChangeSet
	}
	ops, assertions, issues := compileConfigCopy(contents, scope)
	reads := c.runningConfigReads()
	mismatches, err := c.checkConfigCopyAssertions(ctx, reads, assertions)
	if err != nil {
		if unified {
			return plan, safeConfigCopyError(err, "switch configuration readback failed")
		}
		return plan, fmt.Errorf("configuration readback: %w", err)
	}
	issues = append(issues, mismatches...)
	if unified && len(issues) != 0 {
		var rejected error
		for _, issue := range issues {
			// The prefix is generated by the parser. Its remaining text can
			// contain a file-sourced identifier and must not be echoed.
			line, _, _ := strings.Cut(issue.Error(), ":")
			if errors.Is(issue, switches.ErrUnsupported) {
				rejected = errors.Join(rejected, fmt.Errorf("%s: setting cannot be written and does not match running configuration: %w", line, switches.ErrUnsupported))
			} else {
				rejected = errors.Join(rejected, fmt.Errorf("%s: %w", line, switches.ErrInvalidRequest))
			}
		}
		return plan, rejected
	}
	for _, issue := range issues {
		if _, err := fmt.Fprintln(out, issue); err != nil {
			return plan, err
		}
	}
	if len(issues) != 0 && (!dryRun || len(ops) == 0) {
		return plan, errors.New("configuration file has unsupported or invalid lines")
	}
	if matched := len(assertions) - len(mismatches); matched != 0 {
		if _, err := fmt.Fprintf(out, "Verified %d unchanged settings outside the native write scope.\n", matched); err != nil {
			return plan, err
		}
	}
	if service == nil {
		service = c.device.AccessVLANChangeSet
	}
	var preview changeset.Preview
	err = c.retryExpiredRead(ctx, func() error {
		ready, err := c.resolveConfigVLANs(ctx, ops)
		if err != nil || len(ready) == 0 {
			return err
		}
		preview, err = service.PreviewChangeSet(ctx, ready)
		if err != nil {
			return err
		}
		if preview.Baseline == nil || len(preview.Steps) != len(ready) {
			return errors.New("driver did not preview the complete configuration")
		}
		for i, step := range preview.Steps {
			if step.Step != ready[i].Step || (step.Status != "planned" && step.Status != "unchanged") {
				return errors.New("driver returned an incomplete configuration preview")
			}
			if vlan := ready[i].Mutation.VLAN; vlan != nil && vlan.Expected != nil && step.Status != "unchanged" {
				return fmt.Errorf("line %d: VLAN declaration could not be verified without changing membership", step.Step)
			}
			if access := ready[i].Mutation.AccessVLAN; access != nil {
				if after, ok := step.After.(switches.AccessVLAN); !ok || after != *access {
					return fmt.Errorf("line %d: driver did not preview the requested access VLAN", step.Step)
				}
			}
			if trunk := ready[i].Mutation.TrunkVLAN; trunk != nil {
				if after, ok := step.After.(switches.TrunkVLAN); !ok || !after.Equal(*trunk) {
					return fmt.Errorf("line %d: driver did not preview the requested trunk", step.Step)
				}
			}
		}
		ops = ready
		return nil
	})
	if err != nil {
		if unified {
			return plan, safeConfigCopyError(err, "switch configuration preview failed")
		}
		return plan, fmt.Errorf("configuration preview: %w", err)
	}
	plan.Changed = !noConfigCopyChanges(preview.Steps)
	if dryRun || len(preview.Steps) == 0 || plan.Changed {
		if err := printConfigCopyReport(out, preview.Steps, unified); err != nil {
			return plan, err
		}
	}
	if len(issues) != 0 {
		return plan, errors.New("configuration file has unsupported or invalid lines; preview is partial")
	}
	guarded, canGuard := service.(changeset.GuardedService[switches.Mutation])
	if len(assertions) != 0 && !canGuard && plan.Changed {
		return plan, fmt.Errorf("%w: this profile cannot revalidate the read-only settings while applying a configuration change", switches.ErrUnsupported)
	}
	if len(preview.Steps) != 0 {
		plan.Apply = func(ctx context.Context, out io.Writer) error {
			commit := service.CommitChangeSet
			if len(assertions) != 0 && canGuard {
				commit = func(ctx context.Context, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview) (changeset.Result, error) {
					return guarded.CommitGuardedChangeSet(ctx, ops, preview, func(ctx context.Context) error {
						return c.verifyConfigCopyAssertions(ctx, reads, assertions)
					})
				}
			}
			return c.commitConfigCopy(ctx, out, ops, &preview, reads, assertions, commit, unified)
		}
	}
	return plan, nil
}

func (c *console) commitConfigCopy(ctx context.Context, out io.Writer, ops []changeset.Operation[switches.Mutation], preview *changeset.Preview,
	reads []runningConfigRead, assertions []configCopyAssertion, commit func(context.Context, []changeset.Operation[switches.Mutation], *changeset.Preview) (changeset.Result, error), unified bool,
) error {
	result, err := commit(ctx, ops, preview)
	if err == nil && !verifiedConfigCopy(preview.Steps, result.Steps) {
		err = fmt.Errorf("%w: driver did not verify every configuration step", switches.ErrApplyUncertain)
	}
	if err == nil && len(assertions) != 0 {
		if checkErr := c.verifyConfigCopyAssertions(ctx, reads, assertions); checkErr != nil {
			err = fmt.Errorf("configuration readback: %w", checkErr)
			if result.Attempted {
				err = fmt.Errorf("%w: %v", switches.ErrApplyUncertain, err)
			}
		}
	}
	if unified && err != nil {
		if result.Attempted {
			err = switches.ErrApplyUncertain
		} else {
			err = safeConfigCopyError(err, "switch configuration apply failed")
		}
	}
	if len(result.Steps) > 0 {
		return errors.Join(err, printConfigCopyReport(out, result.Steps, unified))
	}
	return err
}

func safeConfigCopyError(err error, message string) error {
	for _, known := range []error{switches.ErrApplyUncertain, switches.ErrConflict, switches.ErrUnsupported,
		switches.ErrInvalidRequest, switches.ErrNotFound, switches.ErrSessionExpired, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			return fmt.Errorf("%s: %w", message, known)
		}
	}
	return errors.New(message)
}

func printConfigCopyReport(out io.Writer, steps []changeset.Step, unified bool) error {
	if !unified || noConfigCopyChanges(steps) {
		return printConfigCopySteps(out, steps)
	}
	for _, step := range steps {
		if step.Status != "unchanged" {
			status := step.Status
			switch status {
			case "planned", "verified", "uncertain", "not_attempted", "failed_before_write":
			default:
				status = "unverified"
			}
			if _, err := fmt.Fprintf(out, "Switch section line %d (%s).\n", step.Step, status); err != nil {
				return err
			}
		}
	}
	return nil
}

func verifiedConfigCopy(preview, applied []changeset.Step) bool {
	if len(preview) != len(applied) {
		return false
	}
	for i, step := range applied {
		if step.Step != preview[i].Step ||
			(step.Status != "verified" && (step.Status != "unchanged" || preview[i].Status != "unchanged")) {
			return false
		}
		if want, ok := preview[i].After.(switches.AccessVLAN); ok {
			if got, ok := step.After.(switches.AccessVLAN); !ok || got != want {
				return false
			}
		}
		if want, ok := preview[i].After.(switches.TrunkVLAN); ok {
			if got, ok := step.After.(switches.TrunkVLAN); !ok || !got.Equal(want) {
				return false
			}
		}
	}
	return true
}

func (c *console) resolveConfigVLANs(ctx context.Context, commands []changeset.Operation[switches.Mutation]) ([]changeset.Operation[switches.Mutation], error) {
	var known map[int]switches.VLAN
	planned := make(map[int]bool)
	var baselineChecks []changeset.Operation[switches.Mutation]
	ops := make([]changeset.Operation[switches.Mutation], 0, len(commands))
	for _, op := range commands {
		if op.Mutation.Resource != "vlan" {
			ops = append(ops, op)
			continue
		}
		if known == nil {
			if c.device.VLAN == nil {
				return nil, switches.ErrUnsupported
			}
			rows, err := c.device.VLAN.VLANs(ctx)
			if err != nil {
				return nil, err
			}
			known = make(map[int]switches.VLAN, len(rows))
			for _, vlan := range rows {
				known[vlan.ID] = vlan
			}
		}
		intent := *op.Mutation.VLAN
		switch op.Mutation.Action {
		case "upsert":
			if before, exists := known[intent.ID]; exists {
				if intent.Name == nil && intent.Tagged == nil {
					if planned[intent.ID] {
						continue // Another operation already asserts this VLAN.
					}
					// Verify existence inside the native preview without
					// requesting a change to the existing configuration.
					intent.Expected = &before
					intent.Tagged = &before.Tagged
				}
				op.Mutation.Action = "update"
			} else {
				op.Mutation.Action = "create"
				if intent.Name == nil {
					intent.Name = new(fmt.Sprintf("VLAN%04d", intent.ID))
				}
			}
			op.Mutation.VLAN = &intent
			if err := switchclient.ValidateMutation(op.Mutation); err != nil {
				return nil, fmt.Errorf("line %d: invalid VLAN settings: %w", op.Step, err)
			}
		case "delete":
			delete(known, intent.ID)
		}
		switch op.Mutation.Action {
		case "create":
			known[intent.ID] = switches.VLAN{ID: intent.ID}
			planned[intent.ID] = true
		case "update":
			planned[intent.ID] = true
		case "delete":
			delete(planned, intent.ID)
		}
		if intent.Expected != nil {
			// Check an existing bare declaration against the native baseline
			// before other operations can project a new membership for it.
			baselineChecks = append(baselineChecks, op)
			continue
		}
		ops = append(ops, op)
	}
	return append(baselineChecks, ops...), nil
}

func noConfigCopyChanges(steps []changeset.Step) bool {
	for _, step := range steps {
		if step.Status != "unchanged" {
			return false
		}
	}
	return true
}

func printConfigCopySteps(out io.Writer, steps []changeset.Step) error {
	if noConfigCopyChanges(steps) {
		_, err := fmt.Fprintln(out, "No changes to settings specified by configuration commands. Omitted settings were not compared.")
		return err
	}
	for _, step := range steps {
		if step.Status == "unchanged" {
			continue
		}
		detail, err := json.Marshal(step)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "Line %d (%s): %s\n", step.Step, step.Status, detail); err != nil {
			return err
		}
	}
	return nil
}
