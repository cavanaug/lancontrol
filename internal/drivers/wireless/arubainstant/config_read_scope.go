package arubainstant

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
)

const memberGroup = "member"

var (
	memberSnapshot = readsnapshot.NewKey[localAP](memberGroup)
	bssSnapshot    = readsnapshot.NewKey[[]activeBSS]("bss", memberGroup)
)

// Caller holds ap.mu. Only operator/telemetry reads use this snapshot;
// mutation, backup and consistency guards call localInventory directly.
func (ap *AP) displayMember(ctx context.Context) (localAP, error) {
	return readsnapshot.Get(ctx, &ap.snapshots, memberSnapshot, 0, ap.localInventory)
}
