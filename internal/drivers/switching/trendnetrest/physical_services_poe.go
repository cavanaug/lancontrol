package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	poePortsPath    = "/api/ports/poe/advanced"
	poeSchedulePath = "/api/system/settings/poe/schedule"
	max3102PoELimit = 30
)

type nativePoEPort struct {
	Port            int             `json:"portNo"`
	RuntimeEnabled  *bool           `json:"enable"`
	AdminEnabled    *bool           `json:"portadminenable"`
	PowerLimitMode  string          `json:"powerLimitType"`
	PowerLimitWatts *int            `json:"userDefinedLimit"`
	Priority        json.RawMessage `json:"priority"`
	ScheduleProfile *string         `json:"scheduleProfileName"`
	Status          string          `json:"status"`
	PowerDrawWatts  string          `json:"powerDraw"`
}

type poeTable struct {
	ports    []switches.PoEPort
	priority []json.RawMessage
	budget   int
}

func (d *device) PoE(ctx context.Context) ([]switches.PoEPort, error) {
	table, err := d.readPoETable(ctx)
	return table.ports, err
}

func (d *device) readPoETable(ctx context.Context) (poeTable, error) {
	if d.profile.stockPoEBudget() == 0 {
		return poeTable{}, switches.ErrUnsupported
	}
	board, err := d.physicalBoard(ctx)
	if err != nil {
		return poeTable{}, err
	}
	if !board.supportsPoE(d.profile) {
		return poeTable{}, switches.ErrUnsupported
	}
	var status struct {
		Info struct {
			Budget int `json:"budgetUtil"`
		} `json:"systemInfo"`
	}
	if err := d.get(ctx, "/api/system/status", &status); err != nil {
		return poeTable{}, err
	}
	if status.Info.Budget < 1 || status.Info.Budget > board.PoEBudgetWatts {
		return poeTable{}, errors.New("TRENDnet configured PoE budget is missing or invalid")
	}
	var reply struct {
		Rows []nativePoEPort `json:"portPoeConfs"`
	}
	if err := d.get(ctx, poePortsPath, &reply); err != nil {
		return poeTable{}, err
	}
	if len(reply.Rows) != board.PoEPorts {
		return poeTable{}, errors.New("TRENDnet PoE table does not match the board's port count")
	}
	table := poeTable{
		ports:    make([]switches.PoEPort, board.PoEPorts),
		priority: make([]json.RawMessage, board.PoEPorts),
		budget:   status.Info.Budget,
	}
	for _, row := range reply.Rows {
		if row.Port < 1 || row.Port > board.PoEPorts || table.ports[row.Port-1].Port != "" {
			return poeTable{}, errors.New("TRENDnet PoE table contains an invalid or duplicate port")
		}
		port, err := decodePoEPort(row, board.PoEBudgetWatts)
		if err != nil {
			return poeTable{}, fmt.Errorf("TRENDnet PoE port %d: %w", row.Port, err)
		}
		// The qualified board check requires every PoE port to support 802.3at.
		port.Standard = switches.PoE8023at
		table.ports[row.Port-1], table.priority[row.Port-1] = port, row.Priority
	}
	return table, nil
}

func decodePoEPort(row nativePoEPort, boardBudget int) (switches.PoEPort, error) {
	if row.RuntimeEnabled == nil || row.AdminEnabled == nil || row.PowerLimitWatts == nil || row.ScheduleProfile == nil || row.Status == "" {
		return switches.PoEPort{}, errors.New("configuration or operational state is incomplete")
	}
	if (row.PowerLimitMode != "auto" && row.PowerLimitMode != "manual") || *row.PowerLimitWatts < 0 ||
		*row.PowerLimitWatts > max3102PoELimit || (row.PowerLimitMode == "manual" && *row.PowerLimitWatts == 0) {
		return switches.PoEPort{}, errors.New("power limit is invalid for this PoE board")
	}
	// Both numeric representations are used by the UI's port-priority form.
	var priorityNumber json.Number
	if err := json.Unmarshal(row.Priority, &priorityNumber); err != nil {
		return switches.PoEPort{}, errors.New("priority is invalid")
	}
	priority, err := strconv.Atoi(priorityNumber.String())
	if err != nil || priority < 0 || priority > 3 {
		return switches.PoEPort{}, errors.New("priority is invalid")
	}
	watts, err := strconv.ParseFloat(row.PowerDrawWatts, 64)
	if err != nil || !(watts >= 0 && watts <= float64(boardBudget)) {
		return switches.PoEPort{}, errors.New("draw is invalid for this PoE board")
	}
	return switches.PoEPort{
		PoEConfig: switches.PoEConfig{
			Port: strconv.Itoa(row.Port), Enabled: *row.AdminEnabled, PowerLimitMode: row.PowerLimitMode,
			PowerLimitWatts: *row.PowerLimitWatts, Priority: priority, ScheduleProfile: *row.ScheduleProfile,
		},
		OperationalEnabled: *row.RuntimeEnabled, Status: row.Status, PowerDrawWatts: watts,
	}, nil
}

type nativePoESchedule struct {
	Name     string `json:"profileName"`
	Sequence int    `json:"sequence"`
	Days     string `json:"weekofday"`
	Period   string `json:"timeperiod"`
}

func (d *device) readPoESchedules(ctx context.Context, ports []switches.PoEPort) (map[nativePoESchedule]bool, error) {
	var reply struct {
		Rows []nativePoESchedule `json:"poeScheduleConfs"`
	}
	if err := d.get(ctx, poeSchedulePath, &reply); err != nil {
		return nil, err
	}
	if reply.Rows == nil {
		return nil, errors.New("TRENDnet PoE schedule table is missing")
	}
	type scheduleKey struct {
		name     string
		sequence int
	}
	seen := make(map[scheduleKey]bool, len(reply.Rows))
	names := make(map[string]bool, len(reply.Rows))
	rows := make(map[nativePoESchedule]bool, len(reply.Rows))
	for _, row := range reply.Rows {
		key := scheduleKey{row.Name, row.Sequence}
		if row.Name == "" || row.Sequence < 1 || row.Days == "" || row.Period == "" || seen[key] {
			return nil, errors.New("TRENDnet PoE schedule table is incomplete or ambiguous")
		}
		seen[key], names[row.Name], rows[row] = true, true, true
	}
	for _, port := range ports {
		if port.ScheduleProfile != "" && !names[port.ScheduleProfile] {
			return nil, fmt.Errorf("%w: TRENDnet PoE port %s refers to an unknown schedule", switches.ErrConflict, port.Port)
		}
	}
	return rows, nil
}

func reportsPoEPower(port switches.PoEPort) bool {
	return port.Status == "Delivering" || port.PowerDrawWatts > 0
}

func (table poeTable) checkChange(after switches.PoEConfig, number int) error {
	port := table.ports[number-1]
	if reportsPoEPower(port) {
		return fmt.Errorf("%w: TRENDnet PoE port %s is delivering power", switches.ErrConflict, port.Port)
	}
	if !after.Enabled {
		return nil
	}
	if port.ScheduleProfile != "" {
		return fmt.Errorf("%w: TRENDnet PoE port %s has a schedule; enabling can energize it immediately", switches.ErrConflict, port.Port)
	}
	// Use configured maxima, including scheduled ports, because an idle port
	// can begin drawing power between the budget check and the native apply.
	required := 0
	for i, other := range table.ports {
		config := other.PoEConfig
		if i == number-1 {
			config = after
		}
		if !config.Enabled && !reportsPoEPower(other) {
			continue
		}
		if config.PowerLimitMode == "manual" {
			required += config.PowerLimitWatts
		} else {
			required += max3102PoELimit
		}
	}
	if required > table.budget {
		return fmt.Errorf("%w: TRENDnet PoE ports could use %d W with a configured budget of %d W", switches.ErrConflict, required, table.budget)
	}
	return nil
}

func (d *device) SetPoE(ctx context.Context, intent switches.PoEIntent, apply bool) (switches.Result, error) {
	if !d.layer2DraftWrites || !d.writeUI || d.mac == "" || !d.profile.isPhysicalServicesStock() || d.profile.model != "TPE-3102WS" {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.PowerLimitWatts != nil && *intent.PowerLimitWatts > max3102PoELimit {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet manual PoE limit must be 1–%d W", switches.ErrInvalidRequest, max3102PoELimit)
	}
	number := d.profile.portNumber(intent.Port)
	if number == 0 || number > d.profile.physicalPorts-d.profile.fiberPorts {
		return switches.Result{}, switches.ErrNotFound
	}
	if apply {
		lock, err := lockApply(d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	table, err := d.readPoETable(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	port := table.ports[number-1]
	before := port.PoEConfig
	if intent.Expected != nil && before != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: staged TRENDnet PoE port configuration changed", switches.ErrConflict)
	}
	after := intent.Overlay(before)
	result := switches.Result{Changed: before != after, Before: before, After: after}
	if !result.Changed {
		return result, nil
	}
	if err := table.checkChange(after, number); err != nil {
		return switches.Result{}, err
	}
	schedules, err := d.readPoESchedules(ctx, table.ports)
	if err != nil {
		return switches.Result{}, err
	}
	affected := []string{intent.Port}
	guard, err := d.physicalWriteState(ctx, affected)
	if err != nil {
		return switches.Result{}, err
	}
	if !apply {
		return result, nil
	}
	return d.applyPoE(ctx, number, after, table, schedules, guard, result)
}

func (d *device) applyPoE(
	ctx context.Context, number int, after switches.PoEConfig, before poeTable,
	schedules map[nativePoESchedule]bool, guard writeState, result switches.Result,
) (switches.Result, error) {
	latest, err := d.readPoETable(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	if !before.sameConfig(latest) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet PoE port configuration changed before apply", switches.ErrConflict)
	}
	if err := d.checkPoESchedules(ctx, latest.ports, schedules); err != nil {
		return switches.Result{}, err
	}
	fresh, err := d.physicalWriteState(ctx, []string{after.Port})
	if err != nil {
		return switches.Result{}, err
	}
	if !guard.equalConfig(fresh) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet protected configuration changed before PoE apply", switches.ErrConflict)
	}
	if err := latest.checkChange(after, number); err != nil {
		return switches.Result{}, err
	}
	// The stock editor sends a full settings row for the selected port,
	// with both enable bits and no user-defined value in automatic mode.
	row := map[string]any{
		"portNo": number, "enable": after.Enabled, "portadminenable": after.Enabled,
		"powerLimitType": after.PowerLimitMode, "priority": latest.priority[number-1], "scheduleProfileName": after.ScheduleProfile,
	}
	if after.Priority != latest.ports[number-1].Priority {
		// The stock dropdown preserves the original type (string or
		// number). Without an edit, resend the original native JSON value.
		row["priority"] = after.Priority
		if latest.priority[number-1][0] == '"' {
			row["priority"] = strconv.Itoa(after.Priority)
		}
	}
	if after.PowerLimitMode == "manual" {
		row["userDefinedLimit"] = after.PowerLimitWatts
	}
	if err := d.patchConfig(ctx, poePortsPath, []map[string]any{row}); err != nil {
		return switches.Result{}, err
	}
	latest.ports[number-1].PoEConfig = after
	actual, err := d.readPoETable(ctx)
	if err != nil || !latest.sameConfig(actual) || actual.ports[number-1].OperationalEnabled != after.Enabled {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet PoE port state could not be verified", switches.ErrApplyUncertain)
	}
	if !after.Enabled && reportsPoEPower(actual.ports[number-1]) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet PoE port still reports delivered power", switches.ErrApplyUncertain)
	}
	for i, previous := range latest.ports {
		if i != number-1 && reportsPoEPower(previous) && !reportsPoEPower(actual.ports[i]) {
			return switches.Result{}, fmt.Errorf("%w: TRENDnet PoE port %s stopped reporting delivered power", switches.ErrApplyUncertain, previous.Port)
		}
	}
	if err := d.checkPoESchedules(ctx, actual.ports, schedules); err != nil {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet PoE schedules could not be verified: %v", switches.ErrApplyUncertain, err)
	}
	// Enabling PoE can bring up the endpoint's Ethernet link. Verify that
	// configuration and management/LAG protections still agree.
	fresh, err = d.readWriteState(ctx)
	if err != nil || !guard.equalConfig(fresh) || fresh.checkPortMembership([]string{after.Port}) != nil ||
		(!after.Enabled && fresh.checkPorts([]string{after.Port}) != nil) {
		return switches.Result{}, fmt.Errorf("%w: TRENDnet PoE port dependencies could not be verified", switches.ErrApplyUncertain)
	}
	return result, nil
}

func (table poeTable) sameConfig(other poeTable) bool {
	return table.budget == other.budget &&
		slices.EqualFunc(table.ports, other.ports, func(a, b switches.PoEPort) bool { return a.PoEConfig == b.PoEConfig })
}

func (d *device) checkPoESchedules(ctx context.Context, ports []switches.PoEPort, expected map[nativePoESchedule]bool) error {
	actual, err := d.readPoESchedules(ctx, ports)
	if err != nil {
		return err
	}
	if !maps.Equal(expected, actual) {
		return fmt.Errorf("%w: TRENDnet PoE schedules changed", switches.ErrConflict)
	}
	return nil
}
