package arubainstant

import (
	"context"
	"time"

	"github.com/cavanaug/lancontrol/internal/wireless"
)

func (ap *AP) Clients(ctx context.Context) ([]wireless.Client, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	member, bsses, err := ap.inventory(ctx)
	if err != nil {
		return nil, err
	}
	raw, err := ap.command(ctx, "Read client inventory", showClients)
	if err != nil {
		return nil, err
	}
	return parseClients(raw, member, bsses)
}

func (ap *AP) Neighbors(ctx context.Context) (wireless.Scan, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	member, err := ap.displayMember(ctx)
	if err != nil {
		return wireless.Scan{}, err
	}
	started := time.Now().UTC()
	raw, err := ap.command(ctx, "Read neighboring APs", showAPMonitor)
	if err != nil {
		return wireless.Scan{}, err
	}
	rows, err := parseNeighbors(raw)
	if err != nil {
		return wireless.Scan{}, err
	}
	// These timestamps bracket retrieval, not RF dwell. No active scan
	// occurred and there is no native claim about coverage or completeness.
	return wireless.Scan{Observer: member.name, Cached: true, Started: started, Finished: time.Now().UTC(), Neighbors: rows}, nil
}

func (ap *AP) Regulatory(ctx context.Context) (wireless.Regulatory, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if _, err := ap.localInventory(ctx); err != nil {
		return wireless.Regulatory{}, err
	}
	raw, err := ap.command(ctx, "Read allowed channels", showAllowedChannels)
	if err != nil {
		return wireless.Regulatory{}, err
	}
	return parseRegulatory(raw)
}
