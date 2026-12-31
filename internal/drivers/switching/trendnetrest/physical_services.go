package trendnetrest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cavanaug/lancontrol/internal/switches"
)

const (
	physicalBoardPath = "/api/system/boardinfo"
	max3102PoEBudget  = 240
)

type nativePhysicalBoard struct {
	FrontPorts     int    `json:"maxFrontPortNo"`
	FiberPorts     *int   `json:"maxSfpPortNo"`
	MirrorSessions int    `json:"maxMirrorSessionNo"`
	PoEType        string `json:"poeType"`
	PoEPorts       int    `json:"maxPoePortNo"`
	PoEATPorts     int    `json:"maxPoeAtPortNo"`
	PoEBTPorts     *int   `json:"maxPoeBtPortNo"`
	PoEBudgetWatts int    `json:"maxPoeBudget"`
}

func (p profile) isPhysicalServicesStock() bool {
	return p.is3102Stock() && p.hardware == "v1.0R" && p.protocol == "v3.01.347" &&
		p.portLayout == (portLayout{10, 2, 8})
}

func (b nativePhysicalBoard) supportsMirroring() bool {
	return b.MirrorSessions >= 1 && b.MirrorSessions <= 3
}

func (b nativePhysicalBoard) supportsPoE(p profile) bool {
	kind := strings.ToUpper(strings.TrimSpace(b.PoEType))
	budget := p.stockPoEBudget()
	copper := p.physicalPorts - p.fiberPorts
	return budget != 0 && kind != "" && kind != "NONE" && !strings.Contains(kind, "BT") &&
		b.PoEPorts == copper && b.PoEATPorts == copper && b.PoEBTPorts != nil && *b.PoEBTPorts == 0 && b.PoEBudgetWatts == budget
}

func (p profile) stockPoEBudget() int {
	if p.isPhysicalServicesStock() && p.model == "TPE-3102WS" {
		return max3102PoEBudget
	}
	// TRENDnet specifies 48 802.3at ports on both boards, with different budgets.
	if p.is3524Stock() {
		switch p.model {
		case "TPE-3524S":
			return 410
		case "TPE-3524SF":
			return 740
		}
	}
	return 0
}

func (d *device) physicalBoard(ctx context.Context) (nativePhysicalBoard, error) {
	if !d.hasStockLayer2Reads() {
		return nativePhysicalBoard{}, switches.ErrUnsupported
	}
	var reply struct {
		Board nativePhysicalBoard `json:"boardInfo"`
	}
	if err := d.get(ctx, physicalBoardPath, &reply); err != nil {
		return nativePhysicalBoard{}, err
	}
	b := reply.Board
	if b.FrontPorts != d.profile.physicalPorts || b.FiberPorts == nil || *b.FiberPorts != d.profile.fiberPorts {
		return nativePhysicalBoard{}, fmt.Errorf("%w: TRENDnet board layout differs from the qualified stock profile", switches.ErrUnsupported)
	}
	return b, nil
}

func (d *device) physicalWriteState(ctx context.Context, affected []string) (writeState, error) {
	guard, err := d.readWriteState(ctx)
	if err != nil {
		return writeState{}, err
	}
	if err := guard.checkPorts(affected); err != nil {
		return writeState{}, err
	}
	if err := guard.checkPortMembership(affected); err != nil {
		return writeState{}, err
	}
	return guard, nil
}

func (d *device) patchConfig(ctx context.Context, path string, payload any) error {
	return d.writeConfig(ctx, http.MethodPatch, path, payload)
}

func (d *device) writeConfig(ctx context.Context, method, path string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.token == "" {
		return errors.New("TRENDnet session is closed")
	}
	if err := d.rest(ctx, method, path, d.token, body, nil); err != nil {
		return fmt.Errorf("%w: TRENDnet %s %s: %v", switches.ErrApplyUncertain, method, path, err)
	}
	return nil
}
