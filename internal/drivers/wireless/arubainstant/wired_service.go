package arubainstant

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/switches"
)

// WiredConnection borrows the AP's authenticated session. Close the AP to
// release the transport. Bind only exact-profile services.
func (ap *AP) WiredConnection() *switches.Connection {
	if ap.OperatingModeRestriction() != "" {
		return nil
	}
	return &switches.Connection{Session: wiredAP{ap}, Family: "aruba-instant", Services: switches.Services{
		Status: ap, StatusOperationalOnly: true, Counters: ap, TrafficCounters: ap, CounterDiscards: true,
		SystemInfoRead: ap, SystemSettingsWrite: ap, NTPRead: ap, NTPWrite: ap, LLDP: ap, ConfigDisplayOnly: true,
		ManagementUplink: ap, SyslogRead: ap, VLANSummaryRead: ap, VLANPolicyRead: ap, VLANDefinitionRead: ap,
		RunningConfigRead: ap,
	}}
}

type wiredAP struct{ ap *AP }

func (w wiredAP) Identity() switches.Identity {
	return switches.Identity{Brand: w.ap.id.Vendor, Model: w.ap.id.Model, Firmware: w.ap.id.Firmware}
}
func (wiredAP) Close() {} // The wireless domain owns the SSH transport.

func (ap *AP) PortStatus(ctx context.Context) ([]switches.PortStatus, error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if _, err := ap.displayMember(ctx); err != nil {
		return nil, err
	}
	status, err := ap.command(ctx, "Read port status", "show port status")
	if err != nil {
		return nil, err
	}
	details, err := ap.command(ctx, "Read port details", "show port status details")
	if err != nil {
		return nil, err
	}
	return parseWiredPortStatus(status, details)
}
