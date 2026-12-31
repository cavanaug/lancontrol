package arubainstant

import (
	"context"

	"github.com/cavanaug/lancontrol/internal/readsnapshot"
	"github.com/cavanaug/lancontrol/internal/transport/sshmgmt"
	"github.com/cavanaug/lancontrol/internal/wireless"
)

// Open connects to the explicitly selected Aruba Instant family. The SSH
// transport verifies the host's key before invoking the password provider.
func Open(ctx context.Context, host, username string, port uint16, password func() (string, error), verifiedOnly bool) (*AP, error) {
	ssh, err := sshmgmt.DialAruba(ctx, host, username, port, password)
	if err != nil {
		return nil, wireless.OperationFailed(err.Error())
	}
	return qualify(ctx, ssh, verifiedOnly)
}

// OpenReconnectable is for the connected shell. It does not enable retries
// in any native command or typed operation.
func OpenReconnectable(ctx context.Context, host, username string, port uint16, password func(context.Context) (string, error), verifiedOnly bool) (*AP, error) {
	ssh, err := sshmgmt.DialArubaReconnectable(ctx, host, username, port, password)
	if err != nil {
		return nil, wireless.OperationFailed(err.Error())
	}
	return qualify(ctx, ssh, verifiedOnly)
}

// SSHOpen reports whether the shared wired/wireless PTY is still usable.
func (ap *AP) SSHOpen() bool {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	ssh, ok := ap.ssh.(*sshmgmt.ArubaSession)
	return ok && ssh.IsOpen()
}

// ReconnectSSH replaces only the PTY, not either service or console's local
// draft. Recovery happens between commands, never inside a native operation.
func (ap *AP) ReconnectSSH(ctx context.Context) error {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	old, ok := ap.ssh.(*sshmgmt.ArubaSession)
	if !ok || ap.closed {
		return wireless.OperationFailed("Aruba SSH reconnect is not available on this connection")
	}
	if old.IsOpen() {
		return nil
	}
	ap.snapshots.Invalidate()
	ctx = readsnapshot.Bypass(ctx)
	ssh, err := old.Redial(ctx)
	if err != nil {
		return err
	}
	candidate, err := qualify(ctx, ssh, ap.verifiedOnly)
	if err != nil {
		return err
	}
	if candidate.id != ap.id || candidate.mode != ap.mode || candidate.serial != ap.serial {
		ssh.Close()
		return wireless.OperationFailed("authenticated Aruba Instant identity or operating mode changed; connect explicitly after verifying the device")
	}
	if err := ctx.Err(); err != nil {
		ssh.Close()
		return err
	}
	ap.ssh = ssh
	return nil
}
