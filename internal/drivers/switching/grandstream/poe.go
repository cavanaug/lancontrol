package grandstream

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/cavanaug/lancontrol/internal/switches"
)

type nativePoEPort struct {
	ID          int  `json:"id"`
	Type        int  `json:"type"`
	Mode        *int `json:"mode"`
	Priority    *int `json:"priority"`
	State       *int `json:"state"`
	UserData    int  `json:"userData"`
	CurrPower   int  `json:"currPower"`
	PeakPower   int  `json:"peakPower"`
	CurrVoltage int  `json:"currVoltage"`
	Current     int  `json:"current"`
	Class       int  `json:"class"`
	Temp        int  `json:"temp"`
}

var poeClassWatts = map[int]int{
	1: 15,
	2: 4,
	3: 7,
	4: 15,
	5: 30,
}

var poeStateNames = [...]string{
	0: "searching",
	1: "delivering",
	2: "overload",
	3: "limit-24v",
	4: "limit-pse",
	5: "short-circuit",
	6: "over-temperature",
	7: "config-abnormal",
	8: "power-denied",
}

// Grandstream priority: 0=HIGHEST, 1=MEDIUM, 2=LOWEST.
// lanctl priority:   0=low,     1=medium, 2=high, 3=critical.
func nativeToTypedPoEPriority(native int) (int, error) {
	switch native {
	case 2:
		return 0, nil
	case 1:
		return 1, nil
	case 0:
		return 2, nil
	default:
		return 0, fmt.Errorf("invalid Grandstream PoE priority %d", native)
	}
}

func typedToNativePoEPriority(typed int) (int, error) {
	switch typed {
	case 0:
		return 2, nil
	case 1:
		return 1, nil
	case 2:
		return 0, nil
	default:
		return 0, fmt.Errorf("%w: Grandstream PoE supports low, medium, and high priority", switches.ErrUnsupported)
	}
}

func (d *device) readPoEPorts(ctx context.Context) ([]nativePoEPort, error) {
	if d.profile.poePorts == 0 {
		return nil, switches.ErrUnsupported
	}
	var reply struct {
		ListCount int             `json:"listCount"`
		PortList  []nativePoEPort `json:"portList"`
	}
	if err := d.getJSON(ctx, "poe_get_portlist", nil, &reply); err != nil {
		return nil, err
	}
	if len(reply.PortList) != d.profile.poePorts {
		return nil, errors.New("Grandstream PoE port list does not match board PoE port count")
	}
	rows := make([]nativePoEPort, d.profile.poePorts)
	seen := make([]bool, d.profile.poePorts+1)
	for _, row := range reply.PortList {
		if row.ID < 1 || row.ID > d.profile.poePorts || seen[row.ID] ||
			row.Mode == nil || row.Priority == nil || row.State == nil {
			return nil, errors.New("Grandstream PoE port table contains an invalid or duplicate port")
		}
		seen[row.ID] = true
		rows[row.ID-1] = row
	}
	return rows, nil
}

func (d *device) decodePoEPort(row nativePoEPort) (switches.PoEPort, error) {
	priority, err := nativeToTypedPoEPriority(*row.Priority)
	if err != nil {
		return switches.PoEPort{}, err
	}
	enabled := *row.Mode != 0
	var limitMode string
	var limitWatts int
	switch *row.Mode {
	case 0:
		limitMode = "auto"
		limitWatts = row.UserData / 1000
	case 1:
		limitMode = "auto"
		limitWatts = row.UserData / 1000
	case 2:
		limitMode = "class"
		limitWatts = poeClassWatts[row.UserData]
	case 3:
		// Native mode=3 is FORCED_ON (unnegotiated passive voltage output),
		// not a safe IEEE 802.3af/at per-port wattage cap.
		limitMode = "forced"
		limitWatts = row.UserData / 1000
	default:
		return switches.PoEPort{}, fmt.Errorf("invalid Grandstream PoE mode %d", *row.Mode)
	}
	if limitWatts < 0 || limitWatts > d.profile.maxPoEPortWatts {
		return switches.PoEPort{}, fmt.Errorf("invalid Grandstream PoE power limit %dW", limitWatts)
	}
	if *row.State < 0 || *row.State >= len(poeStateNames) {
		return switches.PoEPort{}, fmt.Errorf("invalid Grandstream PoE state %d", *row.State)
	}
	status := poeStateNames[*row.State]
	if !enabled && *row.State == 0 {
		status = "disabled"
	}
	drawWatts := float64(row.CurrPower) / 1000.0
	if drawWatts < 0 || drawWatts > float64(d.profile.poeBudgetWatts) {
		return switches.PoEPort{}, fmt.Errorf("invalid Grandstream PoE power draw %.3fW", drawWatts)
	}
	return switches.PoEPort{
		PoEConfig: switches.PoEConfig{
			Port:            strconv.Itoa(row.ID),
			Enabled:         enabled,
			PowerLimitMode:  limitMode,
			PowerLimitWatts: limitWatts,
			Priority:        priority,
		},
		OperationalEnabled: enabled,
		Status:             status,
		PowerDrawWatts:     drawWatts,
		Standard:           switches.PoE8023at, // All qualified GWN7721P copper PoE ports support PoE+.
	}, nil
}

func (d *device) PoE(ctx context.Context) ([]switches.PoEPort, error) {
	rows, err := d.readPoEPorts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]switches.PoEPort, len(rows))
	for i, row := range rows {
		port, err := d.decodePoEPort(row)
		if err != nil {
			return nil, fmt.Errorf("Grandstream PoE port %d: %w", row.ID, err)
		}
		out[i] = port
	}
	return out, nil
}

func (d *device) SetPoE(ctx context.Context, intent switches.PoEIntent, apply bool) (switches.Result, error) {
	if d.mac == "" || d.profile.poePorts == 0 {
		return switches.Result{}, switches.ErrUnsupported
	}
	if err := intent.Validate(); err != nil {
		return switches.Result{}, err
	}
	if intent.PowerLimitWatts != nil {
		// Native mode=3 (FORCED_ON) applies passive 52V without 802.3af/at PD
		// negotiation; do not map poe limit watts to forced passive output.
		return switches.Result{}, fmt.Errorf("%w: Grandstream GWN7721P has no safe negotiated manual wattage cap", switches.ErrUnsupported)
	}
	if intent.Priority != nil {
		if _, err := typedToNativePoEPriority(*intent.Priority); err != nil {
			return switches.Result{}, err
		}
	}
	pid, ok := d.profile.parsePortID(intent.Port)
	if !ok || pid > d.profile.poePorts {
		return switches.Result{}, switches.ErrNotFound
	}
	if apply {
		lock, err := lockDevice("apply", d.mac)
		if err != nil {
			return switches.Result{}, err
		}
		defer lock.Close()
		if err := d.checkWriteIdentity(ctx); err != nil {
			return switches.Result{}, err
		}
	}
	rows, err := d.readPoEPorts(ctx)
	if err != nil {
		return switches.Result{}, err
	}
	ports := make([]switches.PoEPort, len(rows))
	for i, row := range rows {
		ports[i], err = d.decodePoEPort(row)
		if err != nil {
			return switches.Result{}, err
		}
	}
	beforePort := ports[pid-1]
	before := beforePort.PoEConfig
	if intent.Expected != nil && before != *intent.Expected {
		return switches.Result{}, fmt.Errorf("%w: staged Grandstream PoE port %s configuration changed", switches.ErrConflict, intent.Port)
	}
	after := intent.Overlay(before)
	// Stock GWN7721P firmware clears userData to 0 when PoE is disabled (mode=0)
	// and restores the board's auto ceiling (30 W) when re-enabled in auto mode.
	if !after.Enabled {
		after.PowerLimitMode = "auto"
		after.PowerLimitWatts = 0
	} else if after.PowerLimitMode == "auto" && after.PowerLimitWatts == 0 {
		after.PowerLimitWatts = d.profile.maxPoEPortWatts
	}
	if before == after {
		return switches.Result{Changed: false, Before: before, After: before}, nil
	}
	if beforePort.Status == "delivering" || beforePort.PowerDrawWatts > 0 || beforePort.PowerLimitMode == "forced" {
		return switches.Result{}, fmt.Errorf("%w: Grandstream PoE port %s is delivering or forced on", switches.ErrConflict, intent.Port)
	}
	if !apply {
		return switches.Result{Changed: true, Before: before, After: after}, nil
	}

	nativePri, err := typedToNativePoEPriority(after.Priority)
	if err != nil {
		return switches.Result{}, err
	}
	nativeMode := 0
	userData := rows[pid-1].UserData
	if after.Enabled {
		switch after.PowerLimitMode {
		case "manual":
			nativeMode = 3
			userData = after.PowerLimitWatts * 1000
		case "class":
			nativeMode = 2
		default:
			nativeMode = 1
			userData = d.profile.maxPoEPortWatts * 1000
		}
	}
	payload := map[string]any{
		"portList": []map[string]any{{
			"id":       pid,
			"type":     rows[pid-1].Type,
			"mode":     nativeMode,
			"priority": nativePri,
			"userData": userData,
		}},
	}
	sendErr := d.postJSON(ctx, "poe_edit_portlist", payload, nil, true)
	actual, readErr := d.PoE(ctx)
	if sendErr != nil || readErr != nil || len(actual) != d.profile.poePorts {
		return switches.Result{}, fmt.Errorf("%w: Grandstream PoE port %s state could not be verified", switches.ErrApplyUncertain, intent.Port)
	}
	for i, got := range actual {
		want := ports[i].PoEConfig
		if i == pid-1 {
			want = after
		}
		if got.PoEConfig != want || (i == pid-1 && got.OperationalEnabled != after.Enabled) {
			return switches.Result{}, fmt.Errorf("%w: Grandstream PoE port %s readback did not match intent", switches.ErrApplyUncertain, got.Port)
		}
	}
	return switches.Result{Changed: true, Before: before, After: actual[pid-1].PoEConfig}, nil
}
